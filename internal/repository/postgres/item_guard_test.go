package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func itemProposal(project, run string) domain.ItemData {
	return domain.ItemData{Project: project, Kind: domain.ItemTask, Run: run, ItemFields: domain.ItemFields{Title: ptr("t")}}
}

// Agents file 3 a run, 10 a project a day and 30 a day in all; the operator
// is not counted and never refused.
func TestItemProposalQuota(t *testing.T) {
	svc, _, _ := itemDB(t)
	ctx := context.Background()
	at := itemT0
	svc.Now = func() time.Time { return at }
	propose := func(project, run string, want string) {
		t.Helper()
		_, created, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", itemProposal(project, run))
		if want == "" && (err != nil || !created) {
			t.Fatalf("propose in %s by run %q: %v", project, run, err)
		}
		if want != "" && (!errors.Is(err, domain.ErrItemQuota) || !strings.Contains(err.Error(), want)) {
			t.Fatalf("propose in %s by run %q: %v, want a quota refusal with %q", project, run, err, want)
		}
	}
	for range 3 {
		propose("p-a", "run-1", "")
	}
	propose("p-b", "run-1", "this run")
	for range 7 {
		propose("p-a", "", "")
	}
	propose("p-a", "run-2", "in this project")
	itemAdd(t, svc, "DEMO-1", domain.ItemData{Project: "p-a", Kind: domain.ItemTask, ItemFields: domain.ItemFields{Title: ptr("t")}}, domain.ItemBacklog)
	for i := range 20 {
		propose(fmt.Sprintf("q-%c", 'a'+i%2), "", "")
	}
	propose("p-c", "", "across all projects")
	if _, _, err := svc.Create(ctx, itOperator, "cli", domain.OpPropose, "", itemProposal("p-a", "run-1")); err != nil {
		t.Fatalf("the operator is refused: %v", err)
	}
	at = at.Add(24 * time.Hour)
	propose("p-a", "", "")
	propose("p-a", "run-1", "this run")
}

func TestItemAddOnAnothersDedupKey(t *testing.T) {
	svc, _, _ := itemDB(t)
	ctx := context.Background()
	d := itemProposal("demo-app", "")
	d.DedupKey = "k1"
	it, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", d)
	if err != nil {
		t.Fatal(err)
	}
	mine := itemSpec()
	mine.DedupKey = "k1"
	if _, _, err = svc.Create(ctx, itOperator, "cli", domain.OpAdd, "", mine); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), it.ID) {
		t.Fatalf("add over an agent's key: %v, want a conflict naming %s", err, it.ID)
	}
	mine.DedupKey = "k2"
	itemAdd(t, svc, "DEMO-70", mine, domain.ItemReady)
	if again, created, err := svc.Create(ctx, itOperator, "cli", domain.OpAdd, "", mine); err != nil || created || again.ID != "DEMO-70" {
		t.Fatalf("anchor: his own retry: %s %v %v", again.ID, created, err)
	}
	if _, _, err = svc.Create(ctx, itOperator, "cli", domain.OpAdd, "DEMO-71", mine); !errors.Is(err, domain.ErrItemConflict) {
		t.Fatalf("add of another id on his key: %v", err)
	}
}

// A set and an unblock move claim_gen, and an agent's block carries the one
// it holds.
func TestItemStaleClaimAndBlock(t *testing.T) {
	svc, _, _ := itemDB(t)
	ctx := context.Background()
	read := itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Goal: ptr("another")}}, domain.ItemReady)
	if _, err := svc.Apply(ctx, itAgent, "cli", "DEMO-1", domain.OpClaim, domain.ItemData{ClaimGen: &read.ClaimGen}); !errors.Is(err, domain.ErrItemConflict) {
		t.Fatalf("a claim on the old spec: %v", err)
	}
	first := itemClaim(t, svc, "DEMO-1")
	ask := func(gen *int64) domain.ItemData {
		return domain.ItemData{ClaimGen: gen, BlockKind: domain.BlockNeedsInput, Reason: "which?"}
	}
	blocked := itemMove(t, svc, itAgent, "DEMO-1", domain.OpBlock, ask(&first.ClaimGen), domain.ItemBlocked)
	back := itemMove(t, svc, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{Answer: "this"}, domain.ItemReady)
	if back.ClaimGen == blocked.ClaimGen {
		t.Error("an unblock leaves claim_gen")
	}
	itemClaim(t, svc, "DEMO-1")
	for name, gen := range map[string]*int64{"stale": &first.ClaimGen, "missing": nil} {
		if _, err := svc.Apply(ctx, itAgent, "cli", "DEMO-1", domain.OpBlock, ask(gen)); !errors.Is(err, domain.ErrItemConflict) {
			t.Errorf("a block with a %s gen: %v", name, err)
		}
	}
}

// Each stored check is one name, whatever the join looks like.
func TestItemChecksElementCheck(t *testing.T) {
	_, _, su := itemDB(t)
	ins := func(checks string) error {
		_, err := su.Exec(context.Background(), `INSERT INTO item (id, project, kind, title, state, origin_trust, checks, created_at, updated_at, last_seq)
			VALUES ('DEMO-9', 'demo-app', 'task', 't', 'backlog', 'operator', $1::text[], now(), now(), 1) ON CONFLICT (id) DO NOTHING`, checks)
		return err
	}
	for _, bad := range []string{`{"a b"}`, `{""}`, `{a,NULL}`, `{a,"b c"}`} {
		if ins(bad) == nil {
			t.Errorf("checks %s stored", bad)
		}
	}
	if err := ins(`{a,b-1}`); err != nil {
		t.Errorf("anchor: %v", err)
	}
}

// What the operator proposes is his own: it spends none of the agents' day.
func TestItemOperatorProposalsSpendNoQuota(t *testing.T) {
	svc, _, _ := itemDB(t)
	svc.Now = func() time.Time { return itemT0 }
	for i := range domain.ProposalsPerClassDay {
		if _, _, err := svc.Create(context.Background(), itOperator, "cli", domain.OpPropose, "", itemProposal("demo-app", "run-1")); err != nil {
			t.Fatalf("operator proposal %d: %v", i+1, err)
		}
	}
	if _, created, err := svc.Create(context.Background(), itAgent, "cli", domain.OpPropose, "", itemProposal("demo-app", "run-1")); err != nil || !created {
		t.Errorf("an agent's first proposal of the day: created %v, %v", created, err)
	}
}

// A key that Postgres cannot even encode is the caller's error, before any
// read.
func TestItemCreateChecksKeysFirst(t *testing.T) {
	svc, _, _ := itemDB(t)
	for name, edit := range map[string]func(*domain.ItemData){
		"project": func(d *domain.ItemData) { d.Project = "a\x00" }, "parent": func(d *domain.ItemData) { d.Parent = "DEMO-\x00" },
		"dedup key": func(d *domain.ItemData) { d.DedupKey = "k\x00" }, "run": func(d *domain.ItemData) { d.Run = "r\x00" },
	} {
		d := itemProposal("demo-app", "")
		edit(&d)
		if _, _, err := svc.Create(context.Background(), itAgent, "cli", domain.OpPropose, "DEMO-1", d); !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(err.Error(), name) {
			t.Errorf("a NUL in %s: %v; want invalid, naming it", name, err)
		}
	}
}

// A writer stuck behind another gives its connection back and says busy;
// reads go on through the read-only pool meanwhile.
func TestItemWriterLockWaitIsBounded(t *testing.T) {
	svc, app, su := itemDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	gate, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(itemLockKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Apply(ctx, itOperator, "cli", "DEMO-1", domain.OpDrop, domain.ItemData{}); !errors.Is(err, domain.ErrItemBusy) {
		t.Errorf("a write behind a held lock: %v; want busy", err)
	}
	app.Close() // the board and an item's journal never touch it
	if evs, err := svc.Events(ctx, "DEMO-1"); err != nil || len(evs) != 2 {
		t.Errorf("events with the write pool gone: %d, %v; want 2", len(evs), err)
	}
}
