package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

type statusRow struct {
	Status string
	Ended  *time.Time
	Seen   time.Time
}

func runStatuses(t *testing.T, r []runRow) map[string]statusRow {
	t.Helper()
	out := map[string]statusRow{}
	for _, x := range r {
		out[x.ID] = statusRow{x.Status, x.Ended, x.LastSeen}
	}
	return out
}

func at(i int) time.Time { return t0.Add(time.Duration(i) * time.Second) }

// The reaper kills running runs quiet since the cutoff or whose session ended
// after their last activity; it never touches idle, done, failed or
// limit_hit. The clock is the cutoff argument: no sleeps.
func TestReaperKillsQuietAndOrphanedRuns(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	p, rp := Projector{Pool: app}, Reaper{Pool: app}
	n := 0
	project := func(evs ...domain.SpoolEvent) {
		t.Helper()
		if _, err := p.Project(ctx, batch(evs, int64(n), int64(n+1))); err != nil {
			t.Fatal(err)
		}
		n++
	}
	rate := func(k string) func(*domain.SpoolEvent) { return func(e *domain.SpoolEvent) { e.ErrorKind = k } }
	project(
		// active: the subagent moved at 40 and keeps its main run alive
		ev(1, "SessionStart", "s-act", "", nil), ev(2, "PreToolUse", "s-act", "", nil),
		ev(3, "SubagentStart", "s-act", "a-act", nil), ev(40, "PostToolUse", "s-act", "a-act", nil),
		// waiting for the user: idle is not a reaper state
		ev(5, "SessionStart", "s-idle", "", nil), ev(6, "Stop", "s-idle", "", nil),
		// finished runs
		ev(7, "SessionStart", "s-fin", "", nil), ev(8, "SubagentStart", "s-fin", "a-done", nil),
		ev(9, "SubagentStop", "s-fin", "a-done", nil), ev(10, "StopFailure", "s-fin", "", rate("rate_limit")),
		ev(11, "StopFailure", "s-fail", "", rate("server_error")),
		// the session ended after the cutoff, while its subagent was running
		ev(31, "SessionStart", "s-end", "", nil), ev(32, "SubagentStart", "s-end", "a-orphan", nil),
		ev(33, "PreToolUse", "s-end", "a-orphan", nil), ev(34, "SessionEnd", "s-end", "", nil),
		// resumed after its end: alive again
		ev(16, "SessionStart", "s-res", "", nil), ev(17, "SessionEnd", "s-res", "", nil),
		ev(45, "SessionStart", "s-res", "", func(e *domain.SpoolEvent) { e.Source = "resume" }),
		// quiet since 21
		ev(20, "SessionStart", "s-quiet", "", nil), ev(21, "PreToolUse", "s-quiet", "", nil),
		// only subagent events: the main run is a placeholder
		ev(22, "PostToolUse", "s-sub", "a-sub", nil),
	)

	live, err := (Reader{Pool: ro}).Runs(ctx, api.RunFilter{LiveSince: ptr(at(20)), Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(live); !strings.Contains(got, "s-sub") || !strings.Contains(got, "a-sub") {
		t.Errorf("placeholder main run with an active subagent must be live: %s", got)
	}

	cutoff := at(30)
	res, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: cutoff, OpenTool: cutoff})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.IDs, ","); got != "a-orphan,a-sub,s-quiet,s-sub" || res.Inactive != 3 || res.SessionEnded != 1 {
		t.Fatalf("reaped %s inactive=%d ended=%d", got, res.Inactive, res.SessionEnded)
	}
	want := map[string]string{
		"s-act": "running", "a-act": "running", "s-idle": "idle", "s-fin": "limit_hit", "a-done": "done",
		"s-fail": "failed", "s-end": "done", "a-orphan": "killed", "s-res": "running", "s-quiet": "killed",
		"s-sub": "killed", "a-sub": "killed",
	}
	got := runStatuses(t, runs(t, app))
	for id, st := range want {
		if got[id].Status != st {
			t.Errorf("%s: status %q, want %q", id, got[id].Status, st)
		}
		if st == "killed" && (got[id].Ended == nil || !got[id].Ended.Equal(got[id].Seen)) {
			t.Errorf("%s: killed run must end at its last activity: %+v", id, got[id])
		}
	}

	stale, err := (Reader{Pool: ro}).Runs(ctx, api.RunFilter{Stale: &api.StaleCutoffs{Quiet: cutoff, OpenTool: cutoff, KilledSince: t0}, Limit: 50})
	if err != nil || ids(stale) != "a-orphan,s-sub,a-sub,s-quiet" {
		t.Errorf("stale lists killed runs: %s %v", ids(stale), err)
	}

	again, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: cutoff, OpenTool: cutoff})
	if err != nil || len(again.IDs) != 0 {
		t.Fatalf("second pass must be a no-op: %+v %v", again, err)
	}

	// Late events: a newer one revives, an older or replayed one does not, and
	// a late stop event wins over killed.
	project(ev(50, "PostToolUse", "s-sub", "a-sub", nil))
	project(ev(19, "PostToolUse", "s-quiet", "", nil), ev(21, "PreToolUse", "s-quiet", "", nil))
	project(ev(46, "SubagentStop", "s-end", "a-orphan", nil))
	got = runStatuses(t, runs(t, app))
	for id, st := range map[string]string{"a-sub": "running", "s-sub": "running", "s-quiet": "killed", "a-orphan": "done"} {
		if got[id].Status != st {
			t.Errorf("late event: %s status %q, want %q", id, got[id].Status, st)
		}
	}
	if got["a-sub"].Ended != nil || got["s-sub"].Ended != nil {
		t.Errorf("a revived run must be open again: %+v %+v", got["a-sub"], got["s-sub"])
	}
	if e := got["a-orphan"].Ended; e == nil || !e.Equal(at(46)) {
		t.Errorf("late stop: ended %v, want %v", e, at(46))
	}
	if res, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: cutoff, OpenTool: cutoff}); err != nil || len(res.IDs) != 0 {
		t.Errorf("revived runs moved after the cutoff: %+v %v", res, err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestReapUsesRunningIndex(t *testing.T) {
	_, admin := appDB(t)
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+reapSQL, t0, t0)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		text := strings.Join(lines, "\n")
		for _, idx := range []string{"agent_run_running_idx", "run_event_run_ts_idx", "session_pkey"} {
			if !strings.Contains(text, idx) {
				t.Errorf("reap plan does not use %s\n%s", idx, text)
			}
		}
		if strings.Contains(text, "Seq Scan") {
			t.Errorf("reap plan scans a table\n%s", text)
		}
		// Main and subagent usage: a per-run lookup, or one hashed read of
		// the calls since the quiet cutoff; both are bounded. Which one the
		// planner picks on empty tables follows the row width (0007 flipped it).
		if !strings.Contains(text, "api_usage_main_tokens_idx") && !strings.Contains(text, "api_usage_agent_tokens_idx") &&
			!strings.Contains(text, "api_usage_ts_idx") {
			t.Errorf("reap plan reads api_usage without an index\n%s", text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Subagent activity moves the main run's last_seen past its status_at. A late
// main-run event between the two must not revive a killed main run: it is no
// newer than the activity the reaper judged, and the next pass would kill it
// again (flap).
func TestKilledMainRunIgnoresLateOlderEvent(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	p, rp := Projector{Pool: app}, Reaper{Pool: app}
	n := 0
	project := func(evs ...domain.SpoolEvent) {
		t.Helper()
		if _, err := p.Project(ctx, batch(evs, int64(n), int64(n+1))); err != nil {
			t.Fatal(err)
		}
		n++
	}
	project(ev(1, "SessionStart", "s-m", "", nil), ev(2, "PreToolUse", "s-m", "", nil),
		ev(3, "SubagentStart", "s-m", "a-m", nil), ev(10, "PostToolUse", "s-m", "a-m", nil))
	if res, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: at(30), OpenTool: at(30)}); err != nil || strings.Join(res.IDs, ",") != "a-m,s-m" {
		t.Fatalf("reap: %+v %v", res, err)
	}
	project(ev(5, "PostToolUse", "s-m", "", nil))
	if got := runStatuses(t, runs(t, app))["s-m"]; got.Status != "killed" || got.Ended == nil || !got.Ended.Equal(at(10)) {
		t.Errorf("late older main event revived a killed run: %+v", got)
	}
	if res, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: at(30), OpenTool: at(30)}); err != nil || len(res.IDs) != 0 {
		t.Errorf("flap: %+v %v", res, err)
	}
	project(ev(40, "PostToolUse", "s-m", "", nil))
	if got := runStatuses(t, runs(t, app))["s-m"]; got.Status != "running" || got.Ended != nil {
		t.Errorf("a newer main event must revive: %+v", got)
	}
}

// A run is not quiet while its transcript moves (API calls with no hook
// event: a long model turn) or while a tool call it opened is still open (a
// long foreground command, a permission prompt) and younger than the
// open-tool window. Passes at now+11m and now+61m with the default windows.
func TestReaperSparesUsageAndOpenToolCalls(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	p, rp := Projector{Pool: app}, Reaper{Pool: app}
	tool := func(id string) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.ToolUse = id }
	}
	evs := []domain.SpoolEvent{
		// a 30-minute foreground command: Pre, no Post yet
		ev(1, "SessionStart", "s-bash", "", nil), ev(2, "PreToolUse", "s-bash", "", tool("tu-bash")),
		// the same command in a subagent
		ev(3, "SessionStart", "s-sb", "", nil), ev(4, "SubagentStart", "s-sb", "a-bash", nil),
		ev(5, "PreToolUse", "s-sb", "a-bash", tool("tu-sub")),
		// a closed tool call shields nothing
		ev(6, "SessionStart", "s-closed", "", nil), ev(7, "PreToolUse", "s-closed", "", tool("tu-c")),
		ev(8, "PostToolUse", "s-closed", "", tool("tu-c")),
		// API calls only, after the last hook event
		ev(9, "SessionStart", "s-use", "", nil),
		ev(10, "SessionStart", "s-su", "", nil), ev(11, "SubagentStart", "s-su", "a-use", nil),
	}
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	mins := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Minute) }
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{
		{MessageID: "msg_main", Model: "claude-opus-x", Session: "s-use", TS: mins(5), Input: 1},
		{MessageID: "msg_sub", Model: "claude-opus-x", Session: "s-su", Agent: "a-use", TS: mins(5), Input: 1},
	}); err != nil {
		t.Fatal(err)
	}
	cut := func(now int) domain.ReapCutoffs {
		return domain.ReapCutoffs{Quiet: mins(now - 10), OpenTool: mins(now - 60)}
	}

	res, err := rp.Reap(ctx, cut(11))
	if err != nil || strings.Join(res.IDs, ",") != "s-closed,s-sb,s-su" || res.Inactive != 3 {
		t.Fatalf("pass at 11m: %+v %v", res, err)
	}
	res, err = rp.Reap(ctx, cut(16))
	if err != nil || strings.Join(res.IDs, ",") != "a-use,s-use" {
		t.Fatalf("pass at 16m: usage at 5m ages out: %+v %v", res, err)
	}
	res, err = rp.Reap(ctx, cut(59))
	if err != nil || len(res.IDs) != 0 {
		t.Fatalf("pass at 59m: open tool calls still shield: %+v %v", res, err)
	}
	res, err = rp.Reap(ctx, cut(61))
	if err != nil || strings.Join(res.IDs, ",") != "a-bash,s-bash" || res.Inactive != 2 {
		t.Fatalf("pass at 61m: %+v %v", res, err)
	}
}

// stale=1 lists the running runs the next pass would kill (an ended session
// included) and the runs killed recently, not every historical kill.
func TestStaleListsReapableAndRecentKills(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	evs := []domain.SpoolEvent{
		ev(1, "SessionStart", "s-orph", "", nil), ev(2, "SubagentStart", "s-orph", "a-o", nil),
		ev(3, "PreToolUse", "s-orph", "a-o", nil), ev(4, "SessionEnd", "s-orph", "", nil),
		ev(10, "SessionStart", "s-k1", "", nil), ev(11, "PreToolUse", "s-k1", "", nil),
		ev(50, "SessionStart", "s-k2", "", nil), ev(51, "PreToolUse", "s-k2", "", nil),
	}
	if _, err := (Projector{Pool: app}).Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	stale := func(c api.StaleCutoffs) string {
		t.Helper()
		got, err := (Reader{Pool: ro}).Runs(ctx, api.RunFilter{Stale: &c, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return ids(got)
	}
	if got := stale(api.StaleCutoffs{Quiet: at(0), OpenTool: at(0), KilledSince: at(0)}); got != "a-o" {
		t.Errorf("a running run whose session ended is stale: %q", got)
	}
	if res, err := (Reaper{Pool: app}).Reap(ctx, domain.ReapCutoffs{Quiet: at(100), OpenTool: at(100)}); err != nil || len(res.IDs) != 3 {
		t.Fatalf("reap: %+v %v", res, err)
	}
	if got := stale(api.StaleCutoffs{Quiet: at(100), OpenTool: at(100), KilledSince: at(30)}); got != "s-k2" {
		t.Errorf("only kills ended since KilledSince: %q", got)
	}
}
