package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

func gateSHA(c string) string { return strings.Repeat(c, 40) }

func gateWith(g domain.GateResult, argv []string, digest string) domain.GateResult {
	g.Argv, g.ConfigDigest = argv, digest
	return g
}

var gateArgv = []string{"scripts/check.sh", "--fast"}

func gateRun(id, sha string, out domain.GateOutcome, exit int, tail ...string) domain.GateResult {
	return domain.GateResult{ItemID: id, SHA: sha, CheckName: "check", Outcome: out, Exit: exit, DurationMS: 1200, Tail: tail,
		Argv: gateArgv, ConfigDigest: gateSHA("c") + gateSHA("c")[:24]}
}

// ULT-A1 a3: only a green result at a sha moves a running item to review. A
// red one and a run that did not happen leave it running; a sha keeps its
// first verdict; a run that did not happen is not that verdict.
func TestGateGreenIsTheOnlyWayToReview(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	if it := itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady); len(it.Checks) != 1 || it.Checks[0] != "check" {
		t.Fatalf("fixture checks: %v", it.Checks)
	}
	a, b := gateSHA("a"), gateSHA("b")
	post := func(g domain.GateResult, want gatesvc.Result) {
		t.Helper()
		if res, err := gate.Record(ctx, domain.ClassEdge, g); err != nil || res != want {
			t.Fatalf("%s at %.4s: %+v, %v; want %+v", g.Outcome, g.SHA, res, err, want)
		}
	}
	// Before the claim a green result is stored and moves nothing.
	post(gateRun("DEMO-1", a, domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemReady})
	itemAdd(t, items, "DEMO-2", itemSpec(), domain.ItemReady)
	itemClaim(t, items, "DEMO-2")
	post(gateRun("DEMO-2", a, domain.GateNotRun, -1, "the worktree has uncommitted changes"), gatesvc.Result{Outcome: domain.GateNotRun, Fresh: true, State: domain.ItemRunning})
	post(gateRun("DEMO-2", a, domain.GateNotRun, -1), gatesvc.Result{Outcome: domain.GateNotRun, Fresh: true, State: domain.ItemRunning})
	post(gateRun("DEMO-2", a, domain.GateRed, 1, "check: FAILED vet"), gatesvc.Result{Outcome: domain.GateRed, Fresh: true, State: domain.ItemRunning})
	// The sha is red for good: a green for it changes nothing.
	post(gateRun("DEMO-2", a, domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateRed, State: domain.ItemRunning})
	if st := itemState(t, items, "DEMO-2"); st != domain.ItemRunning {
		t.Fatalf("after a red gate: %s", st)
	}
	post(gateRun("DEMO-2", b, domain.GateGreen, 0, "check: ok"), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemReview, Moved: true})
	if ev := itemLast(t, items, "DEMO-2"); ev.Op != domain.OpReview || ev.By != domain.PrincipalBrain || ev.Channel != "gate" || ev.Data.HeadSHA != b {
		t.Errorf("the move: %+v", ev)
	}
	// The green stored before the claim counts once the item runs.
	itemClaim(t, items, "DEMO-1")
	post(gateRun("DEMO-1", a, domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, State: domain.ItemReview, Moved: true})
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM gate_result`).Scan(&n); err != nil || n != 5 {
		t.Errorf("gate rows: %d, %v; want 5 (two verdicts for DEMO-2, its two runs that did not happen, one for DEMO-1)", n, err)
	}
	if g, ok, err := (Item{Pool: app}).Gate(ctx, "DEMO-2", a, "check"); err != nil || !ok || g.Outcome != domain.GateRed || g.Exit != 1 || g.DurationMS != 1200 || len(g.Tail) != 1 || g.Tail[0] != "check: FAILED vet" {
		t.Errorf("stored verdict: %+v, %v, %v", g, ok, err)
	}
}

func TestGateRefusals(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, items, "DEMO-1")
	a := gateSHA("a")
	other := gateRun("DEMO-1", a, domain.GateGreen, 0)
	other.CheckName = "lint"
	long := make([]string, domain.GateTailMax+1)
	for _, c := range []struct {
		name string
		by   domain.Class
		g    domain.GateResult
		is   error
		msg  string
	}{
		{"the agent class", domain.ClassAgent, gateRun("DEMO-1", a, domain.GateGreen, 0), domain.ErrItemForbidden, "a gate result is not the agent's to post"},
		{"an unknown item", domain.ClassEdge, gateRun("DEMO-9", a, domain.GateGreen, 0), domain.ErrItemNotFound, "DEMO-9"},
		{"no command", domain.ClassEdge, gateWith(gateRun("DEMO-1", a, domain.GateGreen, 0), nil, gateSHA("c")+gateSHA("c")[:24]), domain.ErrItemInvalid, "argv: want the command that ran"},
		{"a command of two lines", domain.ClassEdge, gateWith(gateRun("DEMO-1", a, domain.GateGreen, 0), []string{"sh", "a\nb"}, gateSHA("c")+gateSHA("c")[:24]), domain.ErrItemInvalid, "argv holds a control"},
		{"no config digest", domain.ClassEdge, gateWith(gateRun("DEMO-1", a, domain.GateGreen, 0), gateArgv, ""), domain.ErrItemInvalid, "config_digest: want the 64 hex digits"},
		{"a sha as the digest", domain.ClassEdge, gateWith(gateRun("DEMO-1", a, domain.GateNotRun, 0), gateArgv, a), domain.ErrItemInvalid, "config_digest: want the 64 hex digits"},
		{"a short sha", domain.ClassEdge, gateRun("DEMO-1", "abc1234", domain.GateGreen, 0), domain.ErrItemInvalid, "sha"},
		{"a check the item does not name", domain.ClassEdge, other, domain.ErrItemInvalid, "not one of the item's checks"},
		{"green with a failing exit", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateGreen, 1), domain.ErrItemInvalid, "green does not go with exit 1"},
		{"red with exit 0", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 0), domain.ErrItemInvalid, "red does not go with exit 0"},
		{"an outcome of its own", domain.ClassEdge, gateRun("DEMO-1", a, "passed", 0), domain.ErrItemInvalid, "outcome"},
		{"a long tail", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, long...), domain.ErrItemInvalid, "over 40 lines"},
		{"an escape in the tail", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, "ok", "\x1b[2Jcleared"), domain.ErrItemInvalid, "tail holds a control or invisible character"},
		{"a bidi override in the tail", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, "PASS \u202edeliaf"), domain.ErrItemInvalid, "tail holds a control or invisible character"},
		{"a zero-width space in the tail", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, "to\u200bken"), domain.ErrItemInvalid, "tail holds a control or invisible character"},
		{"a tail line of two lines", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, "a\nb"), domain.ErrItemInvalid, "tail holds a control or invisible character"},
		{"a tail line over the limit", domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1, strings.Repeat("x", 501)), domain.ErrItemInvalid, "tail is over 500 characters"},
	} {
		if _, err := gate.Record(ctx, c.by, c.g); !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v; want %v with %q", c.name, err, c.is, c.msg)
		}
	}
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM gate_result`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a refusal stored %d row(s), %v", n, err)
	}
	if st := itemState(t, items, "DEMO-1"); st != domain.ItemRunning {
		t.Errorf("after the refusals: %s", st)
	}
	// A tail line that looks like a credential is not stored.
	secret := "export GITHUB_TOKEN=" + "ghp_" + strings.Repeat("a1B2c3D4", 5)
	if !scanner.Suspicious(secret) {
		t.Fatal("the fixture line is not flagged by the scanner")
	}
	digest := strings.Repeat("0d", 32)
	run := gateWith(gateRun("DEMO-1", a, domain.GateRed, 2, "step 3", secret), []string{"scripts/check.sh", secret}, digest)
	if _, err := gate.Record(ctx, domain.ClassOperator, run); err != nil {
		t.Fatal(err)
	}
	g, _, err := (Item{Pool: app}).Gate(ctx, "DEMO-1", a, "check")
	if err != nil || len(g.Tail) != 2 || g.Tail[0] != "step 3" || g.Tail[1] != gatesvc.Redacted {
		t.Errorf("stored tail: %q, %v", g.Tail, err)
	}
	// H2: the row says which command ran and under which config.
	if !slices.Equal(g.Argv, []string{"scripts/check.sh", gatesvc.Redacted}) || g.ConfigDigest != digest {
		t.Errorf("stored argv %q, digest %q; want the command with its secret redacted and %s", g.Argv, g.ConfigDigest, digest)
	}
}

// The brain inserts a gate row and can never change or remove one.
func TestGateGrantIsInsertOnly(t *testing.T) {
	ctx := context.Background()
	_, app, su := itemDB(t)
	for _, table := range []string{"gate_result", "gate_head", "review", "item_live"} {
		for priv, want := range map[string]bool{"INSERT": true, "SELECT": true, "UPDATE": false, "DELETE": false, "TRUNCATE": false} {
			var got bool
			if err := su.QueryRow(ctx, `SELECT has_table_privilege('ultron_app', $1, $2)`, table, priv).Scan(&got); err != nil || got != want {
				t.Errorf("ultron_app %s on %s: %v, %v; want %v", priv, table, got, err, want)
			}
		}
	}
	if _, err := app.Exec(ctx, `UPDATE review SET verdict = 'approve'`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("an update of review as the brain: %v", err)
	}
	if _, err := app.Exec(ctx, `UPDATE gate_result SET outcome = 'green'`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("an update as the brain: %v", err)
	}
	if _, err := app.Exec(ctx, `DELETE FROM gate_head`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("a delete of gate_head as the brain: %v", err)
	}
}

// What `ultron gate` reads before a run: the item's project, state and
// checks, and the verdict its head already has, if any.
func TestGateStatus(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, items, "DEMO-1")
	a, b := gateSHA("a"), gateSHA("b")
	for _, g := range []domain.GateResult{gateRun("DEMO-1", a, domain.GateNotRun, 0), gateRun("DEMO-1", b, domain.GateRed, 2)} {
		if _, err := gate.Record(ctx, domain.ClassEdge, g); err != nil {
			t.Fatal(err)
		}
	}
	for sha, want := range map[string]domain.GateOutcome{a: "", b: domain.GateRed, gateSHA("c"): ""} {
		st, err := gate.Status(ctx, domain.ClassEdge, "DEMO-1", sha)
		if err != nil || st.Outcomes["check"] != want || len(st.Outcomes) > 1 || st.Project != "demo-app" || st.State != domain.ItemRunning || len(st.Checks) != 1 || st.Checks[0] != "check" {
			t.Errorf("status at %.4s: %+v, %v; want outcome %q of a running demo-app item", sha, st, err, want)
		}
	}
	for name, c := range map[string]struct {
		by      domain.Class
		id, sha string
		want    error
	}{
		"the agent class": {domain.ClassAgent, "DEMO-1", b, domain.ErrItemForbidden},
		"an unknown item": {domain.ClassEdge, "DEMO-9", b, domain.ErrItemNotFound},
		"a short sha":     {domain.ClassEdge, "DEMO-1", "abc123", domain.ErrItemInvalid},
	} {
		if st, err := gate.Status(ctx, c.by, c.id, c.sha); !errors.Is(err, c.want) || st.Project != "" {
			t.Errorf("%s: %+v, %v; want %v and nothing read", name, st, err, c.want)
		}
	}
}

// The verdict read rides the partial unique index, by item and sha.
func TestGateReadsUseTheDecidedIndex(t *testing.T) {
	ctx := context.Background()
	items, app, su := itemDB(t)
	// The item's few rows are the oldest of many: the shape where a backward
	// walk of the primary key, the planner's other choice, reads the table.
	for i := 1; i <= 12; i++ {
		itemAdd(t, items, fmt.Sprintf("DEMO-%d", i), itemSpec(), domain.ItemReady)
	}
	if _, err := app.Exec(ctx, `INSERT INTO gate_result (item_id, sha, outcome, exit_code, duration_ms, check_name, at, argv, config_digest)
		SELECT CASE WHEN g <= 5 THEN 'DEMO-1' ELSE 'DEMO-' || (g % 11 + 2) END, md5(g::text) || left(md5(g::text), 8), CASE WHEN g % 3 = 0 THEN 'not_run' ELSE 'red' END, 1, 1, 'check', now(), '{true}', repeat('c', 64)
		FROM generate_series(1, 3000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, `INSERT INTO review (item_id, sha, verdict, reviewer, at)
		SELECT CASE WHEN g <= 5 THEN 'DEMO-1' ELSE 'DEMO-' || (g % 11 + 2) END, md5(g::text) || left(md5(g::text), 8), 'changes', 'run-1', now() FROM generate_series(1, 3000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, `INSERT INTO gate_head (item_id, sha, at)
		SELECT CASE WHEN g <= 5 THEN 'DEMO-1' ELSE 'DEMO-' || (g % 11 + 2) END, md5(g::text) || left(md5(g::text), 8), now() FROM generate_series(1, 3000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, `INSERT INTO item_live (item_id, sha, result, at)
		SELECT CASE WHEN g <= 5 THEN 'DEMO-1' ELSE 'DEMO-' || (g % 11 + 2) END, md5(g::text) || left(md5(g::text), 8), 'pass', now() FROM generate_series(1, 3000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `ANALYZE gate_result, gate_head, review, item_live`); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]struct {
		sql   string
		args  []any
		index string
	}{
		"verdict of a check":  {gateDecidedSQL, []any{"DEMO-1", gateSHA("a"), "check"}, "gate_result_decided_idx"},
		"checks of a sha":     {gateAtSQL, []any{"DEMO-1", gateSHA("a")}, "gate_result_decided_idx"},
		"the claims' holders": {claimHoldersSQL, []any{"DEMO-1"}, "item_event_item_idx"},
		"newest gated head":   {gateHeadSQL, []any{"DEMO-1"}, "gate_head_item_idx"},
		"newest live verdict": {liveLastSQL, []any{"DEMO-1"}, "item_live_item_idx"},
		"newest review of it": {reviewLastSQL, []any{"DEMO-1"}, "review_item_idx"},
		"newest review at":    {reviewAtSQL, []any{"DEMO-1", gateSHA("a")}, "review_item_idx"},
		"newest approval":     {reviewApprovedSQL, []any{"DEMO-1"}, "review_item_idx"},
	} {
		var lines []string
		err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			// An item's few events sort cheaper than they walk: take the walk.
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off; SET LOCAL enable_sort = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+q.sql, q.args...)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		used, cond := indexScans(lines)
		want := map[string]int{q.index: 1}
		if text := strings.Join(lines, "\n"); err != nil || !maps.Equal(used, want) || !maps.Equal(cond, want) || strings.Contains(text, "Seq Scan") || strings.Contains(text, "Sort") {
			t.Errorf("%s: %v; scans %v, with an Index Cond %v; want %v\n%s", name, err, used, cond, want, text)
		}
	}
}

// gateReviewed takes a new item to review with a green gate at sha.
func gateReviewed(t *testing.T, items itemsvc.Service, gate gatesvc.Service, id, sha string) {
	t.Helper()
	itemAdd(t, items, id, itemSpec(), domain.ItemReady)
	itemClaim(t, items, id)
	if res, err := gate.Record(context.Background(), domain.ClassEdge, gateRun(id, sha, domain.GateGreen, 0)); err != nil || !res.Moved {
		t.Fatalf("green gate of %s: %+v, %v", id, res, err)
	}
}

func tableRows(t *testing.T, app *pgxpool.Pool, table string) (n int) {
	t.Helper()
	if err := app.QueryRow(context.Background(), `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ULT-A1 a4: a verdict is about the item's newest gated head and nothing
// else. A newer gate, green or red, voids what was said about an older one;
// a run that did not happen voids nothing. An approving verdict is the only
// way from review to landing.
func TestReviewIsBoundToTheGatedHead(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b, c, d := gateSHA("a"), gateSHA("b"), gateSHA("c"), gateSHA("d")
	gateReviewed(t, items, gate, "DEMO-1", a)
	// A green head on an item nobody claimed takes no verdict.
	itemAdd(t, items, "DEMO-2", itemSpec(), domain.ItemReady)
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-2", a, domain.GateGreen, 0)); err != nil {
		t.Fatal(err)
	}
	verdict := func(id, sha, v, by string) domain.Review {
		return domain.Review{ItemID: id, SHA: sha, Verdict: v, By: by}
	}
	refused := func(name string, by domain.Class, r domain.Review, is error, msg string) {
		t.Helper()
		before := tableRows(t, app, "review")
		state, moved, err := gate.Review(ctx, by, r)
		if !errors.Is(err, is) || !strings.Contains(err.Error(), msg) || moved || state != "" {
			t.Errorf("%s: %q, %v, %v; want %v with %q", name, state, moved, err, is, msg)
		}
		if n := tableRows(t, app, "review"); n != before {
			t.Errorf("%s: the refusal stored %d verdict(s)", name, n-before)
		}
	}
	refused("the agent class", domain.ClassAgent, verdict("DEMO-1", a, domain.ReviewApprove, "run-7"), domain.ErrItemForbidden, "a verdict is not the agent's to post")
	refused("an unknown item", domain.ClassOperator, verdict("DEMO-9", a, domain.ReviewApprove, "run-7"), domain.ErrItemNotFound, "DEMO-9")
	refused("a short sha", domain.ClassOperator, verdict("DEMO-1", "aaaaaaa", domain.ReviewApprove, "run-7"), domain.ErrItemInvalid, "sha")
	refused("a verdict of its own", domain.ClassEdge, verdict("DEMO-1", a, "lgtm", "run-7"), domain.ErrItemInvalid, `verdict "lgtm"`)
	refused("a name of two lines", domain.ClassOperator, verdict("DEMO-1", a, domain.ReviewApprove, "run-7\nrun-8"), domain.ErrItemInvalid, "by holds a control")
	refused("a name over the limit", domain.ClassOperator, verdict("DEMO-1", a, domain.ReviewApprove, strings.Repeat("r", 129)), domain.ErrItemInvalid, "by is over 128")
	refused("a sha that was never gated", domain.ClassOperator, verdict("DEMO-1", b, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "the verdict is for bbbbbbbbbbbb, the gated head is aaaaaaaaaaaa")
	refused("an item that is not in review", domain.ClassOperator, verdict("DEMO-2", a, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "a verdict does not apply to an item in ready")
	// H2: an approval is the operator's, and nobody reviews the head they wrote (itemClaim names run-1).
	refused("an approval by the edge token", domain.ClassEdge, verdict("DEMO-1", a, domain.ReviewApprove, "run-7"), domain.ErrItemForbidden, "an approving verdict is not the edge's to post")
	refused("the claim holder approves", domain.ClassOperator, verdict("DEMO-1", a, domain.ReviewApprove, " RUN-1 "), domain.ErrItemForbidden, "the reviewer holds the item's claim")
	refused("the claim holder asks for changes", domain.ClassEdge, verdict("DEMO-1", a, domain.ReviewChanges, "run-1"), domain.ErrItemForbidden, "the reviewer holds the item's claim")

	said := func(r domain.Review, by domain.Class, want domain.ItemState, wantMoved bool) {
		t.Helper()
		if state, moved, err := gate.Review(ctx, by, r); err != nil || state != want || moved != wantMoved {
			t.Fatalf("%s at %.4s: %q, %v, %v; want %s, moved %v", r.Verdict, r.SHA, state, moved, err, want, wantMoved)
		}
	}
	said(verdict("DEMO-1", a, domain.ReviewChanges, "run-7"), domain.ClassEdge, domain.ItemReview, false)
	if st := itemState(t, items, "DEMO-1"); st != domain.ItemReview {
		t.Fatalf("after a changes verdict: %s", st)
	}
	// A newer red head: the old head's approval is refused, and so is one
	// for the red head.
	post := func(g domain.GateResult) {
		t.Helper()
		if _, err := gate.Record(ctx, domain.ClassEdge, g); err != nil {
			t.Fatal(err)
		}
	}
	post(gateRun("DEMO-1", b, domain.GateRed, 1))
	refused("the head before a red gate", domain.ClassOperator, verdict("DEMO-1", a, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "the gated head is bbbbbbbbbbbb")
	refused("a red head", domain.ClassOperator, verdict("DEMO-1", b, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "the verdict needs a green gate: bbbbbbbbbbbb is red")
	// Review M1, the way back: the older head is gated again, keeps its
	// green, and takes a verdict again.
	post(gateRun("DEMO-1", a, domain.GateGreen, 0))
	refused("the red head once the older one is gated again", domain.ClassOperator, verdict("DEMO-1", b, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "the gated head is aaaaaaaaaaaa")
	said(verdict("DEMO-1", a, domain.ReviewChanges, "run-7"), domain.ClassEdge, domain.ItemReview, false)
	post(gateRun("DEMO-1", c, domain.GateGreen, 0))
	// A run that did not happen is no verdict: it voids nothing.
	post(gateRun("DEMO-1", d, domain.GateNotRun, 0))
	refused("the head before a green gate", domain.ClassOperator, verdict("DEMO-1", a, domain.ReviewApprove, "run-7"), domain.ErrItemConflict, "the gated head is cccccccccccc")
	said(verdict("DEMO-1", c, domain.ReviewApprove, "run-7"), domain.ClassOperator, domain.ItemLanding, true)
	if ev := itemLast(t, items, "DEMO-1"); ev.Op != domain.OpLand || ev.By != domain.PrincipalBrain || ev.Channel != "gate" || ev.Data.HeadSHA != c || ev.Data.ReviewRun != "run-7" {
		t.Errorf("the move: %+v", ev)
	}
	// Nobody named: the verdict carries the token class.
	gateReviewed(t, items, gate, "DEMO-3", a)
	said(verdict("DEMO-3", a, domain.ReviewApprove, ""), domain.ClassOperator, domain.ItemLanding, true)
	var by string
	if err := app.QueryRow(ctx, `SELECT reviewer FROM review WHERE item_id = 'DEMO-3'`).Scan(&by); err != nil || by != "operator" {
		t.Errorf("reviewer of an unnamed verdict: %q, %v", by, err)
	}
	if n := tableRows(t, app, "review"); n != 4 {
		t.Errorf("review rows: %d, want 4", n)
	}
}

// ULT-A1 a4: a landing needs every check green at the sha it names and the
// newest verdict on that sha approving it; it takes the item to done with
// the landed sha and frees what waited on it. Review M1: what is gated
// after an approved head takes nothing from it.
func TestLandNeedsAGreenGateAndAnApproval(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b, m := gateSHA("a"), gateSHA("b"), gateSHA("9")
	gateReviewed(t, items, gate, "DEMO-1", a)
	itemAdd(t, items, "DEMO-2", itemSpec("DEMO-1"), domain.ItemBacklog)
	refused := func(name string, by domain.Class, id, head, landed string, is error, msg string) {
		t.Helper()
		before := itemLast(t, items, id).Seq
		state, moved, err := gate.Landed(ctx, by, id, head, landed, domain.ProofRemote)
		if !errors.Is(err, is) || !strings.Contains(err.Error(), msg) || moved || state != "" {
			t.Errorf("%s: %q, %v, %v; want %v with %q", name, state, moved, err, is, msg)
		}
		if after := itemLast(t, items, id).Seq; after != before {
			t.Errorf("%s: the refusal journaled an event", name)
		}
	}
	review := func(sha, v string) {
		t.Helper()
		if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: sha, Verdict: v, By: "run-7"}); err != nil {
			t.Fatal(err)
		}
	}
	refused("a head nobody approved", domain.ClassEdge, "DEMO-1", a, m, domain.ErrItemConflict, "a landing does not apply to an item in review")
	review(a, domain.ReviewApprove)
	refused("the agent class", domain.ClassAgent, "DEMO-1", a, m, domain.ErrItemForbidden, "a landing is not the agent's to post")
	refused("a short landed sha", domain.ClassEdge, "DEMO-1", a, "9999999", domain.ErrItemInvalid, "landed_sha")
	refused("a sha that was never gated", domain.ClassEdge, "DEMO-1", b, m, domain.ErrItemConflict, "the landing is for bbbbbbbbbbbb, which has no gate result")
	// A head gated after the approval lands only on a verdict of its own.
	if res, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", b, domain.GateGreen, 0)); err != nil || res.Moved || res.State != domain.ItemLanding {
		t.Fatalf("a gate while landing: %+v, %v", res, err)
	}
	refused("the new head, not reviewed", domain.ClassEdge, "DEMO-1", b, m, domain.ErrItemConflict, "landing needs an approving verdict on bbbbbbbbbbbb")
	review(b, domain.ReviewChanges)
	refused("the new head, changes asked", domain.ClassEdge, "DEMO-1", b, m, domain.ErrItemEnded, "run-7 asked for changes")
	review(b, domain.ReviewApprove)
	if st := itemState(t, items, "DEMO-2"); st != domain.ItemBacklog {
		t.Fatalf("the dependent before the landing: %s", st)
	}
	seq := itemLast(t, items, "DEMO-1").Seq
	if _, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, m, ""); !errors.Is(err, domain.ErrItemInvalid) || moved || !strings.Contains(err.Error(), "proof: want remote or local") {
		t.Errorf("a landing that does not say where main was read: %v, %v", moved, err)
	}
	if state, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, m, domain.ProofLocal); err != nil || state != domain.ItemDone || !moved {
		t.Fatalf("the landing: %q, %v, %v", state, moved, err)
	}
	evs, err := items.Events(ctx, "DEMO-1")
	if err != nil || len(evs) < 2 {
		t.Fatal(len(evs), err)
	}
	watch, done := evs[len(evs)-2], evs[len(evs)-1]
	if watch.Op != domain.OpWatch || watch.By != domain.PrincipalBrain || watch.Channel != "gate" || watch.Data.LandedSHA != m || watch.Data.HeadSHA != b || watch.Data.LandProof != domain.ProofLocal ||
		done.Op != domain.OpDone || done.By != domain.PrincipalBrain || done.Seq <= seq {
		t.Errorf("the moves: %+v, %+v", watch, done)
	}
	if it, err := items.Get(ctx, "DEMO-1"); err != nil || it.State != domain.ItemDone || it.LandedSHA != m {
		t.Errorf("the item: %s landed %q, %v", it.State, it.LandedSHA, err)
	}
	if st := itemState(t, items, "DEMO-2"); st != domain.ItemReady {
		t.Errorf("the dependent after the landing: %s, want ready", st)
	}
	// The same proof again changes nothing; another one is refused.
	last := itemLast(t, items, "DEMO-1").Seq
	if state, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, m, domain.ProofLocal); err != nil || state != domain.ItemDone || moved {
		t.Errorf("the same landing again: %q, %v, %v", state, moved, err)
	}
	if itemLast(t, items, "DEMO-1").Seq != last {
		t.Error("the repeated landing journaled an event")
	}
	refused("another landed sha for a done item", domain.ClassEdge, "DEMO-1", b, a, domain.ErrItemConflict, "a landing does not apply to an item in done")
	// Review M1: the approved head was merged, then someone gated more.
	// Neither a red head, nor a green one waiting on its review, nor one
	// that was asked for changes takes the landing from the approved sha.
	c := gateSHA("c")
	gateReviewed(t, items, gate, "DEMO-3", a)
	if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-3", SHA: a, Verdict: domain.ReviewApprove, By: "run-7"}); err != nil {
		t.Fatal(err)
	}
	for _, g := range []domain.GateResult{gateRun("DEMO-3", b, domain.GateRed, 1), gateRun("DEMO-3", c, domain.GateGreen, 0)} {
		if _, err := gate.Record(ctx, domain.ClassEdge, g); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := gate.Review(ctx, domain.ClassEdge, domain.Review{ItemID: "DEMO-3", SHA: c, Verdict: domain.ReviewChanges, By: "run-8"}); err != nil {
		t.Fatal(err)
	}
	refused("the red head", domain.ClassEdge, "DEMO-3", b, m, domain.ErrItemConflict, "the landing needs a green gate: bbbbbbbbbbbb is red")
	refused("the head asked for changes", domain.ClassEdge, "DEMO-3", c, m, domain.ErrItemConflict, "landing needs an approving verdict on cccccccccccc")
	if h, err := gate.Head(ctx, domain.ClassEdge, "DEMO-3"); err != nil || h.SHA != c || h.Approved != a {
		t.Fatalf("the head after later gates: %+v, %v; want head c, approved a", h, err)
	}
	if state, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-3", a, m, domain.ProofRemote); err != nil || state != domain.ItemDone || !moved {
		t.Fatalf("the approved head after later gates: %q, %v, %v; want it landed", state, moved, err)
	}
	if ev := itemLast(t, items, "DEMO-3"); ev.Op != domain.OpDone {
		t.Errorf("the last event: %+v", ev)
	}
	// An approval taken back on its own sha lands nothing.
	gateReviewed(t, items, gate, "DEMO-4", a)
	for _, v := range []string{domain.ReviewApprove, domain.ReviewChanges} {
		if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-4", SHA: a, Verdict: v, By: "run-7"}); err != nil {
			t.Fatal(err)
		}
	}
	refused("an approval taken back", domain.ClassEdge, "DEMO-4", a, m, domain.ErrItemEnded, "run-7 asked for changes")
	// Review m7: a fold of the journal is the rows after the whole path, the
	// dependent the landing freed included.
	if err := items.Verify(ctx); err != nil {
		t.Errorf("the journal after gate, review and landing: %v", err)
	}
}

// What `ultron item land` reads: the gated head, which is the sha of the
// newest green or red post (review M1: a sha posted again is the head
// again), the newest verdict only when it is about that head, and the
// approved sha whatever was gated after it.
func TestGateHead(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b := gateSHA("a"), gateSHA("b")
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	head := func(want gatesvc.Head) {
		t.Helper()
		h, err := gate.Head(ctx, domain.ClassEdge, "DEMO-1")
		if h.Pos == 0 {
			t.Errorf("head: no journal line: %+v", h)
		}
		if h.Pos = 0; err != nil || h != want {
			t.Errorf("head: %+v, %v; want %+v", h, err, want)
		}
	}
	head(gatesvc.Head{Project: "demo-app", State: domain.ItemReady})
	itemClaim(t, items, "DEMO-1")
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", a, domain.GateGreen, 0)); err != nil {
		t.Fatal(err)
	}
	head(gatesvc.Head{Project: "demo-app", State: domain.ItemReview, SHA: a, Outcome: domain.GateGreen})
	if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: a, Verdict: domain.ReviewApprove, By: "run-7"}); err != nil {
		t.Fatal(err)
	}
	approved := gatesvc.Head{Project: "demo-app", State: domain.ItemLanding, SHA: a, Outcome: domain.GateGreen, Verdict: domain.ReviewApprove, By: "run-7", Approved: a}
	head(approved)
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", b, domain.GateRed, 1)); err != nil {
		t.Fatal(err)
	}
	head(gatesvc.Head{Project: "demo-app", State: domain.ItemLanding, SHA: b, Outcome: domain.GateRed, Approved: a})
	// The way back: a keeps its first verdict, and posting it again makes
	// it the head again. A run that did not happen moves nothing.
	if res, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", a, domain.GateGreen, 0)); err != nil || res.Fresh || res.Outcome != domain.GateGreen {
		t.Fatalf("the older head posted again: %+v, %v", res, err)
	}
	head(approved)
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", b, domain.GateNotRun, 0)); err != nil {
		t.Fatal(err)
	}
	head(approved)
	if n := tableRows(t, app, "gate_head"); n != 3 {
		t.Errorf("gate_head holds %d rows, want one per green or red post: 3", n)
	}
	// A later verdict on the approved sha takes the approval back.
	if _, _, err := gate.Review(ctx, domain.ClassEdge, domain.Review{ItemID: "DEMO-1", SHA: a, Verdict: domain.ReviewChanges, By: "run-8"}); err != nil {
		t.Fatal(err)
	}
	head(gatesvc.Head{Project: "demo-app", State: domain.ItemLanding, SHA: a, Outcome: domain.GateGreen, Verdict: domain.ReviewChanges, By: "run-8"})
	if h, err := gate.Head(ctx, domain.ClassAgent, "DEMO-1"); !errors.Is(err, domain.ErrItemForbidden) || h != (gatesvc.Head{}) {
		t.Errorf("the agent class: %+v, %v", h, err)
	}
	if h, err := gate.Head(ctx, domain.ClassEdge, "DEMO-9"); !errors.Is(err, domain.ErrItemNotFound) || h != (gatesvc.Head{}) {
		t.Errorf("an unknown item: %+v, %v", h, err)
	}
}

// M1: an item that names two checks reaches review, a verdict and a landing
// only with both green at the same head.
func TestGateNeedsEveryCheck(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	spec := itemSpec()
	spec.Checks = &[]string{"check", "security"}
	a, b, m := gateSHA("a"), gateSHA("b"), gateSHA("9")
	run := func(id, sha, check string, out domain.GateOutcome, exit int) domain.GateResult {
		g := gateRun(id, sha, out, exit)
		g.CheckName = check
		return g
	}
	post := func(g domain.GateResult, want gatesvc.Result) {
		t.Helper()
		if res, err := gate.Record(ctx, domain.ClassEdge, g); err != nil || res != want {
			t.Fatalf("%s %s at %.4s: %+v, %v; want %+v", g.CheckName, g.Outcome, g.SHA, res, err, want)
		}
	}
	head := func(id, sha string, want domain.GateOutcome) {
		t.Helper()
		if h, err := gate.Head(ctx, domain.ClassEdge, id); err != nil || h.SHA != sha || h.Outcome != want {
			t.Fatalf("head of %s: %.4s %q, %v; want %.4s %q", id, h.SHA, h.Outcome, err, sha, want)
		}
	}
	approve := func(id, sha, msg string) {
		t.Helper()
		_, moved, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: id, SHA: sha, Verdict: domain.ReviewApprove, By: "run-7"})
		if msg == "" && (err != nil || !moved) || msg != "" && (!errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), msg)) {
			t.Fatalf("approve %s at %.4s: moved %v, %v; want %q", id, sha, moved, err, msg)
		}
	}
	itemAdd(t, items, "DEMO-1", spec, domain.ItemReady)
	itemClaim(t, items, "DEMO-1")
	post(run("DEMO-1", a, "check", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemRunning})
	head("DEMO-1", a, "")
	// The second check has its own slot at the sha, and its own first verdict.
	post(run("DEMO-1", a, "security", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemReview, Moved: true})
	post(run("DEMO-1", a, "security", domain.GateRed, 3), gatesvc.Result{Outcome: domain.GateGreen, State: domain.ItemReview})
	head("DEMO-1", a, domain.GateGreen)
	st, err := gate.Status(ctx, domain.ClassEdge, "DEMO-1", a)
	if err != nil || !maps.Equal(st.Outcomes, map[string]domain.GateOutcome{"check": domain.GateGreen, "security": domain.GateGreen}) {
		t.Errorf("status at a: %v, %v", st.Outcomes, err)
	}
	// A newer head with one check green is not reviewable, nor landable.
	post(run("DEMO-1", b, "check", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemReview})
	head("DEMO-1", b, "")
	approve("DEMO-1", a, "the gated head is bbbbbbbbbbbb")
	approve("DEMO-1", b, "the verdict needs every check green: bbbbbbbbbbbb still waits on one")
	post(run("DEMO-1", b, "security", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemReview})
	approve("DEMO-1", b, "")
	c := gateSHA("c")
	post(run("DEMO-1", c, "security", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemLanding})
	if _, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", c, m, domain.ProofRemote); !errors.Is(err, domain.ErrItemConflict) || moved ||
		!strings.Contains(err.Error(), "the landing needs every check green: cccccccccccc still waits on one") {
		t.Errorf("landing a head with one check green: moved %v, %v", moved, err)
	}
	if st := itemState(t, items, "DEMO-1"); st != domain.ItemLanding {
		t.Errorf("after the refused landing: %s", st)
	}
	// The approved head lands whatever was gated after it (review M1).
	if state, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, m, domain.ProofRemote); err != nil || !moved || state != domain.ItemDone {
		t.Errorf("landing the approved head: %q, moved %v, %v", state, moved, err)
	}
	// One red check makes the head red whatever the other says.
	itemAdd(t, items, "DEMO-2", spec, domain.ItemReady)
	itemClaim(t, items, "DEMO-2")
	post(run("DEMO-2", a, "security", domain.GateRed, 2), gatesvc.Result{Outcome: domain.GateRed, Fresh: true, State: domain.ItemRunning})
	post(run("DEMO-2", a, "check", domain.GateGreen, 0), gatesvc.Result{Outcome: domain.GateGreen, Fresh: true, State: domain.ItemRunning})
	head("DEMO-2", a, domain.GateRed)
	if n := tableRows(t, app, "gate_result"); n != 7 {
		t.Errorf("gate_result holds %d rows, want 7", n)
	}
}

// ULT-IT1 put the item's run and its tokens on /v1/items/{id} and the
// board. A gate result, a verdict and a landing are about a commit: none of
// them writes a run, and the item's run fields read the same before and
// after each.
func TestGateRowsLeaveTheRunFieldsAlone(t *testing.T) {
	ctx := context.Background()
	items, app, su := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b := gateSHA("a"), gateSHA("b")
	// The runs name the item before it exists: the link is the store's to make.
	if _, err := su.Exec(ctx, `
		INSERT INTO project (slug) VALUES ('demo-app');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'demo-app', 'mac-1', now(), now());
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_key, round)
		SELECT 'r' || g, 's1', 'demo-app', 'mac-1', 'subagent', 'done', now(), '', now() + g * interval '1 minute', now(), 'DEMO-1', '1 k', 'fix ' || g
		FROM generate_series(1, 2) g;
		INSERT INTO api_usage (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, host_id, message_id, model, session_id, agent_id, ts)
		SELECT 100, 20, 3, 4, 'mac-1', 'm' || g, 'opus', 's1', 'r' || g, now() FROM generate_series(1, 2) g`); err != nil {
		t.Fatal(err)
	}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, items, "DEMO-1")
	type fields struct {
		agent, run string
		tokens     int64
		runs       string
	}
	read := func() (one, board fields) {
		t.Helper()
		v, err := items.View(ctx, "DEMO-1")
		if err != nil {
			t.Fatal(err)
		}
		page, err := items.Board(ctx, domain.ItemFilter{Project: "demo-app"})
		if err != nil {
			t.Fatal(err)
		}
		runs := tableDigest(t, su, "agent_run")
		one = fields{v.Agent, v.RunID, v.Tokens, runs}
		for _, p := range page.Items {
			if p.ID == "DEMO-1" {
				board = fields{p.Agent, p.RunID, p.Tokens, runs}
			}
		}
		return one, board
	}
	want, onBoard := read()
	if want.run != "r2" || want.tokens != 2*127 || onBoard != want {
		t.Fatalf("before any gate: the item reads %+v, the board %+v; want run r2 and 254 tokens in both", want, onBoard)
	}
	step := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if one, board := read(); one != want || board != want {
			t.Errorf("after %s the item reads %+v, the board %+v; want %+v", name, one, board, want)
		}
	}
	_, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", a, domain.GateNotRun, 0))
	step("a run that did not happen", err)
	_, err = gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", a, domain.GateRed, 1))
	step("a red gate", err)
	res, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", b, domain.GateGreen, 0))
	step("the green gate that moves it to review", err)
	_, _, err = gate.Review(ctx, domain.ClassEdge, domain.Review{ItemID: "DEMO-1", SHA: b, Verdict: domain.ReviewChanges, By: "rev-1"})
	step("a changes verdict", err)
	_, _, err = gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: b, Verdict: domain.ReviewApprove, By: "rev-1"})
	step("an approval", err)
	state, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, gateSHA("9"), domain.ProofRemote)
	step("the landing", err)
	// The anchor: those calls did happen.
	if !res.Moved || !moved || state != domain.ItemDone || tableRows(t, app, "gate_result") != 3 || tableRows(t, app, "review") != 2 {
		t.Errorf("gate moved %v, landing moved %v to %s, %d gate rows, %d reviews; want the whole path", res.Moved, moved, state,
			tableRows(t, app, "gate_result"), tableRows(t, app, "review"))
	}
}

// An approval can be taken back after another
// head was gated, and a landing names only the approval Head offers.
func TestApprovalOfAnOlderHead(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b, m := gateSHA("a"), gateSHA("b"), gateSHA("9")
	review := func(by domain.Class, sha, v string) error {
		_, _, err := gate.Review(ctx, by, domain.Review{ItemID: "DEMO-1", SHA: sha, Verdict: v, By: "run-9"})
		return err
	}
	offers := func(want string) {
		t.Helper()
		if h, err := gate.Head(ctx, domain.ClassEdge, "DEMO-1"); err != nil || h.Approved != want {
			t.Fatalf("head offers %.12s, %v; want %.12s", h.Approved, err, want)
		}
	}
	green := func(sha string) {
		t.Helper()
		if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", sha, domain.GateGreen, 0)); err != nil {
			t.Fatal(err)
		}
	}
	land := func(sha, msg string) {
		t.Helper()
		if _, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", sha, m, domain.ProofRemote); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), msg) || moved {
			t.Errorf("landing %.12s: %v; want a refusal with %q", sha, err, msg)
		}
	}
	gateReviewed(t, items, gate, "DEMO-1", a)
	if err := review(domain.ClassOperator, a, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	green(b)
	offers(a)
	if err := review(domain.ClassEdge, a, domain.ReviewChanges); err != nil {
		t.Fatalf("changes on the approved sha with another head gated: %v", err)
	}
	offers("")
	land(a, "landing needs an approving verdict on")
	// Only an approval is taken back: neither verdict reaches an old head otherwise.
	for _, v := range []string{domain.ReviewChanges, domain.ReviewApprove} {
		if err := review(domain.ClassOperator, a, v); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), "the gated head is") {
			t.Errorf("%s on an old head with no approval: %v; want a conflict", v, err)
		}
	}

	// Two approved shas: the older one does not land.
	green(a)
	if err := review(domain.ClassOperator, a, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	green(b)
	if err := review(domain.ClassOperator, b, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	offers(b)
	land(a, "another commit was approved after")
	if st, moved, err := gate.Landed(ctx, domain.ClassEdge, "DEMO-1", b, m, domain.ProofRemote); err != nil || !moved || st != domain.ItemDone {
		t.Errorf("the newest approval: %s, %v, %v; want it landed", st, moved, err)
	}
}
