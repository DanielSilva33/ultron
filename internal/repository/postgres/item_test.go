package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

const (
	itOperator = domain.PrincipalOperator
	itAgent    = domain.PrincipalAgent
	itBrain    = domain.PrincipalBrain
)

var (
	itemT0  = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	itemSHA = strings.Repeat("a", 40)
)

// itemDB returns the service over the brain's role, with a clock that
// moves one second per event, and the superuser pool.
func itemDB(t *testing.T) (svc itemsvc.Service, app, su *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	su = db.Pool(t, "")
	if _, err := Migrate(context.Background(), su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	app = db.Pool(t, "ultron_app")
	var (
		mu sync.Mutex
		n  int
	)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		n++
		return itemT0.Add(time.Duration(n) * time.Second)
	}
	return itemsvc.Service{Store: Item{Pool: app}, Read: Item{Pool: db.Pool(t, "ultron_ro")}, Now: now}, app, su
}

// itemSpec is a task that meets every ready condition.
func itemSpec(deps ...string) domain.ItemData {
	return domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, ItemFields: domain.ItemFields{
		Title: ptr("t"), Goal: ptr("g"), Accept: ptr("a"), Class: ptr("small"), Checks: &[]string{"check"}, Deps: &deps}}
}

func itemAdd(t *testing.T, svc itemsvc.Service, id string, d domain.ItemData, want domain.ItemState) domain.Item {
	t.Helper()
	it, created, err := svc.Create(context.Background(), itOperator, "cli", domain.OpAdd, id, d)
	if err != nil || !created || it.State != want {
		t.Fatalf("add %s: state %q, created %v, %v; want %s", id, it.State, created, err, want)
	}
	return it
}

func itemMove(t *testing.T, svc itemsvc.Service, by domain.Principal, id string, op domain.ItemOp, d domain.ItemData, want domain.ItemState) domain.Item {
	t.Helper()
	it, err := svc.Apply(context.Background(), by, "cli", id, op, d)
	if err != nil || it.State != want {
		t.Fatalf("%s %s by %s: state %q, %v; want %s", op, id, by, it.State, err, want)
	}
	return it
}

func itemClaim(t *testing.T, svc itemsvc.Service, id string) domain.Item {
	t.Helper()
	cur, err := svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return itemMove(t, svc, itAgent, id, domain.OpClaim, domain.ItemData{ClaimGen: &cur.ClaimGen, Holder: "run-1"}, domain.ItemRunning)
}

// itemLand takes a ready item to done: an agent claims, code does the rest.
func itemLand(t *testing.T, svc itemsvc.Service, id string) {
	t.Helper()
	itemClaim(t, svc, id)
	itemMove(t, svc, itBrain, id, domain.OpReview, domain.ItemData{HeadSHA: itemSHA}, domain.ItemReview)
	itemMove(t, svc, itBrain, id, domain.OpLand, domain.ItemData{HeadSHA: itemSHA, ReviewRun: "run-2"}, domain.ItemLanding)
	itemMove(t, svc, itBrain, id, domain.OpWatch, domain.ItemData{LandedSHA: itemSHA, LandProof: domain.ProofLocal}, domain.ItemWatching)
	itemMove(t, svc, itBrain, id, domain.OpDone, domain.ItemData{}, domain.ItemDone)
}

func itemLast(t *testing.T, svc itemsvc.Service, id string) domain.ItemEvent {
	t.Helper()
	evs, err := svc.Events(context.Background(), id)
	if err != nil || len(evs) == 0 {
		t.Fatalf("events of %s: %d, %v", id, len(evs), err)
	}
	return evs[len(evs)-1]
}

// itemBoard is the served list, in order.
func itemBoard(t *testing.T, svc itemsvc.Service, f domain.ItemFilter) (ids []string, page domain.ItemPage) {
	t.Helper()
	page, err := svc.Board(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range page.Items {
		ids = append(ids, v.ID)
	}
	return ids, page
}

func itemState(t *testing.T, svc itemsvc.Service, id string) domain.ItemState {
	t.Helper()
	it, err := svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return it.State
}

// backlog -> ready is the brain's, in the transaction of the move that
// completes the spec. Each condition alone keeps the item in backlog.
func TestItemReadyConditions(t *testing.T) {
	svc, _, _ := itemDB(t)
	itemAdd(t, svc, "DEMO-90", itemSpec(), domain.ItemReady)
	if ev := itemLast(t, svc, "DEMO-90"); ev.Op != domain.OpReady || ev.By != itBrain || ev.Channel != "code" {
		t.Fatalf("a complete spec: last event %s by %s on %s; want ready by brain on code", ev.Op, ev.By, ev.Channel)
	}
	for i, c := range []struct {
		name  string
		strip func(*domain.ItemData)
		fix   domain.ItemFields
	}{
		{"goal", func(d *domain.ItemData) { d.Goal = nil }, domain.ItemFields{Goal: ptr("g")}},
		{"accept", func(d *domain.ItemData) { d.Accept = nil }, domain.ItemFields{Accept: ptr("a")}},
		{"class", func(d *domain.ItemData) { d.Class = nil }, domain.ItemFields{Class: ptr("small")}},
		{"checks", func(d *domain.ItemData) { d.Checks = nil }, domain.ItemFields{Checks: &[]string{"check"}}},
		{"a dep that is not done", func(d *domain.ItemData) { d.Deps = &[]string{"DEMO-90"} }, domain.ItemFields{Deps: &[]string{}}},
	} {
		id := fmt.Sprintf("DEMO-%d", i+1)
		d := itemSpec()
		c.strip(&d)
		it, _, err := svc.Create(context.Background(), itOperator, "cli", domain.OpAdd, id, d)
		if err != nil || it.State != domain.ItemBacklog {
			t.Errorf("without %s: state %q, %v; want backlog", c.name, it.State, err)
			continue
		}
		itemMove(t, svc, itOperator, id, domain.OpSet, domain.ItemData{ItemFields: c.fix}, domain.ItemReady)
		if ev := itemLast(t, svc, id); ev.Op != domain.OpReady || ev.By != itBrain {
			t.Errorf("%s fixed: last event %s by %s; want ready by brain", c.name, ev.Op, ev.By)
		}
	}
}

// A set that opens a dependency takes a ready item out of the queue; the
// landing puts it back. A set to deps that are done leaves it there.
func TestItemSetDepsOnReady(t *testing.T) {
	svc, _, _ := itemDB(t)
	deps := func(ids ...string) domain.ItemData { return domain.ItemData{ItemFields: domain.ItemFields{Deps: &ids}} }
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-2", itemSpec(), domain.ItemReady)
	itemMove(t, svc, itOperator, "DEMO-2", domain.OpSet, deps("DEMO-1"), domain.ItemBacklog)
	gen := int64(0)
	if _, err := svc.Apply(context.Background(), itAgent, "cli", "DEMO-2", domain.OpClaim, domain.ItemData{ClaimGen: &gen}); !errors.Is(err, domain.ErrItemConflict) {
		t.Errorf("a claim on an item that waits: %v; want conflict", err)
	}
	itemLand(t, svc, "DEMO-1")
	if got := itemState(t, svc, "DEMO-2"); got != domain.ItemReady {
		t.Errorf("DEMO-2 after DEMO-1 landed: %s; want ready", got)
	}
	itemAdd(t, svc, "DEMO-3", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-4", itemSpec(), domain.ItemReady)
	itemMove(t, svc, itOperator, "DEMO-3", domain.OpSet, deps("DEMO-1", "DEMO-1"), domain.ItemReady)
	if ev := itemLast(t, svc, "DEMO-3"); ev.Op != domain.OpSet {
		t.Errorf("last event %s; want the set, with no trip through backlog", ev.Op)
	}
	itemMove(t, svc, itOperator, "DEMO-3", domain.OpSet, deps("DEMO-1", "DEMO-4"), domain.ItemBacklog)
	if err := svc.Verify(context.Background()); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// A dep that can never be done is refused by every verb that names deps,
// and by the replay; nothing is journaled for it.
func TestItemDepsThatNeverLand(t *testing.T) {
	svc, _, su := itemDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-E", domain.ItemData{Project: "demo-app", Kind: domain.ItemEpic, ItemFields: domain.ItemFields{Title: ptr("e")}}, domain.ItemBacklog)
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-2", itemSpec("DEMO-1"), domain.ItemBacklog)
	itemAdd(t, svc, "DEMO-3", itemSpec("DEMO-2"), domain.ItemBacklog)
	events := func() (n int) {
		if err := su.QueryRow(ctx, `SELECT count(*) FROM item_event`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := events()
	for name, c := range map[string]struct {
		op   domain.ItemOp
		deps []string
		want string
	}{
		"add, missing":     {domain.OpAdd, []string{"DEMO-1", "DEMO-404"}, "DEMO-404 does not exist"},
		"propose, missing": {domain.OpPropose, []string{"DEMO-404"}, "DEMO-404 does not exist"},
		"set, missing":     {domain.OpSet, []string{"DEMO-404"}, "DEMO-404 does not exist"},
		"add, epic":        {domain.OpAdd, []string{"DEMO-E"}, "DEMO-E is an epic"},
		"set, epic":        {domain.OpSet, []string{"DEMO-E"}, "DEMO-E is an epic"},
		"set, cycle of 2":  {domain.OpSet, []string{"DEMO-2"}, "DEMO-2 waits on DEMO-1 in turn"},
		"set, cycle of 3":  {domain.OpSet, []string{"DEMO-3"}, "DEMO-3 waits on DEMO-1 in turn"},
	} {
		var err error
		if c.op == domain.OpSet {
			_, err = svc.Apply(ctx, itOperator, "cli", "DEMO-1", c.op, domain.ItemData{ItemFields: domain.ItemFields{Deps: &c.deps}})
		} else {
			_, _, err = svc.Create(ctx, itOperator, "cli", c.op, "DEMO-9", itemSpec(c.deps...))
		}
		if !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(fmt.Sprint(err), c.want) {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
	}
	if n := events(); n != before {
		t.Errorf("the refusals journaled %d events", n-before)
	}
	// Two ways to one item is no cycle.
	itemAdd(t, svc, "DEMO-4", itemSpec("DEMO-1", "DEMO-2", "DEMO-3"), domain.ItemBacklog)
	if err := svc.Verify(ctx); err != nil {
		t.Fatalf("the journal does not fold to the rows: %v", err)
	}
	for _, dep := range []string{"DEMO-404", "DEMO-E", "DEMO-3"} {
		evs, _, err := Item{Pool: su}.Journal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, domain.ItemEvent{Seq: 999, ItemID: "DEMO-1", Op: domain.OpSet, By: itOperator, Channel: "cli", At: itemT0,
			Data: domain.ItemData{ItemFields: domain.ItemFields{Deps: &[]string{dep}}}})
		if _, err := domain.ReplayItems(evs); !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(fmt.Sprint(err), "seq 999") || !strings.Contains(fmt.Sprint(err), dep) {
			t.Errorf("a forged set to %s replays: %v", dep, err)
		}
	}
}

// A block is not a way around the ready conditions: an unblock goes back
// to where the block found the item, and the row keeps both facts.
func TestItemUnblockKeepsTheGate(t *testing.T) {
	svc, _, _ := itemDB(t)
	bare := domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, ItemFields: domain.ItemFields{Title: ptr("t")}}
	it := itemAdd(t, svc, "DEMO-1", bare, domain.ItemBacklog)
	if it.ApprovedAt == nil {
		t.Fatal("the operator's add left no approval")
	}
	for _, by := range []domain.Principal{itOperator, itBrain} {
		itemMove(t, svc, by, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockTransient, Reason: "later"}, domain.ItemBlocked)
		if got, err := svc.Get(context.Background(), "DEMO-1"); err != nil || got.BlockFrom != domain.ItemBacklog {
			t.Fatalf("stored block_from %q, %v; want backlog", got.BlockFrom, err)
		}
		itemMove(t, svc, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{}, domain.ItemBacklog)
	}
	// A spec completed while blocked: back to backlog, then ready by the brain.
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "which one?"}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: itemSpec().ItemFields}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{}, domain.ItemReady)
	if ev := itemLast(t, svc, "DEMO-1"); ev.Op != domain.OpReady || ev.By != itBrain {
		t.Errorf("last event %s by %s; want ready by the brain", ev.Op, ev.By)
	}
	// A set that satisfies a dependency block lifts it: no landing would.
	itemAdd(t, svc, "DEMO-5", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-6", itemSpec("DEMO-5"), domain.ItemBacklog)
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockDependency, Reason: "waits on DEMO-5"}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Priority: ptr(1)}}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Deps: &[]string{}}}, domain.ItemReady)
	// Another kind of block is not the deps' to lift.
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockApproval, Reason: "hold"}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Deps: &[]string{}}}, domain.ItemBlocked)
	// Review goes back to review.
	itemClaim(t, svc, "DEMO-1")
	itemMove(t, svc, itBrain, "DEMO-1", domain.OpReview, domain.ItemData{HeadSHA: itemSHA}, domain.ItemReview)
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockApproval, Reason: "hold"}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{}, domain.ItemReview)
	// A dependency block found in backlog: the landing lifts it all the way.
	itemAdd(t, svc, "DEMO-2", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-3", itemSpec("DEMO-2"), domain.ItemBacklog)
	itemMove(t, svc, itBrain, "DEMO-3", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockDependency, Reason: "waits on DEMO-2"}, domain.ItemBlocked)
	itemLand(t, svc, "DEMO-2")
	if got := itemState(t, svc, "DEMO-3"); got != domain.ItemReady {
		t.Errorf("DEMO-3 after DEMO-2 landed: %s; want ready", got)
	}
	if err := svc.Verify(context.Background()); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// A dependency that reaches done frees what waits on it, in its own
// transaction: backlog items become ready, a dependency block is lifted.
func TestItemDependentsPromotion(t *testing.T) {
	svc, _, _ := itemDB(t)
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-2", itemSpec(), domain.ItemReady)
	itemAdd(t, svc, "DEMO-3", itemSpec("DEMO-1"), domain.ItemBacklog)
	itemAdd(t, svc, "DEMO-4", itemSpec(), domain.ItemReady)
	itemMove(t, svc, itOperator, "DEMO-4", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Deps: &[]string{"DEMO-1"}}}, domain.ItemBacklog)
	itemMove(t, svc, itBrain, "DEMO-4", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockDependency, Reason: "waits on DEMO-1"}, domain.ItemBlocked)
	itemAdd(t, svc, "DEMO-5", itemSpec("DEMO-1", "DEMO-2"), domain.ItemBacklog)
	// Blocked on a question, not on the dependency: code leaves it alone.
	itemAdd(t, svc, "DEMO-6", itemSpec("DEMO-1"), domain.ItemBacklog)
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "which one?"}, domain.ItemBlocked)

	itemLand(t, svc, "DEMO-1")
	done := itemLast(t, svc, "DEMO-1")
	for id, want := range map[string]struct {
		state domain.ItemState
		op    domain.ItemOp
	}{
		"DEMO-3": {domain.ItemReady, domain.OpReady},
		"DEMO-4": {domain.ItemReady, domain.OpReady},
		"DEMO-5": {domain.ItemBacklog, domain.OpAdd},
		"DEMO-6": {domain.ItemBlocked, domain.OpBlock},
	} {
		ev := itemLast(t, svc, id)
		if got := itemState(t, svc, id); got != want.state || ev.Op != want.op {
			t.Errorf("%s after DEMO-1 landed: %s, last event %s; want %s, %s", id, got, ev.Op, want.state, want.op)
		}
		if want.state == domain.ItemReady && (ev.By != itBrain || ev.Seq < done.Seq || !ev.At.Equal(done.At)) {
			t.Errorf("%s: freed by %s at seq %d (%s); want the brain, after seq %d, at the done's clock", id, ev.By, ev.Seq, ev.At, done.Seq)
		}
	}
	itemLand(t, svc, "DEMO-2")
	if got := itemState(t, svc, "DEMO-5"); got != domain.ItemReady {
		t.Errorf("DEMO-5 after both deps landed: %s; want ready", got)
	}
	if err := svc.Verify(context.Background()); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// 19 section 2: the claim is an UPDATE guarded on the state and generation
// the claimer read, judged by rows affected. Two transactions that both
// read the ready row: the second waits on the first and writes nothing.
func TestItemTwoClaimsOneWinner(t *testing.T) {
	svc, app, _ := itemDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)

	type claim struct {
		tx   pgx.Tx
		cur  domain.Item
		next domain.Item
		ev   domain.ItemEvent
	}
	var cs [2]claim
	for i := range cs {
		c := &cs[i]
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		cur, _, err := getItem(ctx, tx, "DEMO-1")
		if err != nil || cur.State != domain.ItemReady || cur.ClaimGen != 0 {
			t.Fatalf("claimer %d read %s gen %d, %v", i, cur.State, cur.ClaimGen, err)
		}
		ev := domain.ItemEvent{ItemID: "DEMO-1", Op: domain.OpClaim, By: itAgent, Channel: "cli", At: itemT0.Add(time.Hour),
			Data: domain.ItemData{ClaimGen: ptr(int64(0)), Holder: fmt.Sprintf("run-%d", i)}}
		next, err := cur.Apply(ev, domain.ItemFacts{DepsDone: true})
		if err != nil {
			t.Fatal(err)
		}
		*c = claim{tx, cur, next, ev}
	}
	if _, err := writeItem(ctx, cs[0].tx, cs[0].cur, cs[0].ev, cs[0].next); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := writeItem(ctx, cs[1].tx, cs[1].cur, cs[1].ev, cs[1].next)
		second <- err
	}()
	first, waiter := cs[0].tx.Conn().PgConn().PID(), cs[1].tx.Conn().PgConn().PID()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var by []int32
		if err := app.QueryRow(ctx, `SELECT pg_blocking_pids($1)`, int32(waiter)).Scan(&by); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(by, int32(first)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second claim never waited on the first (blocked by %v)", by)
		}
	}
	if err := cs[0].tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(fmt.Sprint(err), "moved since it was read") {
		t.Fatalf("second claim: %v; want a conflict: the item moved since it was read", err)
	}
	// The loser's event is journaled in its transaction: only a rollback is left.
	if err := cs[1].tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	it, err := svc.Get(ctx, "DEMO-1")
	var claims int
	if err2 := app.QueryRow(ctx, `SELECT count(*) FROM item_event WHERE item_id = 'DEMO-1' AND op = 'claim'`).Scan(&claims); err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	if it.State != domain.ItemRunning || it.ClaimGen != 1 || claims != 1 || itemLast(t, svc, "DEMO-1").Data.Holder != "run-0" {
		t.Errorf("after two claims: %s gen %d, %d claim events; want running, gen 1, one event, held by run-0", it.State, it.ClaimGen, claims)
	}
	if err := svc.Verify(ctx); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// Writers queue on the item lock: two claims through the service run one
// after the other, so the loser re-reads the row and is refused by the
// rules before it journals anything.
func TestItemWritersQueue(t *testing.T) {
	svc, app, su := itemDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)

	gate, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(itemLockKey)); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for i := range 2 {
		go func() {
			_, err := svc.Apply(ctx, itAgent, "cli", "DEMO-1", domain.OpClaim, domain.ItemData{ClaimGen: ptr(int64(0)), Holder: fmt.Sprintf("run-%d", i)})
			errs <- err
		}()
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 2 writers wait on the item lock", waiting)
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	a, b := <-errs, <-errs
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, domain.ErrItemConflict) || !strings.Contains(fmt.Sprint(b), "does not apply to an item in running") {
		t.Fatalf("two claims: %v and %v; want one winner and one refused from running", a, b)
	}
	var events int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM item_event WHERE item_id = 'DEMO-1' AND op = 'claim'`).Scan(&events); err != nil || events != 1 {
		t.Errorf("claim events: %d, %v; want 1", events, err)
	}
}

// A writer that skips the item lock moves the row under a write: the guard
// matches nothing, and the event already journaled is rolled back even
// when the caller swallows the error (the service does, for derived moves).
func TestItemLostWriteRollsBack(t *testing.T) {
	svc, app, su := itemDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	rogue, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rogue.Rollback(ctx)
	if _, err := rogue.Exec(ctx, `UPDATE item SET claim_gen = 5 WHERE id = 'DEMO-1'`); err != nil {
		t.Fatal(err)
	}
	var applied error
	wrote := make(chan error, 1)
	go func() {
		wrote <- Item{Pool: app}.Write(ctx, func(tx domain.ItemTx) error {
			_, applied = tx.Apply(ctx, domain.ItemEvent{ItemID: "DEMO-1", Op: domain.OpClaim, By: itAgent, Channel: "cli", At: itemT0.Add(time.Hour),
				Data: domain.ItemData{ClaimGen: ptr(int64(0))}})
			return nil
		})
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'transactionid'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write never waited on the rogue row lock")
		}
	}
	if err := rogue.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; !errors.Is(err, domain.ErrItemConflict) || !errors.Is(applied, domain.ErrItemConflict) || !strings.Contains(fmt.Sprint(err), "moved since it was read") {
		t.Fatalf("write: %v, apply: %v; want both lost", err, applied)
	}
	var claims int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM item_event WHERE op = 'claim'`).Scan(&claims); err != nil || claims != 0 {
		t.Errorf("claim events after a lost write: %d, %v; want 0", claims, err)
	}
	if got := itemState(t, svc, "DEMO-1"); got != domain.ItemReady {
		t.Errorf("state after a lost write: %s; want ready", got)
	}
}

// Ids, idempotency and refusals: what a refused or repeated call leaves
// behind is nothing.
func TestItemCreate(t *testing.T) {
	svc, app, _ := itemDB(t)
	ctx := context.Background()
	count := func(table string) (n int) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if it := itemAdd(t, svc, "", itemSpec(), domain.ItemReady); it.ID != "DEMOAPP-1" || it.OriginTrust != domain.TrustOperator {
		t.Fatalf("first generated id %q, trust %q; want DEMOAPP-1 from the operator", it.ID, it.OriginTrust)
	}
	// An imported id took the next number: the counter skips it.
	itemAdd(t, svc, "DEMOAPP-2", itemSpec(), domain.ItemReady)
	if it := itemAdd(t, svc, "", itemSpec(), domain.ItemReady); it.ID != "DEMOAPP-3" {
		t.Errorf("generated id after an imported DEMOAPP-2: %q; want DEMOAPP-3", it.ID)
	}

	// An agent's proposal carries no authority field; the refusal burns no number.
	d := itemSpec()
	_, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", d)
	if !errors.Is(err, domain.ErrItemForbidden) || !strings.Contains(fmt.Sprint(err), "is set by the operator only") {
		t.Errorf("an agent proposed a class: %v; want forbidden", err)
	}
	d.Class, d.Checks, d.DedupKey = nil, nil, "finding:abc"
	events := count("item_event")
	p, created, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", d)
	if err != nil || !created || p.ID != "DEMOAPP-4" || p.State != domain.ItemProposed || p.OriginTrust != domain.TrustAgent {
		t.Fatalf("proposal: %q %s trust %q created %v, %v; want DEMOAPP-4 proposed by an agent", p.ID, p.State, p.OriginTrust, created, err)
	}
	// The same key again is the same item: no row, no event, no number.
	again, created, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "", d)
	if err != nil || created || again.ID != p.ID || count("item_event") != events+1 || count("item") != 4 {
		t.Errorf("same dedup key: %q created %v, %v, %d events, %d items; want %s again, nothing written", again.ID, created, err, count("item_event")-events, count("item"), p.ID)
	}
	if _, created, err = svc.Create(ctx, "", "cli", domain.OpPropose, "", d); !errors.Is(err, domain.ErrItemForbidden) || created {
		t.Errorf("a caller with no principal and a known key: %v; want forbidden before the dedup read", err)
	}

	events = count("item_event")
	for name, c := range map[string]struct {
		by   domain.Principal
		id   string
		op   domain.ItemOp
		d    domain.ItemData
		is   error
		want string
	}{
		"an agent approves":      {itAgent, p.ID, domain.OpApprove, domain.ItemData{}, domain.ErrItemForbidden, "approve is not the agent's to do"},
		"an agent sets a class":  {itAgent, p.ID, domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Class: ptr("big")}}, domain.ErrItemForbidden, "set is not the agent's to do"},
		"the operator claims":    {itOperator, "DEMOAPP-1", domain.OpClaim, domain.ItemData{ClaimGen: ptr(int64(0))}, domain.ErrItemForbidden, "claim is not the operator's to do"},
		"a claim on a stale gen": {itAgent, "DEMOAPP-1", domain.OpClaim, domain.ItemData{ClaimGen: ptr(int64(7))}, domain.ErrItemConflict, "claim lost"},
		"an unknown item":        {itOperator, "DEMOAPP-99", domain.OpDrop, domain.ItemData{}, domain.ErrItemNotFound, "DEMOAPP-99"},
		"add through Apply":      {itOperator, "DEMOAPP-98", domain.OpAdd, itemSpec(), domain.ErrItemInvalid, "creates an item"},
	} {
		if _, err := svc.Apply(ctx, c.by, "cli", c.id, c.op, c.d); !errors.Is(err, c.is) || !strings.Contains(fmt.Sprint(err), c.want) {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
	}
	if _, _, err := svc.Create(ctx, itOperator, "cli", domain.OpAdd, "DEMOAPP-1", itemSpec()); !errors.Is(err, domain.ErrItemConflict) {
		t.Errorf("add over an existing id: %v; want a conflict", err)
	}
	if got := count("item_event"); got != events {
		t.Errorf("the refusals journaled %d events", got-events)
	}
	// Positive anchor: the operator does what the agent could not.
	itemMove(t, svc, itOperator, p.ID, domain.OpApprove, domain.ItemData{}, domain.ItemBacklog)
	itemMove(t, svc, itOperator, p.ID, domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Class: ptr("big"), Checks: &[]string{"check"}}}, domain.ItemReady)

	itemMove(t, svc, itOperator, "DEMOAPP-2", domain.OpDrop, domain.ItemData{Reason: "duplicate"}, domain.ItemDropped)
	itemMove(t, svc, itOperator, "DEMOAPP-3", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Priority: ptr(0)}}, domain.ItemReady)
	if ids, page := itemBoard(t, svc, domain.ItemFilter{Project: "demo-app"}); len(ids) != 3 || ids[0] != "DEMOAPP-3" || ids[1] != "DEMOAPP-1" || page.More {
		t.Errorf("list after a drop and a P0: %v, more %v; want 3, DEMOAPP-3 first", ids, page.More)
	}
	if ids, _ := itemBoard(t, svc, domain.ItemFilter{State: domain.ItemDropped}); len(ids) != 1 || ids[0] != "DEMOAPP-2" {
		t.Errorf("dropped: %v; want DEMOAPP-2", ids)
	}
	if _, err := svc.Board(ctx, domain.ItemFilter{State: "ready' OR '1'='1"}); !errors.Is(err, domain.ErrItemInvalid) {
		t.Errorf("an unknown state in a filter: %v; want invalid", err)
	}
	if got := itemsvc.Prefix("9"); got != "ITEM" {
		t.Errorf("prefix of a slug with no letters: %q", got)
	}
}

// The journal folds to the rows after a history that touches every column
// group, and each forgery is caught: an event the rules refuse, an event
// with no row change, a changed row, a row with no event.
func TestItemJournalReplay(t *testing.T) {
	svc, app, su := itemDB(t)
	ctx := context.Background()
	epic := itemSpec()
	epic.Kind = domain.ItemEpic
	itemAdd(t, svc, "DEMO-1", epic, domain.ItemBacklog)
	d := itemSpec()
	d.Parent, d.Class, d.Checks = "DEMO-1", nil, nil
	d.Context, d.OutOfScope, d.SpecRef = ptr("internal/service/item"), ptr("web/"), ptr("19-autonomy-loop.md#2")
	d.Touches, d.Priority, d.Order = &[]string{"migrations/", "internal/domain/item.go"}, ptr(1), ptr(-4)
	d.Source = &domain.ItemSource{Kind: "plan", ExternalID: "row 1", URL: "https://example.com/plan"}
	if _, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "DEMO-2", d); err != nil {
		t.Fatal(err)
	}
	itemMove(t, svc, itOperator, "DEMO-2", domain.OpApprove, domain.ItemData{}, domain.ItemBacklog)
	itemMove(t, svc, itOperator, "DEMO-2", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{
		Class: ptr("small"), Checks: &[]string{"unit", "check"}, MaxAttempts: ptr(5), BudgetTokens: ptr(int64(400000))}}, domain.ItemReady)
	itemClaim(t, svc, "DEMO-2")
	itemMove(t, svc, itAgent, "DEMO-2", domain.OpBlock, domain.ItemData{ClaimGen: ptr(int64(2)), BlockKind: domain.BlockNeedsInput, Reason: "which prefix?"}, domain.ItemBlocked)
	itemMove(t, svc, itOperator, "DEMO-2", domain.OpUnblock, domain.ItemData{Answer: "the slug"}, domain.ItemReady)
	itemClaim(t, svc, "DEMO-2")
	retry := itemT0.Add(-time.Hour + 1234567*time.Nanosecond)
	itemMove(t, svc, itBrain, "DEMO-2", domain.OpGit, domain.ItemData{Branch: ptr("item/DEMO-2"), Base: ptr("main"),
		Worktree: ptr("/Users/alice/demo-app/.worktrees/DEMO-2"), PRURL: ptr("https://example.com/pr/1"), LandAttempt: true, LandRetryAt: &retry}, domain.ItemRunning)
	itemMove(t, svc, itBrain, "DEMO-2", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockTransient, Reason: "limit", RunAfter: &retry}, domain.ItemBlocked)
	itemMove(t, svc, itBrain, "DEMO-2", domain.OpUnblock, domain.ItemData{}, domain.ItemReady)
	until := itemT0.Add(72*time.Hour + 1234567*time.Nanosecond)
	if got := itemMove(t, svc, itOperator, "DEMO-2", domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReady); got.LaneUntil == nil ||
		!got.LaneUntil.Equal(until.Truncate(time.Microsecond)) || got.LaneBy != "operator" {
		t.Errorf("after a grant: until %v by %q", got.LaneUntil, got.LaneBy)
	}
	itemLand(t, svc, "DEMO-2")
	itemAdd(t, svc, "DEMO-3", itemSpec("DEMO-2"), domain.ItemReady)
	itemMove(t, svc, itOperator, "DEMO-3", domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReady)
	if got := itemMove(t, svc, itOperator, "DEMO-3", domain.OpRevoke, domain.ItemData{}, domain.ItemReady); got.LaneUntil != nil || got.LaneBy != "" {
		t.Errorf("after a revoke: until %v by %q", got.LaneUntil, got.LaneBy)
	}
	itemMove(t, svc, itOperator, "DEMO-3", domain.OpDrop, domain.ItemData{Reason: "not needed"}, domain.ItemDropped)
	prop := itemSpec()
	prop.Class, prop.Checks = nil, nil
	if _, _, err := svc.Create(ctx, itAgent, "cli", domain.OpPropose, "DEMO-4", prop); err != nil {
		t.Fatal(err)
	}

	it, err := svc.Get(ctx, "DEMO-2")
	if err != nil || it.LandedSHA != itemSHA || it.LandedAt == nil || it.LandAttempts != 1 || it.Source == nil || it.Source.ExternalID != "row 1" ||
		it.BudgetTokens == nil || *it.BudgetTokens != 400000 || it.ClaimGen != 6 || it.Worktree == "" || it.Parent != "DEMO-1" || !slices.Equal(it.Checks, []string{"check", "unit"}) {
		t.Fatalf("DEMO-2 as stored: %+v, %v", it, err)
	}
	var events int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM item_event`).Scan(&events); err != nil || events < 20 {
		t.Fatalf("the history holds %d events, %v; want 20 or more", events, err)
	}
	if err := svc.Verify(ctx); err != nil {
		t.Fatalf("an honest history: %v", err)
	}

	const forge = `INSERT INTO item_event (item_id, op, by, channel, from_state, to_state, data, at)
		VALUES ('DEMO-4', 'approve', $1, 'cli', 'proposed', 'backlog', '{}', $2) RETURNING seq`
	for _, c := range []struct {
		name, do, undo string
		args           []any
		want           []string
	}{
		{"an approve journaled for an agent", forge, `DELETE FROM item_event WHERE seq = $1`, []any{"agent", itemT0.Add(time.Hour)},
			[]string{"(approve DEMO-4)", "approve is not the agent's to do"}},
		{"an approve the row never saw", forge, `DELETE FROM item_event WHERE seq = $1`, []any{"operator", itemT0.Add(time.Hour)},
			[]string{"DEMO-4 (", "State"}},
		{"a class written past the journal", `UPDATE item SET class = 'huge' WHERE id = 'DEMO-2' RETURNING 0::bigint`,
			`UPDATE item SET class = 'small' WHERE id = 'DEMO-2' AND $1 = 0`, nil, []string{"DEMO-2 (Class)"}},
		{"a row revived past the journal", `UPDATE item SET state = 'ready' WHERE id = 'DEMO-3' RETURNING 0::bigint`,
			`UPDATE item SET state = 'dropped' WHERE id = 'DEMO-3' AND $1 = 0`, nil, []string{"DEMO-3 (State)"}},
		{"a row with no event", `INSERT INTO item (id, project, kind, title, state, origin_trust, created_at, updated_at, last_seq)
			VALUES ('DEMO-9', 'demo-app', 'task', 't', 'backlog', 'agent', now(), now(), 0) RETURNING 0::bigint`,
			"", nil, []string{"DEMO-9 (no event)"}},
	} {
		// The brain's own role can forge every one of these: its grants allow it.
		var seq int64
		if err := app.QueryRow(ctx, c.do, c.args...).Scan(&seq); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := svc.Check(ctx)
		if !errors.Is(err, itemsvc.ErrDrift) {
			t.Errorf("%s: %v; want drift", c.name, err)
		}
		id := regexp.MustCompile(`DEMO-\d`).FindString(c.want[0])
		stop := int64(0)
		if strings.HasPrefix(c.want[0], "(") { // the rules refuse the event itself
			stop = seq
		}
		if !slices.Equal(got.Drifted, []string{id}) || got.StoppedAt != stop {
			t.Errorf("%s: names %v, stopped at %d; want %s, %d", c.name, got.Drifted, got.StoppedAt, id, stop)
		}
		for _, w := range c.want {
			if !strings.Contains(fmt.Sprint(err), w) {
				t.Errorf("%s: %v; want %q", c.name, err, w)
			}
		}
		if c.undo == "" { // the brain cannot delete a row: the last case
			continue
		}
		if _, err := su.Exec(ctx, c.undo, seq); err != nil {
			t.Fatal(err)
		}
		if err := svc.Verify(ctx); err != nil {
			t.Fatalf("%s undone: %v", c.name, err)
		}
	}
}

// Every item query rides the index built for it: the name and an Index Cond
// of its own, and the two queue reads come out of the index already sorted.
func TestItemIndexPlans(t *testing.T) {
	_, app, su := itemDB(t)
	ctx := context.Background()
	if _, err := su.Exec(ctx, `
		INSERT INTO item (goal, accept, class, checks, approved_at, id, project, kind, title, state, origin_trust, deps, dedup_key, priority, created_at, updated_at, last_seq)
		SELECT 'g', 'a', 'small', '{check}', now(), 'DEMO-' || g, CASE WHEN g % 3 = 0 THEN 'other' ELSE 'demo-app' END, 'task', 't',
			CASE WHEN g % 50 = 0 THEN 'ready' WHEN g % 7 = 0 THEN 'dropped' ELSE 'backlog' END, 'agent',
			CASE WHEN g % 40 = 0 THEN ARRAY['DEMO-1'] ELSE ARRAY['DEMO-' || (g + 1)] END, 'key-' || g, g % 4, now(), now(), 0
		FROM generate_series(1, 2000) g;
		INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		SELECT 'DEMO-' || (1 + g % 2000), 'set', 'brain', 'code', 'backlog', '{}', now() FROM generate_series(1, 4000) g;
		ANALYZE item; ANALYZE item_event`); err != nil {
		t.Fatal(err)
	}
	boardArgs := []any{"demo-app"}
	board := itemArmSQL("project = $1 AND "+itemLive, itemQueueOrder, itemListMax+1)
	done, _, _, _ := itemListSQL(domain.ItemFilter{Project: "demo-app", State: domain.ItemDone})
	next, nextArgs, _, _ := itemListSQL(domain.ItemFilter{Project: "demo-app", State: domain.ItemReady, Limit: 1})
	for _, c := range []struct {
		name, sql string
		args      []any
		index     string
		sorted    bool
	}{
		{"board", board, boardArgs, "item_board_idx", true},
		{"done", done, boardArgs, "item_done_idx", true},
		{"next", next, nextArgs, "item_ready_idx", true},
		{"get", itemGetSQL, []any{"DEMO-7"}, "item_pkey", false},
		{"dedup", itemDedupSQL, []any{"demo-app", "key-7"}, "item_dedup_idx", false},
		{"dependents", itemDependentsSQL, []any{[]string{"DEMO-1"}}, "item_deps_idx", false},
		{"deps walk", itemDepsSQL, []any{[]string{"DEMO-7"}}, "item_pkey", false},
		{"events", itemEventsOfSQL, []any{"DEMO-7"}, "item_event_item_idx", false},
	} {
		var lines []string
		err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+c.sql, c.args...)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		text := strings.Join(lines, "\n")
		used, cond := indexScans(lines)
		n := 1
		if c.name == "deps walk" { // the first items, then each step
			n = 2
		}
		if err != nil || len(used) != 1 || used[c.index] != n || cond[c.index] != n || strings.Contains(text, "Seq Scan") {
			t.Errorf("%s: %v; want %d scan(s) of %s with its own Index Cond\n%s", c.name, err, n, c.index, text)
		}
		if c.sorted && strings.Contains(text, "Sort") {
			t.Errorf("%s: sorts after the index\n%s", c.name, text)
		}
	}
}

// The board derives from rows: an epic's progress counts its task
// descendants through a nested epic and leaves the dropped out, waiting_on
// is the deps not done, a question lives until its unblock, and dropped
// items are on no board.
func TestItemBoardViews(t *testing.T) {
	svc, _, _ := itemDB(t)
	ctx := context.Background()
	if p, err := svc.Board(ctx, domain.ItemFilter{}); err != nil || len(p.Items) != 0 || p.More || p.MoreDone {
		t.Fatalf("an empty table: %+v, %v; want an empty page", p, err)
	}
	epic := func(id, parent string) {
		itemAdd(t, svc, id, domain.ItemData{Project: "demo-app", Kind: domain.ItemEpic, Parent: parent, ItemFields: domain.ItemFields{Title: ptr(id)}}, domain.ItemBacklog)
	}
	task := func(id, parent string, want domain.ItemState, deps ...string) {
		d := itemSpec(deps...)
		d.Parent = parent
		itemAdd(t, svc, id, d, want)
	}
	epic("DEMO-E", "")
	epic("DEMO-E-S", "DEMO-E")
	task("DEMO-1", "DEMO-E", domain.ItemReady)
	task("DEMO-2", "DEMO-E-S", domain.ItemReady)
	task("DEMO-3", "DEMO-E", domain.ItemBacklog, "DEMO-1", "DEMO-2")
	task("DEMO-4", "DEMO-E", domain.ItemReady)
	task("DEMO-7", "", domain.ItemReady)
	task("DEMO-5", "DEMO-E-S", domain.ItemReady)
	other := itemSpec()
	other.Project = "other"
	itemAdd(t, svc, "OTHER-1", other, domain.ItemReady)
	itemLand(t, svc, "DEMO-1")
	itemMove(t, svc, itOperator, "DEMO-4", domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	itemClaim(t, svc, "DEMO-5")
	ask := domain.ItemData{ClaimGen: ptr(int64(1)), BlockKind: domain.BlockNeedsInput, Reason: "which prefix?"}
	itemMove(t, svc, itAgent, "DEMO-5", domain.OpBlock, ask, domain.ItemBlocked)

	board := func(f domain.ItemFilter) map[string]domain.ItemView {
		t.Helper()
		_, page := itemBoard(t, svc, f)
		m := map[string]domain.ItemView{}
		for _, v := range page.Items {
			m[v.ID] = v
		}
		return m
	}
	demo := board(domain.ItemFilter{Project: "demo-app"})
	if len(demo) != 7 || demo["DEMO-4"].ID != "" || demo["OTHER-1"].ID != "" {
		t.Errorf("demo-app board: %d items, dropped %q, other %q; want 7, none, none", len(demo), demo["DEMO-4"].ID, demo["OTHER-1"].ID)
	}
	// DEMO-E: 1, 3 and (through DEMO-E-S) 2, 5; 4 is dropped. DEMO-E-S: 2, 5.
	if e, s := demo["DEMO-E"], demo["DEMO-E-S"]; e.Done != 1 || e.Total != 4 || s.Done != 0 || s.Total != 2 {
		t.Errorf("progress: epic %d/%d, nested %d/%d; want 1/4 and 0/2", e.Done, e.Total, s.Done, s.Total)
	}
	if w := demo["DEMO-3"].WaitingOn; len(w) != 1 || w[0] != "DEMO-2" {
		t.Errorf("waiting_on: %v; want [DEMO-2]", w)
	}
	// A dropped dependency holds its dependent for good, and shows as such.
	task("DEMO-6", "", domain.ItemBacklog, "DEMO-2", "DEMO-7")
	if d := demo["DEMO-3"].DroppedDeps; len(d) != 0 {
		t.Errorf("dropped deps of DEMO-3: %v; want none", d)
	}
	itemMove(t, svc, itOperator, "DEMO-7", domain.OpDrop, domain.ItemData{}, domain.ItemDropped)
	if v := board(domain.ItemFilter{Project: "demo-app"})["DEMO-6"]; !slices.Equal(v.DroppedDeps, []string{"DEMO-7"}) || !slices.Equal(v.WaitingOn, []string{"DEMO-2", "DEMO-7"}) {
		t.Errorf("a dropped dep: waits on %v, dropped %v; want DEMO-2 DEMO-7, DEMO-7", v.WaitingOn, v.DroppedDeps)
	}
	itemMove(t, svc, itOperator, "DEMO-6", domain.OpDrop, domain.ItemData{}, domain.ItemDropped)
	q := demo["DEMO-5"].Questions
	if len(q) != 1 || q[0].Text != "which prefix?" || q[0].Seq != demo["DEMO-5"].LastSeq || len(demo["DEMO-3"].Questions) != 0 {
		t.Errorf("questions: %+v (last seq %d); want the one block", q, demo["DEMO-5"].LastSeq)
	}
	if all := board(domain.ItemFilter{}); len(all) != 7 || all["OTHER-1"].ID == "" {
		t.Errorf("project=all: %d items; want 7 with OTHER-1", len(all))
	}
	itemMove(t, svc, itOperator, "DEMO-5", domain.OpUnblock, domain.ItemData{Answer: "DEMO"}, domain.ItemReady)
	if q := board(domain.ItemFilter{Project: "demo-app"})["DEMO-5"].Questions; len(q) != 0 {
		t.Errorf("an answered question is still open: %+v", q)
	}
	if v, err := svc.View(ctx, "DEMO-4"); err != nil || v.State != domain.ItemDropped {
		t.Errorf("a dropped item by id: %q, %v", v.State, err)
	}
	if _, err := svc.View(ctx, "DEMO-99"); !errors.Is(err, domain.ErrItemNotFound) {
		t.Errorf("an unknown id: %v", err)
	}
}

// The served list, in order: live items by priority, order and age, then
// the last 50 done, newest first, within the limit; a page that leaves
// rows out says so, and a row carries no sections.
func TestItemBoardOrderAndLimit(t *testing.T) {
	svc, _, su := itemDB(t)
	if _, err := su.Exec(context.Background(), `
		INSERT INTO item (id, project, kind, title, state, origin_trust, goal, accept, class, checks, approved_at, landed_sha, priority, created_at, updated_at, last_seq)
		SELECT 'DONE-' || g, 'demo-app', 'task', 't', 'done', 'operator', 'g', 'a', 'small', '{check}', now(), repeat('a', 40), 0,
			$1::timestamptz - interval '9 days', $1::timestamptz + g * interval '1 minute', 0 FROM generate_series(1, 60) g`, itemT0); err != nil {
		t.Fatal(err)
	}
	for id, f := range map[string][2]int{"DEMO-1": {2, 5}, "DEMO-2": {2, -1}, "DEMO-3": {0, 9}, "DEMO-4": {3, 0}} {
		d := itemSpec()
		d.Priority, d.Order = ptr(f[0]), ptr(f[1])
		itemAdd(t, svc, id, d, domain.ItemReady)
	}
	live := []string{"DEMO-3", "DEMO-2", "DEMO-1", "DEMO-4"}
	done := func(n int) (ids []string) {
		for i := range n {
			ids = append(ids, fmt.Sprintf("DONE-%d", 60-i))
		}
		return ids
	}
	for _, c := range []struct {
		name           string
		f              domain.ItemFilter
		want           []string
		more, moreDone bool
	}{
		{"the board", domain.ItemFilter{Project: "demo-app"}, slices.Concat(live, done(50)), false, true},
		{"every project", domain.ItemFilter{}, slices.Concat(live, done(50)), false, true},
		{"live fills the limit", domain.ItemFilter{Limit: 4}, live, false, true},
		{"live is past the limit", domain.ItemFilter{Limit: 3}, live[:3], true, true},
		{"done takes what is left", domain.ItemFilter{Limit: 6}, slices.Concat(live, done(2)), false, true},
		{"one state", domain.ItemFilter{State: domain.ItemReady, Limit: 2}, live[:2], true, false},
		{"one state, whole", domain.ItemFilter{State: domain.ItemReady, Limit: 4}, live, false, false},
		{"done, whole", domain.ItemFilter{State: domain.ItemDone}, done(60), false, false},
		{"done, past the limit", domain.ItemFilter{State: domain.ItemDone, Limit: 59}, done(59), true, false},
	} {
		ids, page := itemBoard(t, svc, c.f)
		if !slices.Equal(ids, c.want) || page.More != c.more || page.MoreDone != c.moreDone {
			t.Errorf("%s: %v, more %v, more done %v; want %v, %v, %v", c.name, ids, page.More, page.MoreDone, c.want, c.more, c.moreDone)
		}
		if v := page.Items[0]; !v.BodyOmitted || v.Goal != "" || v.Accept != "" || v.Title != "t" {
			t.Errorf("%s: a row carries sections or does not say it has none: %+v", c.name, v.Item)
		}
	}
	if v, err := svc.View(context.Background(), "DEMO-1"); err != nil || v.BodyOmitted || v.Goal != "g" || v.Accept != "a" {
		t.Errorf("one item: goal %q, omitted %v, %v; want its sections", v.Goal, v.BodyOmitted, err)
	}
}

// vacuumUsage marks every page of api_usage, which an index-only scan needs.
// A transaction open in any database of the shared server holds the marks
// back, so it tries again.
func vacuumUsage(t *testing.T, su *pgxpool.Pool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := su.Exec(context.Background(), `VACUUM ANALYZE api_usage`); err != nil {
			t.Fatal(err)
		}
		var done bool
		if err := su.QueryRow(context.Background(), `SELECT relallvisible = relpages FROM pg_class WHERE relname = 'api_usage'`).Scan(&done); err != nil {
			t.Fatal(err)
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("api_usage pages stay unmarked")
		}
	}
}

// The board read rides one index per derived part, each bounded by its own
// Index Cond.
func TestItemBoardPlan(t *testing.T) {
	_, app, su := itemDB(t)
	ctx := context.Background()
	if _, err := su.Exec(ctx, `
		INSERT INTO item (id, project, kind, title, state, origin_trust, deps, block_kind, priority, created_at, updated_at, last_seq)
		SELECT 'DEMO-E' || g, 'demo-app', 'epic', 't', 'backlog', 'operator', '{}', NULL, 1, now(), now(), 0 FROM generate_series(1, 40) g;
		INSERT INTO item (block_from, id, project, kind, parent, title, state, origin_trust, deps, block_kind, priority, created_at, updated_at, last_seq)
		SELECT 'backlog', 'DEMO-' || g, CASE WHEN g % 3 = 0 THEN 'other' ELSE 'demo-app' END, 'task', 'DEMO-E' || (1 + g % 40), 't',
			CASE WHEN g % 9 = 0 THEN 'blocked' WHEN g % 7 = 0 THEN 'dropped' ELSE 'backlog' END, 'agent',
			ARRAY['DEMO-' || (1 + g % 2000)], CASE WHEN g % 9 = 0 THEN 'needs_input' END, g % 4, now(), now(), 0
		FROM generate_series(1, 2000) g;
		INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		SELECT 'DEMO-' || (1 + g % 2000), CASE WHEN g % 2 = 0 THEN 'block' ELSE 'unblock' END, 'brain', 'code', 'blocked',
			'{"block_kind": "needs_input", "reason": "q"}', now() FROM generate_series(1, 6000) g;
		INSERT INTO project (slug, tier) VALUES ('demo-app', 'full');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) SELECT 's' || g, 'demo-app', 'mac-1', now(), now() FROM generate_series(1, 500) g;
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_id)
		SELECT 'r' || g, 's' || (1 + g % 500), 'demo-app', 'mac-1', CASE WHEN g % 9 = 0 THEN 'main' ELSE 'subagent' END, 'done', now(), '', now(), now(),
			'DEMO-' || (1 + g % 2000), 'DEMO-' || (1 + g % 2000) FROM generate_series(1, 4000) g;
		INSERT INTO api_usage (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, host_id, message_id, model, session_id, agent_id, ts)
		SELECT 1, 1, 1, 1, 'mac-1', 'm' || g, 'opus', 's' || (1 + g % 500), CASE WHEN g % 5 > 0 THEN 'r' || (1 + g % 4000) END, now() FROM generate_series(1, 20000) g;
		ANALYZE item; ANALYZE item_event; ANALYZE agent_run; ANALYZE api_usage`); err != nil {
		t.Fatal(err)
	}
	vacuumUsage(t, su)
	page, args, _, _ := itemListSQL(domain.ItemFilter{Project: "demo-app"})
	var lines []string
	err := viewTx(ctx, app, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL jit_above_cost = 0"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+itemViewSQL(page), args...)
		if err != nil {
			return err
		}
		lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	text := strings.Join(lines, "\n")
	used, cond := indexScans(lines)
	// The page, the children of each epic, the dep lookup, the questions,
	// the last unblock, the item's runs, a main run's children and each
	// run's usage.
	want := map[string]int{"item_board_idx": 1, "item_done_idx": 1, "item_parent_idx": 1, "item_pkey": 1, "item_event_item_idx": 2,
		"agent_run_item_idx": 1, "agent_run_session_idx": 1, "api_usage_agent_tokens_idx": 1, "api_usage_main_tokens_idx": 1}
	for idx := range want {
		if strings.HasPrefix(idx, "api_usage") && !strings.Contains(text, "Index Only Scan using "+idx) {
			t.Errorf("%s: want an index-only scan\n%s", idx, text)
		}
	}
	if strings.Contains(text, "JIT:") {
		t.Error("the board compiles its plan")
	}
	if err != nil || !maps.Equal(used, want) || !maps.Equal(cond, want) || strings.Contains(text, "Seq Scan") {
		t.Errorf("%v; scans %v, with an Index Cond %v; want %v\n%s", err, used, cond, want, text)
	}
}
