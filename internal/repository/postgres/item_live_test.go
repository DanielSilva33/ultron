package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
)

// TestLiveVerdictOfADoneItem: it is kept beside the item and moves nothing:
// the row, its place on the board and the fold of the journal stay.
func TestLiveVerdictOfADoneItem(t *testing.T) {
	ctx := context.Background()
	items, app, su := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	itemAdd(t, items, "DEMO-2", itemSpec(), domain.ItemReady)
	a, b := gateSHA("a"), gateSHA("b")
	verdict := func(id, sha, result string) domain.LiveVerdict {
		return domain.LiveVerdict{ItemID: id, SHA: sha, Result: result}
	}
	if _, _, err := gate.Live(ctx, domain.ClassEdge, verdict("DEMO-2", a, "pass")); !errors.Is(err, domain.ErrItemConflict) {
		t.Errorf("an item that did not land: %v", err)
	}
	gateReviewed(t, items, gate, "DEMO-1", a)
	if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: a, Verdict: domain.ReviewApprove, By: "rev-1"}); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", a, b, domain.ProofLocal); err != nil || !moved {
		t.Fatalf("landing: %v %v", moved, err)
	}
	before, journal := tableDigest(t, su, "item"), tableDigest(t, su, "item_event")
	if v, err := items.View(ctx, "DEMO-1"); err != nil || v.State != domain.ItemDone || v.Live != nil {
		t.Fatalf("landed, nobody looked: %s %+v %v", v.State, v.Live, err)
	}
	for i, c := range []struct {
		sha    string
		result dlane.Exit
		fresh  bool
		rows   int
	}{{b, dlane.LiveFail, true, 1}, {b, dlane.LiveFail, false, 1}, {b, dlane.LivePass, true, 2}, {b, dlane.LivePass, false, 2},
		{a, dlane.LivePass, true, 3}, {a, dlane.LiveNever, true, 4}, {a, dlane.LiveUnchecked, true, 5}, {b, dlane.LiveFail, true, 6}} {
		state, fresh, err := gate.Live(ctx, domain.ClassEdge, verdict("DEMO-1", c.sha, string(c.result)))
		if err != nil || state != domain.ItemDone || fresh != c.fresh || tableRows(t, app, "item_live") != c.rows {
			t.Fatalf("%d %s: %s fresh %v, %v, %d rows; want fresh %v and %d", i, c.result, state, fresh, err, tableRows(t, app, "item_live"), c.fresh, c.rows)
		}
		if v, err := items.View(ctx, "DEMO-1"); err != nil || v.Live == nil || v.Live.SHA != c.sha || v.Live.Result != string(c.result) || v.Live.At.IsZero() {
			t.Fatalf("%d: the item reads %+v, %v", i, v.Live, err)
		}
	}
	done, err := items.View(ctx, "DEMO-1")
	if err != nil || done.LandedAt == nil {
		t.Fatalf("%+v %v", done.LandedAt, err)
	}
	rows := tableRows(t, app, "item_live")
	for at, kept := range map[time.Time]bool{*done.LandedAt: true, done.LandedAt.Add(-time.Second): false, time.Unix(1, 0).UTC(): false, itemT0.Add(24 * time.Hour): false, {}: false} {
		rows++
		v := verdict("DEMO-1", fmt.Sprintf("%040x", rows), "pass") // each is a new one
		v.At = at
		if _, _, err := gate.Live(ctx, domain.ClassEdge, v); err != nil {
			t.Fatal(err)
		}
		got, err := items.View(ctx, "DEMO-1")
		if err != nil || got.Live.At.Equal(at) != kept || got.Live.At.After(itemT0.Add(time.Hour)) || got.Live.At.Before(*done.LandedAt) {
			t.Errorf("found at %v: kept as %v, %v", at, got.Live.At, err)
		}
	}
	if v, err := items.View(ctx, "DEMO-2"); err != nil || v.Live != nil {
		t.Errorf("another item: %+v %v", v.Live, err)
	}
	if tableDigest(t, su, "item") != before || tableDigest(t, su, "item_event") != journal {
		t.Error("a verdict changed the item or its journal")
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("the fold: %v", err)
	}
	for name, c := range map[string]struct {
		by   domain.Class
		v    domain.LiveVerdict
		want error
	}{
		"the agent's":             {domain.ClassAgent, verdict("DEMO-1", b, "pass"), domain.ErrItemForbidden},
		"no such item":            {domain.ClassEdge, verdict("DEMO-9", b, "pass"), domain.ErrItemNotFound},
		"half a commit":           {domain.ClassEdge, verdict("DEMO-1", b[:12], "pass"), domain.ErrItemInvalid},
		"a look that is not over": {domain.ClassEdge, verdict("DEMO-1", b, "arriving"), domain.ErrItemInvalid},
	} {
		if _, fresh, err := gate.Live(ctx, c.by, c.v); !errors.Is(err, c.want) || fresh {
			t.Errorf("%s: %v %v", name, fresh, err)
		}
	}
	if n := tableRows(t, app, "item_live"); n != rows {
		t.Errorf("a refused verdict was kept: %d rows", n)
	}
}

// TestLiveTableIsNotTheJournal: the way back. Without the table the brain
// before it folds and writes as before.
func TestLiveTableIsNotTheJournal(t *testing.T) {
	ctx := context.Background()
	items, _, su := itemDB(t)
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	if _, err := su.Exec(ctx, `DROP TABLE item_live`); err != nil {
		t.Fatalf("something hangs on it: %v", err)
	}
	itemClaim(t, items, "DEMO-1")
	if err := items.Verify(ctx); err != nil {
		t.Error(err)
	}
}
