package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// A planted secret is refused in every text field of a create, a set and
// the other verbs a token may ask for, whoever asks; the refusal names the
// field, never the value, and neither the rows nor the journal hold it.
func TestItemSecretNeverStored(t *testing.T) {
	svc, app, _ := itemDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	const anchor = "anchor clean goal"
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Goal: ptr(anchor)}}, domain.ItemReady)

	texts := map[string]func(d *domain.ItemData, v string){
		"project":      func(d *domain.ItemData, v string) { d.Project = v },
		"source.kind":  func(d *domain.ItemData, v string) { d.Source = &domain.ItemSource{Kind: v} },
		"class":        func(d *domain.ItemData, v string) { d.Class = &v },
		"checks":       func(d *domain.ItemData, v string) { d.Checks = &[]string{v} },
		"run":          func(d *domain.ItemData, v string) { d.Run = v },
		"title":        func(d *domain.ItemData, v string) { d.Title = &v },
		"goal":         func(d *domain.ItemData, v string) { d.Goal = ptr("first line\nkey: " + v + "\nlast") },
		"context":      func(d *domain.ItemData, v string) { d.Context = &v },
		"accept":       func(d *domain.ItemData, v string) { d.Accept = &v },
		"out_of_scope": func(d *domain.ItemData, v string) { d.OutOfScope = &v },
		"spec_ref":     func(d *domain.ItemData, v string) { d.SpecRef = &v },
		"touches":      func(d *domain.ItemData, v string) { d.Touches = &[]string{"web/", v} },
		"source":       func(d *domain.ItemData, v string) { d.Source = &domain.ItemSource{Kind: "plan", ExternalID: v} },
	}
	refused := func(what, field string, c scanner.Canary, err error) {
		t.Helper()
		if !errors.Is(err, itemsvc.ErrSecret) || !strings.HasSuffix(err.Error(), ": "+field) {
			t.Errorf("canary %s, %s: %v; want a secret in %s", c.Name, what, err, field)
		}
		if err != nil && strings.Contains(err.Error(), c.Needle) {
			t.Errorf("canary %s, %s: the error repeats the secret", c.Name, what)
		}
	}
	canaries := scanner.Canaries()
	if len(canaries) != 12 {
		t.Fatalf("anchor: %d canaries", len(canaries))
	}
	gen := int64(0)
	for _, c := range canaries {
		for field, plant := range texts {
			d := domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, ItemFields: domain.ItemFields{Title: ptr("t")}}
			plant(&d, c.Value)
			_, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", d)
			refused("propose "+field, field, c, err)
			_, _, err = svc.Create(ctx, itOperator, "cli", domain.OpAdd, "", d)
			refused("add "+field, field, c, err)
			d = domain.ItemData{}
			plant(&d, c.Value)
			_, err = svc.Apply(ctx, itOperator, "cli", "DEMO-1", domain.OpSet, d)
			refused("set "+field, field, c, err)
		}
		_, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", domain.ItemData{Project: "demo-app", Kind: domain.ItemTask,
			DedupKey: c.Value, ItemFields: domain.ItemFields{Title: ptr("t")}})
		refused("propose dedup_key", "dedup_key", c, err)
		for _, m := range []struct {
			op    domain.ItemOp
			by    domain.Principal
			field string
			d     domain.ItemData
		}{
			{domain.OpClaim, itAgent, "holder", domain.ItemData{ClaimGen: &gen, Holder: c.Value}},
			{domain.OpBlock, itOperator, "reason", domain.ItemData{BlockKind: domain.BlockApproval, Reason: c.Value}},
			{domain.OpUnblock, itOperator, "answer", domain.ItemData{Answer: c.Value}},
			{domain.OpDrop, itOperator, "reason", domain.ItemData{Reason: c.Value}},
		} {
			_, err := svc.Apply(ctx, m.by, "cli", "DEMO-1", m.op, m.d)
			refused(string(m.op)+" "+m.field, m.field, c, err)
		}
	}

	const grep = `SELECT (SELECT count(*) FROM item i WHERE strpos(i::text, $1) > 0) + (SELECT count(*) FROM item_event e WHERE strpos(e::text, $1) > 0)`
	held := func(s string) (n int) {
		t.Helper()
		if err := app.QueryRow(ctx, grep, s).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := held(anchor); n != 2 {
		t.Fatalf("anchor: %d places hold the clean goal; want the row and its event", n)
	}
	for _, c := range canaries {
		if n := held(c.Needle); n != 0 {
			t.Errorf("canary %s is held in %d places", c.Name, n)
		}
	}
	var rows, events int
	if err := app.QueryRow(ctx, `SELECT (SELECT count(*) FROM item), (SELECT count(*) FROM item_event)`).Scan(&rows, &events); err != nil || rows != 1 || events != 3 {
		t.Errorf("%d rows, %d events, %v; want DEMO-1 and its add, ready and set", rows, events, err)
	}
}
