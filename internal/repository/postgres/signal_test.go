package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
	"github.com/DanielSilva33/ultron/internal/testutil/sessionid"
)

func signalDB(t *testing.T) (signalsvc.Service, itemsvc.Service, *pgxpool.Pool) {
	t.Helper()
	items, app, su := itemDB(t)
	// The case of a hook's slug: the folder's.
	if _, err := su.Exec(context.Background(), `INSERT INTO project (slug) VALUES ('Demo-App'), ('other-app')`); err != nil {
		t.Fatal(err)
	}
	return signalsvc.Service{Store: Item{Pool: app}, Now: items.Now}, items, app
}

func doctorObs(fp string, evidence ...string) domain.SignalObs {
	return domain.SignalObs{Project: "demo-app", Kind: domain.SignalDoctor, Fingerprint: fp, Evidence: evidence}
}

func gateObs(i int) domain.SignalObs {
	return domain.SignalObs{Project: "demo-app", Kind: domain.SignalGateRed, Fingerprint: fmt.Sprintf("TestCase%d", i)}
}

func signalDo(t *testing.T, res signalsvc.Result, err error, filed bool, held string) signalsvc.Result {
	t.Helper()
	if err != nil || res.Filed != filed || res.Held != held || filed && res.ItemID == "" {
		t.Fatalf("signal: %+v, %v; want filed %v, held %q", res, err, filed, held)
	}
	return res
}

func itemCount(t *testing.T, pool *pgxpool.Pool, where string) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM item WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A failing doctor check files exactly one proposed item, a replay files
// none, and only the operator accepts it.
func TestSignalFilesOneItem(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("config", "run-1"))
	first := signalDo(t, r, err, true, "")
	it, err := items.Get(ctx, first.ItemID)
	if err != nil || it.State != domain.ItemProposed || it.Title != "doctor: the config check fails" || it.OriginTrust != domain.TrustAgent ||
		it.Class != "small" || it.Source == nil || it.Source.ExternalID != "doctor:config" {
		t.Fatalf("filed item %+v, %v", it, err)
	}
	if ev := itemLast(t, items, it.ID); ev.Op != domain.OpPropose || ev.By != domain.PrincipalBrain || ev.Channel != "signal" {
		t.Errorf("journaled as %+v", ev)
	}
	r, err = sig.Report(ctx, domain.ClassOperator, doctorObs("config", "run-2", "run-1"))
	if again := signalDo(t, r, err, false, domain.HeldOpen); again.ItemID != first.ItemID || again.Count != 2 {
		t.Errorf("replay %+v, want count 2 on %s", again, first.ItemID)
	}
	row, ok, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalDoctor, "config")
	if err != nil || !ok || row.Count != 2 || row.ItemID != first.ItemID || row.Held != domain.HeldOpen ||
		!slices.Equal(row.Evidence, []string{"run-2", "run-1"}) || row.OriginTrust != domain.TrustAgent || !row.LastSeen.After(row.FirstSeen) {
		t.Errorf("row %+v, %v", row, err)
	}
	if n := itemCount(t, app, `true`); n != 1 {
		t.Errorf("%d items, want 1", n)
	}
	if _, err := items.Apply(ctx, itAgent, "api", it.ID, domain.OpApprove, domain.ItemData{}); !errors.Is(err, domain.ErrItemForbidden) {
		t.Errorf("agent approve: %v", err)
	}
	// The template is a whole spec: approved, it is ready.
	itemMove(t, items, itOperator, it.ID, domain.OpApprove, domain.ItemData{}, domain.ItemReady)
	if _, err := sig.Report(ctx, domain.ClassAgent, doctorObs("parity")); !errors.Is(err, domain.ErrSignalInvalid) {
		t.Errorf("off the allowlist: %v", err)
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("journal: %v", err)
	}
}

// A signal that recurs after its item is done files a new one linked to it;
// while that one is open it only counts, and a dropped one stays quiet.
func TestSignalRefilesAfterDone(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("memory"))
	first := signalDo(t, r, err, true, "")
	itemMove(t, items, itOperator, first.ItemID, domain.OpApprove, domain.ItemData{}, domain.ItemReady)
	r, err = sig.Report(ctx, domain.ClassAgent, doctorObs("memory"))
	signalDo(t, r, err, false, domain.HeldOpen)
	itemLand(t, items, first.ItemID)

	r, err = sig.Report(ctx, domain.ClassAgent, doctorObs("memory"))
	second := signalDo(t, r, err, true, "")
	it, err := items.Get(ctx, second.ItemID)
	if err != nil || second.ItemID == first.ItemID || it.State != domain.ItemProposed ||
		it.Context != "Seen again after "+first.ItemID+" was closed." || it.DedupKey != "signal:doctor:memory:2" {
		t.Fatalf("refiled %+v, %v (first %s)", it, err, first.ItemID)
	}
	row, _, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalDoctor, "memory")
	if err != nil || row.ItemID != second.ItemID || !slices.Equal(row.PriorItems, []string{first.ItemID}) || row.Held != "" || row.Count != 3 {
		t.Errorf("row %+v, %v", row, err)
	}
	r, err = sig.Report(ctx, domain.ClassAgent, doctorObs("memory"))
	signalDo(t, r, err, false, domain.HeldOpen)

	itemMove(t, items, itOperator, second.ItemID, domain.OpDrop, domain.ItemData{Reason: "known"}, domain.ItemDropped)
	r, err = sig.Report(ctx, domain.ClassAgent, doctorObs("memory"))
	signalDo(t, r, err, false, domain.HeldDropped)
	if n := itemCount(t, app, `true`); n != 2 {
		t.Errorf("%d items, want 2", n)
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("journal: %v", err)
	}
}

func TestSignalFences(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	// A protected area is counted and files nothing.
	for want := int64(1); want <= 2; want++ {
		r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("canary"))
		if got := signalDo(t, r, err, false, domain.HeldProtected); got.Count != want || got.ItemID != "" {
			t.Errorf("protected: %+v", got)
		}
	}
	// Five open signal-born items in a project, then none.
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady) // the operator's own does not count
	var open []string
	for i := range domain.SelfFiledOpenMax {
		r, err := sig.Raise(ctx, gateObs(i))
		open = append(open, signalDo(t, r, err, true, "").ItemID)
	}
	r, err := sig.Raise(ctx, gateObs(9))
	signalDo(t, r, err, false, domain.HeldCap)
	other := gateObs(9)
	other.Project = "other-app"
	r, err = sig.Raise(ctx, other)
	signalDo(t, r, err, true, "")
	itemMove(t, items, itOperator, open[0], domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	r, err = sig.Raise(ctx, gateObs(9))
	signalDo(t, r, err, true, "")
	if n := itemCount(t, app, `project = 'demo-app' AND source_kind = 'signal' AND state = 'proposed'`); n != domain.SelfFiledOpenMax {
		t.Errorf("%d open signal-born items, want %d", n, domain.SelfFiledOpenMax)
	}
	if _, err := sig.Report(ctx, domain.ClassAgent, gateObs(1)); !errors.Is(err, domain.ErrSignalForbidden) {
		t.Errorf("an agent's red gate: %v", err)
	}
}

// Under half of a rule's last closed items landed without rework: the rule
// turns itself off, says so in one item, and stays off.
func TestSignalKillRule(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	// Review m5: what a head went through on its way to done.
	way := map[string]string{
		"red":     `INSERT INTO gate_result (item_id, sha, outcome, exit_code, duration_ms, check_name, at, argv, config_digest) VALUES ($1, repeat('a', 40), 'red', 1, 1, 'check', (SELECT updated_at FROM item WHERE id = $1), '{/bin/false}', repeat('0', 64))`,
		"not_run": `INSERT INTO gate_result (item_id, sha, outcome, exit_code, duration_ms, check_name, at, argv, config_digest) VALUES ($1, repeat('a', 40), 'not_run', 0, 1, 'check', now(), '{/bin/false}', repeat('0', 64))`,
		"changes": `INSERT INTO review (item_id, sha, verdict, reviewer, at) VALUES ($1, repeat('a', 40), 'changes', 'run-2', now())`,
		"approve": `INSERT INTO review (item_id, sha, verdict, reviewer, at) VALUES ($1, repeat('a', 40), 'approve', 'run-2', now())`,
	}
	closeOne := func(i int, land bool, saw ...string) {
		t.Helper()
		r, err := sig.Raise(ctx, gateObs(i))
		id := signalDo(t, r, err, true, "").ItemID
		if !land {
			itemMove(t, items, itOperator, id, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
			return
		}
		itemMove(t, items, itOperator, id, domain.OpApprove, domain.ItemData{}, domain.ItemReady)
		for _, s := range saw {
			if s == "question" {
				itemMove(t, items, itOperator, id, domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "q"}, domain.ItemBlocked)
				itemMove(t, items, itOperator, id, domain.OpUnblock, domain.ItemData{Answer: "a"}, domain.ItemReady)
			} else if _, err := app.Exec(ctx, way[s], id); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
		itemLand(t, items, id)
	}
	// 6 done of 9: too few to judge. The tenth closes it at 6 done of 10,
	// two of them reworked: 4 landed clean.
	for i, saw := range [][]string{{"red"}, {"changes", "approve"}, {"question"}, {"not_run"}, {"approve"}, nil} {
		closeOne(i, true, saw...)
	}
	for i := 6; i < 9; i++ {
		closeOne(i, false)
	}
	// The gate route takes a red for an item that is done: it is no rework.
	var clean string
	if err := app.QueryRow(ctx, `SELECT i.id FROM item i WHERE i.state = 'done' AND NOT EXISTS (SELECT 1 FROM gate_result g WHERE g.item_id = i.id)
		AND NOT EXISTS (SELECT 1 FROM review r WHERE r.item_id = i.id) ORDER BY i.id LIMIT 1`).Scan(&clean); err != nil {
		t.Fatal(err)
	}
	late := gatesvc.Service{Store: Item{Pool: app}, Now: func() time.Time { return items.Now().Add(time.Hour) }}
	if r, err := late.Record(ctx, domain.ClassEdge, gateRun(clean, gateSHA("e"), domain.GateRed, 1)); err != nil || !r.Fresh || r.State != domain.ItemDone {
		t.Fatalf("a red on %s, done: %+v, %v", clean, r, err)
	}
	var open []string
	for i := 50; i < 52; i++ {
		r, err := sig.Raise(ctx, gateObs(i))
		open = append(open, signalDo(t, r, err, true, "").ItemID)
	}
	closeOne(9, false)
	r, err := sig.Raise(ctx, gateObs(100))
	signalDo(t, r, err, false, domain.HeldRuleOff)
	r, err = sig.Raise(ctx, gateObs(101))
	signalDo(t, r, err, false, domain.HeldRuleOff)
	var landed, of int
	if err := app.QueryRow(ctx, `SELECT landed, of FROM signal_rule_off WHERE kind = $1`, domain.SignalGateRed).Scan(&landed, &of); err != nil || landed != 4 || of != 10 {
		t.Errorf("rule off row: %d of %d, %v; want 4 of 10", landed, of, err)
	}
	if n := itemCount(t, app, `title = 'signal rule gate-red-main turned itself off' AND state = 'proposed' AND class = 'protected'`); n != 1 {
		t.Errorf("%d notices, want 1", n)
	}
	if n := itemCount(t, app, `state = 'proposed'`); n != 3 {
		t.Errorf("%d proposed items, want the notice and the two still open", n)
	}
	// Off is the operator's to undo: a record that recovers (6 clean of
	// 12) does not turn the rule on again.
	for _, id := range open {
		itemMove(t, items, itOperator, id, domain.OpApprove, domain.ItemData{}, domain.ItemReady)
		itemLand(t, items, id)
	}
	r, err = sig.Raise(ctx, gateObs(102))
	signalDo(t, r, err, false, domain.HeldRuleOff)
	// The other rule still files, and the brain cannot turn a rule on again.
	r, err = sig.Report(ctx, domain.ClassAgent, doctorObs("config"))
	signalDo(t, r, err, true, "")
	for _, q := range []string{`DELETE FROM signal_rule_off`, `UPDATE signal_rule_off SET landed = 10`} {
		if _, err := app.Exec(ctx, q); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s as the brain: %v", q, err)
		}
	}
}

// Review M3, the undo. A rule the operator turns on again files again and
// is judged only on items closed after that: the record that turned it off
// does not turn it off at the next report. Failing again turns it off again
// and says so in a new item.
func TestSignalRuleTurnedOnAgain(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	drop := func(i int) {
		t.Helper()
		r, err := sig.Raise(ctx, gateObs(i))
		itemMove(t, items, itOperator, signalDo(t, r, err, true, "").ItemID, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	}
	offRows := func(want, wantOpen int) {
		t.Helper()
		var n, open int
		if err := app.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE on_at IS NULL) FROM signal_rule_off WHERE kind = $1`, domain.SignalGateRed).Scan(&n, &open); err != nil || n != want || open != wantOpen {
			t.Fatalf("signal_rule_off: %d row(s), %d open, %v; want %d and %d", n, open, err, want, wantOpen)
		}
	}
	for i := range 10 {
		drop(i)
	}
	r, err := sig.Raise(ctx, gateObs(100))
	signalDo(t, r, err, false, domain.HeldRuleOff)
	offRows(1, 1)
	// The operator's statement (docs/board.md#signals), with the test's clock.
	err = pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE NONE"); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE signal_rule_off SET on_at = $2 WHERE kind = $1 AND on_at IS NULL`, domain.SignalGateRed, items.Now())
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("%d rows turned on", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	offRows(1, 0)
	// 0 of the last 10 landed, all closed before: the rule files anyway.
	for i := 200; i < 210; i++ {
		drop(i)
	}
	offRows(1, 0)
	// 0 of the 10 closed since: off again, with a notice of its own.
	r, err = sig.Raise(ctx, gateObs(300))
	signalDo(t, r, err, false, domain.HeldRuleOff)
	offRows(2, 1)
	if n := itemCount(t, app, `title = 'signal rule gate-red-main turned itself off' AND state = 'proposed'`); n != 2 {
		t.Errorf("%d notices, want one for each time the rule turned itself off: 2", n)
	}
}

func TestSignalPlans(t *testing.T) {
	ctx := context.Background()
	_, _, app := signalDB(t)
	for sql, c := range map[string]struct {
		args []any
		want []string
	}{
		signalOpenSQL: {[]any{"demo-app"}, []string{"item_board_idx"}},
		// Every project with a taken item, which no session row shows.
		signalProjectSQL: {[]any{"demo-app"}, []string{"item_board_idx", "item_done_idx"}},
		signalRecordSQL:  {[]any{domain.SignalGateRed, domain.SignalKillWindow}, []string{"item_signal_closed_idx", "gate_result_decided_idx", "review_item_idx"}},
	} {
		var lines []string
		err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+sql, c.args...)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		text := strings.Join(lines, "\n")
		for _, want := range c.want {
			if err != nil || !strings.Contains(text, " "+want+" ") || strings.Contains(text, "Seq Scan on item ") {
				t.Errorf("%v; want a scan of %s\n%s", err, want, text)
			}
		}
	}
}

// M3: the signal source kind and key prefix are the brain's. A proposal that
// takes either is refused, and rows that hold the kind without being filed
// by the brain move neither the project cap nor the kill rule.
func TestSignalNamespaceIsTheBrains(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	for name, by := range map[string]domain.Principal{"agent": itAgent, "operator": itOperator} {
		for what, edit := range map[string]func(*domain.ItemData){
			"the source kind": func(d *domain.ItemData) {
				d.Source = &domain.ItemSource{Kind: domain.SignalSourceKind, ExternalID: "doctor:memory"}
			},
			"the key prefix":       func(d *domain.ItemData) { d.DedupKey = "signal:doctor:memory:1" },
			"the key prefix, bent": func(d *domain.ItemData) { d.DedupKey = " Signal:doctor:memory:1" },
		} {
			d := itemProposal("demo-app", "run-1")
			edit(&d)
			if _, _, err := items.Create(ctx, by, "cli", domain.OpPropose, "", d); !errors.Is(err, domain.ErrItemForbidden) || !strings.Contains(err.Error(), "is the brain's") {
				t.Errorf("%s takes %s: %v; want a refusal that names the brain", name, what, err)
			}
		}
	}
	if n := tableRows(t, app, "item"); n != 0 {
		t.Fatalf("the refusals stored %d item(s)", n)
	}
	// Rows from before the rule: the kind, but no brain event behind them.
	for i := 1; i <= domain.SelfFiledOpenMax+domain.SignalKillMin; i++ {
		itemAdd(t, items, fmt.Sprintf("DEMO-%d", i), itemSpec(), domain.ItemReady)
	}
	if _, err := app.Exec(ctx, `UPDATE item SET source_kind = 'signal', source_external_id = 'doctor:memory',
		state = CASE WHEN split_part(id, '-', 2)::int > $1 THEN 'dropped' ELSE state END`, domain.SelfFiledOpenMax); err != nil {
		t.Fatal(err)
	}
	res, err := sig.Raise(ctx, doctorObs("memory"))
	if err != nil || !res.Filed || res.Held != "" {
		t.Fatalf("a real failure beside %d forged open rows and %d dropped ones: %+v, %v; want it filed", domain.SelfFiledOpenMax, domain.SignalKillMin, res, err)
	}
	if n := tableRows(t, app, "signal_rule_off"); n != 0 {
		t.Errorf("forged dropped rows turned %d rule(s) off", n)
	}
	it, err := items.Get(ctx, res.ItemID)
	if err != nil || it.Title != "doctor: the memory check fails" || it.DedupKey != "signal:doctor:memory:1" {
		t.Errorf("the filed item: %q key %q, %v", it.Title, it.DedupKey, err)
	}
}

// M4: an item filed for a signal is as trusted as the signal's reporter, an
// agent's reports spend the agents' proposals of the day, and a report names
// a project a session was ingested for.
func TestSignalInheritsItsReporter(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	trust := func(id string) (row, journal string) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT i.origin_trust, coalesce(e.data->>'origin_trust', '') FROM item i
			JOIN item_event e ON e.item_id = i.id AND e.op = 'propose' WHERE i.id = $1`, id).Scan(&row, &journal); err != nil {
			t.Fatal(err)
		}
		return row, journal
	}
	r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("config"))
	byAgent := signalDo(t, r, err, true, "")
	r, err = sig.Report(ctx, domain.ClassOperator, doctorObs("memory"))
	byOperator := signalDo(t, r, err, true, "")
	r, err = sig.Raise(ctx, gateObs(1))
	byCode := signalDo(t, r, err, true, "")
	for id, want := range map[string]string{byAgent.ItemID: domain.TrustAgent, byOperator.ItemID: domain.TrustOperator, byCode.ItemID: domain.TrustCode} {
		if row, journal := trust(id); row != want || journal != want {
			t.Errorf("%s: origin_trust %q, journaled %q; want %q in both", id, row, journal, want)
		}
	}
	// Nobody set it from outside.
	d := itemProposal("demo-app", "run-1")
	d.OriginTrust = domain.TrustCode
	for _, by := range []domain.Principal{itAgent, itOperator} {
		if _, _, err := items.Create(ctx, by, "cli", domain.OpPropose, "", d); !errors.Is(err, domain.ErrItemForbidden) || !strings.Contains(err.Error(), "origin_trust") {
			t.Errorf("%s names its own trust: %v; want a refusal that names origin_trust", by, err)
		}
	}

	// An invented slug: nothing counted, nothing filed.
	before := tableRows(t, app, "signal")
	ghost := doctorObs("config")
	ghost.Project = "ghost-app"
	for _, by := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		if _, err := sig.Report(ctx, by, ghost); !errors.Is(err, domain.ErrSignalInvalid) || !strings.Contains(err.Error(), "is not known") {
			t.Errorf("%s reports for an unknown project: %v; want it refused as not known", by, err)
		}
	}
	if n := tableRows(t, app, "signal"); n != before || itemCount(t, app, `project = 'ghost-app'`) != 0 {
		t.Errorf("the refused reports left %d signal rows (were %d) or an item", n, before)
	}

	// The agents' day in other-app: two reports and eight proposals are the
	// ten; neither route files an eleventh.
	other := func(fp string) domain.SignalObs {
		o := doctorObs(fp)
		o.Project = "other-app"
		return o
	}
	for _, fp := range []string{"config", "memory"} {
		r, err = sig.Report(ctx, domain.ClassAgent, other(fp))
		signalDo(t, r, err, true, "")
	}
	for i := range domain.ProposalsPerProjectDay - 2 {
		if _, _, err := items.Create(ctx, itAgent, "cli", domain.OpPropose, "", itemProposal("other-app", fmt.Sprintf("run-%d", i))); err != nil {
			t.Fatalf("proposal %d: %v", i+1, err)
		}
	}
	if _, _, err := items.Create(ctx, itAgent, "cli", domain.OpPropose, "", itemProposal("other-app", "run-x")); !errors.Is(err, domain.ErrItemQuota) {
		t.Errorf("a proposal after 2 reports and %d proposals: %v; want the quota", domain.ProposalsPerProjectDay-2, err)
	}
	r, err = sig.Report(ctx, domain.ClassAgent, other("healthz"))
	if held := signalDo(t, r, err, false, domain.HeldQuota); held.Count != 1 || held.ItemID != "" {
		t.Errorf("held report %+v, want it counted once with no item", held)
	}
	row, _, err := Item{Pool: app}.Signal(ctx, "other-app", domain.SignalDoctor, "healthz")
	if err != nil || row.Held != domain.HeldQuota || row.OriginTrust != domain.TrustAgent {
		t.Errorf("held row %+v, %v", row, err)
	}
	// The quota is the agents': the operator's report and the brain's own
	// signal still file.
	r, err = sig.Report(ctx, domain.ClassOperator, other("healthz"))
	signalDo(t, r, err, false, domain.HeldQuota) // the row is an agent's for good
	o := gateObs(2)
	o.Project = "other-app"
	r, err = sig.Raise(ctx, o)
	signalDo(t, r, err, true, "")
	if err := items.Verify(ctx); err != nil {
		t.Errorf("journal: %v", err)
	}
}

// The quota read: each arm has an index on what it filters by. On a small
// table the planner answers the day's agent arm from item_event_run_idx (the
// same predicate) and filters, so that arm is read with the index dropped in
// a transaction that rolls back.
func TestItemQuotaPlan(t *testing.T) {
	ctx := context.Background()
	_, _, su := itemDB(t)
	plan := func(drop string) string {
		t.Helper()
		tx, err := su.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off;"+drop); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+itemQuotaSQL, "demo-app", "run-1", itemT0)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || strings.Contains(strings.Join(lines, "\n"), "Seq Scan") {
			t.Fatalf("%v\n%s", err, strings.Join(lines, "\n"))
		}
		return strings.Join(lines, "\n")
	}
	scans := func(text, index, cond string) bool {
		lines := strings.Split(text, "\n")
		for i, l := range lines[:len(lines)-1] {
			if strings.Contains(l, "using "+index+" on item_event") && strings.Contains(lines[i+1], "Index Cond: ("+cond) {
				return true
			}
		}
		return false
	}
	whole := plan("")
	if !scans(whole, "item_event_run_idx", "(data ->> 'run'") || !scans(whole, "item_event_signal_agent_idx", "at >= ") {
		t.Errorf("want the run arm on item_event_run_idx and the signal arm on item_event_signal_agent_idx, each by its condition\n%s", whole)
	}
	if day := plan("DROP INDEX item_event_run_idx"); !scans(day, "item_event_proposal_idx", "at >= ") || !scans(day, "item_event_signal_agent_idx", "at >= ") {
		t.Errorf("want the day's arms on item_event_proposal_idx and item_event_signal_agent_idx by at\n%s", day)
	}
	var kept bool
	if err := su.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'item_event_run_idx')`).Scan(&kept); err != nil || !kept {
		t.Fatalf("item_event_run_idx after the rollback: %v, %v", kept, err)
	}
}

// L3: an evidence id is stored and shown; one that looks like a credential
// is refused before anything is counted.
func TestSignalEvidenceIsScanned(t *testing.T) {
	ctx := context.Background()
	sig, _, app := signalDB(t)
	key := "AKIA" + "IOSFODNN7" + "EXAMPLE"
	if !scanner.Suspicious(key) {
		t.Fatal("the fixture id is not flagged by the scanner")
	}
	if _, err := (domain.SignalObs{Project: "demo-app", Kind: domain.SignalDoctor, Fingerprint: "config", Evidence: []string{key}}).Check(domain.ClassAgent, false); err != nil {
		t.Fatalf("the fixture id is refused by its shape, not by the scan: %v", err)
	}
	for name, call := range map[string]func(domain.SignalObs) (signalsvc.Result, error){
		"a report": func(o domain.SignalObs) (signalsvc.Result, error) { return sig.Report(ctx, domain.ClassAgent, o) },
		"a raise":  func(o domain.SignalObs) (signalsvc.Result, error) { return sig.Raise(ctx, o) },
	} {
		if _, err := call(doctorObs("config", "run-1", key)); !errors.Is(err, domain.ErrSignalInvalid) || !strings.Contains(err.Error(), "looks like a secret") {
			t.Errorf("%s with a key as evidence: %v; want it refused as a secret", name, err)
		}
	}
	if n := tableRows(t, app, "signal") + tableRows(t, app, "item"); n != 0 {
		t.Errorf("the refusals stored %d row(s)", n)
	}
	r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("config", "run-1"))
	signalDo(t, r, err, true, "")
}

// An observation of a main session names it by its UUID, which the scan takes
// for a token: the row keeps the head of it, and never the whole.
func TestSignalEvidenceOfAMainSession(t *testing.T) {
	ctx := context.Background()
	sig, _, app := signalDB(t)
	session, other := sessionid.New(), sessionid.New()
	if !scanner.Suspicious(session) {
		t.Fatalf("anchor: the scanner lets %s through", session)
	}
	evidence := []string{"run-1", session}
	r, err := sig.Report(ctx, domain.ClassAgent, doctorObs("config", evidence...))
	signalDo(t, r, err, true, "")
	if _, err := sig.Raise(ctx, doctorObs("config", session, other)); err != nil {
		t.Fatal(err)
	}
	s, ok, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalDoctor, "config")
	if want := []string{"run-1", session[:8], other[:8]}; err != nil || !ok || !slices.Equal(s.Evidence, want) {
		t.Errorf("evidence %q, want %q (%v, %v)", s.Evidence, want, ok, err)
	}
	if evidence[1] != session {
		t.Error("the caller's list was changed")
	}
}

// Review m7: two reports at the same moment. Both are queued behind one
// writer, so each has begun before the other is stored: the count, the one
// item a fingerprint files and the project's cap must hold all the same.
func TestSignalReportsAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	type answer struct {
		res signalsvc.Result
		err error
	}
	both := func(a, b func() (signalsvc.Result, error)) (out [2]answer) {
		t.Helper()
		held, release, first := make(chan int32, 1), make(chan struct{}), make(chan error, 1)
		go func() {
			first <- sig.Store.WriteSignal(ctx, func(tx domain.SignalTx) error {
				var pid int32
				err := tx.(*itemTx).tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid)
				held <- pid
				<-release
				return err
			})
		}()
		pid := <-held
		var wg sync.WaitGroup
		for i, report := range []func() (signalsvc.Result, error){a, b} {
			wg.Go(func() { out[i].res, out[i].err = report() })
		}
		queued := 0
		for end := time.Now().Add(10 * time.Second); queued != 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if err := app.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid))`, pid).Scan(&queued); err != nil {
				t.Error(err)
				break
			}
		}
		close(release)
		wg.Wait()
		if err := <-first; err != nil || queued != 2 {
			t.Fatalf("%d of 2 reports waited for the first writer, %v", queued, err)
		}
		for _, o := range out {
			if o.err != nil {
				t.Fatal(o.err)
			}
		}
		return out
	}

	same := func() (signalsvc.Result, error) { return sig.Report(ctx, domain.ClassAgent, doctorObs("config")) }
	got := both(same, same)
	if got[0].res.Count > got[1].res.Count {
		got[0], got[1] = got[1], got[0]
	}
	one, two := got[0].res, got[1].res
	if one.Count != 1 || !one.Filed || two.Count != 2 || two.Filed || two.Held != domain.HeldOpen || two.ItemID != one.ItemID {
		t.Errorf("the same signal twice at once: %+v and %+v; want one item, the second counted on it", one, two)
	}
	if n := itemCount(t, app, `source_kind = 'signal'`); n != 1 {
		t.Errorf("%d items filed, want 1", n)
	}

	// One place left under the project's cap, two signals for it.
	for i := 1; i < domain.SelfFiledOpenMax-1; i++ {
		r, err := sig.Raise(ctx, gateObs(i))
		signalDo(t, r, err, true, "")
	}
	got = both(func() (signalsvc.Result, error) { return sig.Raise(ctx, gateObs(20)) },
		func() (signalsvc.Result, error) { return sig.Raise(ctx, gateObs(21)) })
	if got[1].res.Filed {
		got[0], got[1] = got[1], got[0]
	}
	if !got[0].res.Filed || got[1].res.Filed || got[1].res.Held != domain.HeldCap {
		t.Errorf("two signals for the last place: %+v and %+v; want one filed, one held (%s)", got[0].res, got[1].res, domain.HeldCap)
	}
	if n := itemCount(t, app, `source_kind = 'signal' AND state = 'proposed'`); n != domain.SelfFiledOpenMax {
		t.Errorf("%d open signal-born items, want %d", n, domain.SelfFiledOpenMax)
	}
	if err := items.Verify(ctx); err != nil {
		t.Error(err)
	}
}

// TestAProjectWithItemsIsKnown: one that has work on the board and never had
// a session of its own takes a signal and a main gate. An agent's proposal
// alone does not make a slug known, or it could invent one.
func TestAProjectWithItemsIsKnown(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	report := func(project string, over bool) error {
		o := domain.SignalObs{Project: project, Kind: domain.SignalLane, Fingerprint: project, Reason: domain.LaneNotRunning}
		if over {
			o.Reason, o.Over = "", true
		}
		_, err := sig.Report(ctx, domain.ClassAgent, o)
		return err
	}
	create := func(project string, by domain.Principal, op domain.ItemOp) string {
		t.Helper()
		it, _, err := items.Create(ctx, by, "cli", op, "", itemProposal(project, ""))
		if err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	create("board-app", itOperator, domain.OpAdd)
	create("proposed-app", itAgent, domain.OpPropose)
	for _, state := range []string{"done", "dropped"} {
		id := create(state+"-app", itOperator, domain.OpAdd)
		if _, err := app.Exec(ctx, `UPDATE item SET state = $2, landed_sha = $3, approved_at = now(), goal = 'g', accept = 'a', class = 'small', checks = '{check}' WHERE id = $1`, id, state, gateSHA("a")); err != nil {
			t.Fatal(err)
		}
	}
	for project, known := range map[string]bool{"board-app": true, "done-app": true, "proposed-app": false, "dropped-app": false, "ghost-app": false} {
		if err := report(project, true); (err == nil) != known {
			t.Errorf("%s: %v, want known %v", project, err, known)
		}
	}
	if n := tableRows(t, app, "signal"); n != 0 {
		t.Errorf("what is over and was never told left %d rows", n)
	}
	if err := report("board-app", false); err != nil || itemCount(t, app, `project = 'board-app' AND state = 'proposed'`) != 1 {
		t.Errorf("the loop that is down is not on its board: %v", err)
	}
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	if _, err := gate.MainStatus(ctx, domain.ClassEdge, "board-app", gateSHA("a")); err != nil {
		t.Errorf("the main gate of a project with items: %v", err)
	}
}
