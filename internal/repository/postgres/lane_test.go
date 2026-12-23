package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
)

// The edge token approves only under the operator's live ok on that item,
// never for the claim's holder; the operator needs none.
func TestEdgeApproveNeedsGrant(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	at := items.Now
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: func() time.Time { return at() }}
	a := gateSHA("a")
	approve := func(id, by string) domain.Review {
		return domain.Review{ItemID: id, SHA: a, Verdict: domain.ReviewApprove, By: by}
	}
	until := itemT0.Add(48 * time.Hour)
	grant := func(id string) {
		t.Helper()
		itemMove(t, items, itOperator, id, domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReview)
	}
	refused := func(name string, r domain.Review, is error, msg string) {
		t.Helper()
		state, moved, err := gate.Review(ctx, domain.ClassEdge, r)
		if !errors.Is(err, is) || !strings.Contains(err.Error(), msg) || moved || state != "" {
			t.Errorf("%s: %q, %v, %v; want %v with %q", name, state, moved, err, is, msg)
		}
		if n := tableRows(t, app, "review"); n != 0 {
			t.Errorf("%s: %d verdict(s) stored", name, n)
		}
	}
	const noOK = "without the operator's live ok on DEMO-1"
	gateReviewed(t, items, gate, "DEMO-1", a)
	gateReviewed(t, items, gate, "DEMO-2", a)
	grant("DEMO-2")
	refused("no ok, one on another item", approve("DEMO-1", "run-9"), domain.ErrItemForbidden, noOK)
	grant("DEMO-1")
	at = func() time.Time { return until }
	refused("at the end of the ok", approve("DEMO-1", "run-9"), domain.ErrItemForbidden, noOK)
	at = items.Now
	refused("the holder", approve("DEMO-1", " RUN-1"), domain.ErrItemForbidden, "a writer does not review its own head")
	refused("nobody named", approve("DEMO-1", ""), domain.ErrItemInvalid, "names its reviewer")
	itemMove(t, items, itOperator, "DEMO-1", domain.OpRevoke, domain.ItemData{}, domain.ItemReview)
	refused("after a revoke", approve("DEMO-1", "run-9"), domain.ErrItemForbidden, noOK)
	grant("DEMO-1")
	if state, moved, err := gate.Review(ctx, domain.ClassEdge, approve("DEMO-1", "run-9")); err != nil || !moved || state != domain.ItemLanding {
		t.Fatalf("under a live ok: %q, %v, %v", state, moved, err)
	}
	if ev := itemLast(t, items, "DEMO-1"); ev.Data.ReviewClass != "edge" || ev.Data.ReviewRun != "run-9" {
		t.Errorf("the journal says %q by %q", ev.Data.ReviewClass, ev.Data.ReviewRun)
	}

	// The operator's path asks for no ok and journals no class.
	gateReviewed(t, items, gate, "DEMO-3", a)
	if _, moved, err := gate.Review(ctx, domain.ClassOperator, approve("DEMO-3", "")); err != nil || !moved {
		t.Fatalf("the operator with no ok: %v, %v", moved, err)
	}
	if ev := itemLast(t, items, "DEMO-3"); ev.Data.ReviewClass != "" {
		t.Errorf("the operator's landing carries the class %q", ev.Data.ReviewClass)
	}

	// A claim that names nobody: no reviewer can be told from the writer.
	itemAdd(t, items, "DEMO-4", itemSpec(), domain.ItemReady)
	itemMove(t, items, itAgent, "DEMO-4", domain.OpClaim, domain.ItemData{ClaimGen: ptr(int64(0))}, domain.ItemRunning)
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-4", a, domain.GateGreen, 0)); err != nil {
		t.Fatal(err)
	}
	grant("DEMO-4")
	if _, _, err := gate.Review(ctx, domain.ClassEdge, approve("DEMO-4", "run-9")); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), "names no holder") {
		t.Errorf("a claim with no holder: %v", err)
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("replay: %v", err)
	}
}

// The head holds the commits of every round, so whoever claimed the item in
// any of them is a writer.
func TestEveryClaimHolderIsAWriter(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a := gateSHA("a")
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	claim := func(holder string) {
		t.Helper()
		cur, err := items.Get(ctx, "DEMO-1")
		if err != nil {
			t.Fatal(err)
		}
		itemMove(t, items, itAgent, "DEMO-1", domain.OpClaim, domain.ItemData{ClaimGen: &cur.ClaimGen, Holder: holder}, domain.ItemRunning)
	}
	claim("run-1")
	itemMove(t, items, itOperator, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "which one?"}, domain.ItemBlocked)
	itemMove(t, items, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{Answer: "the first"}, domain.ItemReady)
	claim("run-2")
	if res, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", a, domain.GateGreen, 0)); err != nil || !res.Moved {
		t.Fatalf("green gate: %+v, %v", res, err)
	}
	until := itemT0.Add(48 * time.Hour)
	itemMove(t, items, itOperator, "DEMO-1", domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReview)
	r := domain.Review{ItemID: "DEMO-1", SHA: a, Verdict: domain.ReviewApprove}
	for _, by := range []string{"run-1", "RUN-1 ", "run-2"} {
		r.By = by
		if _, moved, err := gate.Review(ctx, domain.ClassEdge, r); moved || !errors.Is(err, domain.ErrItemForbidden) || !strings.Contains(err.Error(), "a writer does not review its own head") {
			t.Errorf("approved by %q: %v, %v", by, moved, err)
		}
	}
	r.By = "run-3"
	if _, moved, err := gate.Review(ctx, domain.ClassEdge, r); err != nil || !moved {
		t.Errorf("approved by a run that never claimed it: %v, %v", moved, err)
	}
}

// A new head of an item in landing: the edge's approval is in the journal
// with its class, the operator's is not, and the item stays where it is.
func TestEdgeApprovalFromLandingIsJournaled(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	gateReviewed(t, items, gate, "DEMO-1", gateSHA("a"))
	until := itemT0.Add(48 * time.Hour)
	itemMove(t, items, itOperator, "DEMO-1", domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReview)
	lands := func() (evs []domain.ItemEvent) {
		t.Helper()
		all, err := items.Events(ctx, "DEMO-1")
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range all {
			if ev.Op == domain.OpLand {
				evs = append(evs, ev)
			}
		}
		return evs
	}
	for i, c := range []struct {
		sha   string
		by    domain.Class
		moved bool
		lands int
	}{{"a", domain.ClassEdge, true, 1}, {"b", domain.ClassEdge, false, 2}, {"c", domain.ClassOperator, false, 3}} { // his too: the fold of the journal is what lands
		sha := gateSHA(c.sha)
		if i > 0 {
			if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", sha, domain.GateGreen, 0)); err != nil {
				t.Fatal(err)
			}
		}
		state, moved, err := gate.Review(ctx, c.by, domain.Review{ItemID: "DEMO-1", SHA: sha, Verdict: domain.ReviewApprove, By: "run-9"})
		if err != nil || state != domain.ItemLanding || moved != c.moved {
			t.Errorf("%s by %s: %q, %v, %v", c.sha, c.by, state, moved, err)
		}
		evs := lands()
		if len(evs) != c.lands {
			t.Fatalf("%s by %s: %d land events, want %d", c.sha, c.by, len(evs), c.lands)
		}
		if d := evs[len(evs)-1].Data; c.by == domain.ClassEdge && (d.ReviewClass != "edge" || d.HeadSHA != sha || d.ReviewRun != "run-9") {
			t.Errorf("%s: the journal says %+v", c.sha, d)
		}
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("replay: %v", err)
	}
}

// An agent stops a head in review or landing with a question, under its own
// claim, and the answer returns the item to where it was.
func TestAgentBlocksPastRunning(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a := gateSHA("a")
	gateReviewed(t, items, gate, "DEMO-1", a)
	for _, from := range []domain.ItemState{domain.ItemReview, domain.ItemLanding} {
		if from == domain.ItemLanding {
			if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: a, Verdict: domain.ReviewApprove}); err != nil {
				t.Fatal(err)
			}
		}
		it, err := items.Get(ctx, "DEMO-1")
		if err != nil || it.State != from {
			t.Fatalf("in %s, want %s: %v", it.State, from, err)
		}
		ask := domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "keep the new script?"}
		if _, err := items.Apply(ctx, itAgent, "cli", "DEMO-1", domain.OpBlock, ask); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), "block lost") {
			t.Errorf("a block from %s with no claim_gen: %v", from, err)
		}
		ask.ClaimGen = &it.ClaimGen
		itemMove(t, items, itAgent, "DEMO-1", domain.OpBlock, ask, domain.ItemBlocked)
		itemMove(t, items, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{Answer: "yes"}, from)
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("replay: %v", err)
	}
}
