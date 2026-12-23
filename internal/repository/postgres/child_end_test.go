package postgres

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
)

// told is the PostToolUse of a foreground Agent call that completed.
func told(i int, session, child string, mut func(*domain.SpoolEvent)) domain.SpoolEvent {
	return ev(i, "PostToolUse", session, "", std(func(e *domain.SpoolEvent) {
		e.Tool, e.Child, e.ChildDone = "Agent", child, true
		if mut != nil {
			mut(e)
		}
	}))
}

// each projects its events one batch at a time.
func each(t *testing.T, app *pgxpool.Pool, evs ...domain.SpoolEvent) (unknown int) {
	t.Helper()
	for _, e := range evs {
		res, err := Projector{Pool: app}.Project(context.Background(), batch([]domain.SpoolEvent{e}, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		unknown += res.UnknownEnds
	}
	return unknown
}

// state is all of a run that says whether and when it ended: its status, the
// second it holds from, the one it was last seen at and the one it ended at.
func state(t *testing.T, app *pgxpool.Pool, id string) string {
	t.Helper()
	var status string
	var at, seen time.Time
	var ended *time.Time
	if err := app.QueryRow(context.Background(), `SELECT status, status_at, last_seen, ended_at FROM agent_run WHERE id = $1`, id).
		Scan(&status, &at, &seen, &ended); err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	s := fmt.Sprintf("%s %d seen %d", status, int(at.Sub(t0).Seconds()), int(seen.Sub(t0).Seconds()))
	if ended != nil {
		s += fmt.Sprintf(" ended %d", int(ended.Sub(t0).Seconds()))
	}
	return s
}

// liveIDs is what the governor's file and the board are written from.
func liveIDs(t *testing.T, app *pgxpool.Pool) string {
	t.Helper()
	since := t0.Add(-time.Hour)
	runs, err := Reader{Pool: app}.Runs(context.Background(), api.RunFilter{LiveSince: &since, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range runs {
		if r.Kind == "subagent" {
			ids = append(ids, r.ID)
		}
	}
	return strings.Join(ids, " ")
}

func orders(evs []domain.SpoolEvent) (all [][]domain.SpoolEvent) {
	if len(evs) < 2 {
		return [][]domain.SpoolEvent{evs}
	}
	for i := range evs {
		rest := append(append([]domain.SpoolEvent{}, evs[:i]...), evs[i+1:]...)
		for _, o := range orders(rest) {
			all = append(all, append([]domain.SpoolEvent{evs[i]}, o...))
		}
	}
	return all
}

// Whatever order its events arrive in, and however often, a child ends the
// same way: the latest of them says whether it works.
func TestChildEndInAnyOrder(t *testing.T) {
	app, _ := appDB(t)
	tool := func(i int) domain.SpoolEvent { return ev(i, "PostToolUse", "s", "a", std(nil)) }
	stop := func(i int) domain.SpoolEvent { return ev(i, "SubagentStop", "s", "a", std(nil)) }
	fail := func(i int, kind string) domain.SpoolEvent {
		return ev(i, "StopFailure", "s", "a", std(func(e *domain.SpoolEvent) { e.ErrorKind = kind }))
	}
	run := 0
	for _, c := range []struct {
		name, want string
		evs        []domain.SpoolEvent
	}{
		{"no stop came", "done 18 seen 18 ended 18", []domain.SpoolEvent{tool(17), told(18, "s", "a", nil)}},
		{"a stop before it", "done 19 seen 19 ended 19", []domain.SpoolEvent{tool(17), stop(18), told(19, "s", "a", nil)}},
		{"a stop after it", "done 20 seen 20 ended 20", []domain.SpoolEvent{tool(17), told(19, "s", "a", nil), stop(20)}},
		{"it goes on", "running 30 seen 30", []domain.SpoolEvent{stop(18), told(19, "s", "a", nil), tool(30)}},
		{"it goes on, and ends", "done 40 seen 40 ended 40", []domain.SpoolEvent{told(19, "s", "a", nil), tool(30), stop(40)}},
		// Its caller hears "completed" of a child the API stopped, too.
		{"it hit the limit", "limit_hit 19 seen 19 ended 19", []domain.SpoolEvent{tool(17), fail(18, "rate_limit"), told(19, "s", "a", nil)}},
		{"it failed", "failed 19 seen 19 ended 19", []domain.SpoolEvent{tool(17), fail(18, "server_error"), told(19, "s", "a", nil)}},
		{"it failed after a stop", "failed 19 seen 19 ended 19", []domain.SpoolEvent{stop(17), fail(18, "server_error"), told(19, "s", "a", nil)}},
		{"it failed and went on", "done 19 seen 19 ended 19", []domain.SpoolEvent{fail(17, "rate_limit"), tool(18), told(19, "s", "a", nil)}},
		{"it failed later", "limit_hit 20 seen 20", []domain.SpoolEvent{tool(17), told(19, "s", "a", nil), fail(20, "rate_limit")}},
		{"it hit the limit, and was woken", "running 30 seen 30", []domain.SpoolEvent{fail(18, "rate_limit"), told(19, "s", "a", nil), tool(30)}},
	} {
		for _, order := range orders(c.evs) {
			run++
			id := fmt.Sprintf("a%d", run)
			evs := []domain.SpoolEvent{ev(1, "SubagentStart", "s", "a", std(nil))}
			var names []string
			for _, e := range order {
				evs, names = append(evs, e), append(names, e.Hook)
			}
			for i := range evs { // each order has a child and event ids of its own
				if e := &evs[i]; e.Agent != "" {
					e.Agent = id
				} else {
					e.Child = id
				}
				evs[i].ID = fmt.Sprintf("%032x", run*1000+int(evs[i].TS.Sub(t0).Seconds()))
			}
			for _, times := range []string{"once", "twice"} {
				if n := each(t, app, evs...); n != 0 {
					t.Errorf("%s: its own child is unknown", c.name)
				}
				got, live := state(t, app, id), strings.Contains(" "+liveIDs(t, app)+" ", " "+id+" ")
				if got != c.want || live != strings.HasPrefix(c.want, "running") {
					t.Errorf("%s, %v %s: %s, live %v; want %s", c.name, names, times, got, live, c.want)
				}
			}
		}
	}
}

// A child seen after its caller's word is not made older by it. No event
// leaves such a row, for the later one decides the status too: it is written.
func TestChildEndKeepsTheLastSeen(t *testing.T) {
	app, su := appDB(t)
	each(t, app, ev(1, "SubagentStart", "s", "a", std(nil)))
	if _, err := su.Exec(context.Background(), `UPDATE agent_run SET last_seen = $1 WHERE id = 'a'`, at(50)); err != nil {
		t.Fatal(err)
	}
	each(t, app, told(19, "s", "a", nil))
	if got, want := state(t, app, "a"), "done 19 seen 50 ended 19"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// The end closes a run of its own session and project alone, never makes
// one, and what it could not name is counted once.
func TestChildEndOfNoRunIsCounted(t *testing.T) {
	app, _ := appDB(t)
	in := func(slug string) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Project, e.Tier = slug, domain.TierStandard }
	}
	each(t, app,
		ev(1, "SubagentStart", "s", "a", in("demo-app")), ev(2, "SubagentStart", "s", "b", in("other-app")),
		ev(3, "SubagentStart", "s2", "c", in("demo-app")),
		// d is only what its launch said of it: no event of its own came yet.
		spawn(4, "d", "x | DEMO-1"))
	runs := func() (n int) {
		if err := app.QueryRow(context.Background(), `SELECT count(*) FROM agent_run`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	each(t, app, ev(5, "PostToolUse", "orch", "", std(nil)), ev(6, "PostToolUse", "s", "", std(nil)))
	before, live := runs(), liveIDs(t, app)
	for i, e := range []domain.SpoolEvent{
		told(10, "s", "b", nil),      // another project
		told(11, "s", "c", nil),      // another session
		told(12, "s", "nobody", nil), // no run
		told(13, "s", "nobody", func(e *domain.SpoolEvent) { e.Desc = "x | DEMO-2" }), // nor with an item
		told(14, "s", "s", nil),    // a main run
		told(15, "orch", "d", nil), // a launch alone
	} {
		if n := each(t, app, e); n != 1 {
			t.Errorf("%d: unknown ends %d, want 1", i, n)
		}
		if n := each(t, app, e); n != 0 {
			t.Errorf("%d again: unknown ends %d, want 0", i, n)
		}
	}
	if n, l := runs(), liveIDs(t, app); n != before || l != live {
		t.Errorf("%d runs, live %q; want %d, %q", n, l, before, live)
	}
	// The anchor: the same words for a run that is there. A run the reaper
	// killed first reads as what it was.
	if _, err := (Reaper{Pool: app}).Reap(context.Background(), domain.ReapCutoffs{Quiet: at(2), OpenTool: at(2)}); err != nil {
		t.Fatal(err)
	}
	if got := state(t, app, "a"); got != "killed 1 seen 1 ended 1" {
		t.Fatalf("anchor: %s", got)
	}
	if n := each(t, app, told(16, "s", "a", nil)); n != 0 || state(t, app, "a") != "done 16 seen 16 ended 16" {
		t.Errorf("unknown %d, %s", n, state(t, app, "a"))
	}
}

// The recorded payloads, through the hook and the ingest: a call in the
// background leaves its child live, one that waited ends it with no stop.
func TestRecordedAgentCallsEndTheirChild(t *testing.T) {
	app, _ := appDB(t)
	dir := t.TempDir()
	sec := 0
	send := func(file string, edit ...string) {
		t.Helper()
		b, err := os.ReadFile("../../edge/testdata/hooks/real/" + file)
		if err != nil {
			t.Fatal(err)
		}
		sec++
		o := edge.Options{SpoolDir: filepath.Join(dir, fmt.Sprint(sec)), Roots: []string{"/Users/u/www"}, Host: "mac-1",
			Policy: domain.Policy{Default: domain.TierTelemetry}, Start: time.Now(), Now: func() time.Time { return at(sec) }}
		if _, err := edge.RunHook(strings.NewReader(strings.NewReplacer(edit...).Replace(string(b))), o); err != nil {
			t.Fatal(err)
		}
		files, _ := filepath.Glob(filepath.Join(o.SpoolDir, "*"))
		if len(files) != 1 {
			t.Fatalf("%s: spool files %v", file, files)
		}
		line, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		svc := ingest.Service{P: Projector{Pool: app}, Now: func() time.Time { return t0 }}
		res, err := svc.Ingest(context.Background(), api.IngestRequest{Host: "mac-1", HostKind: "mac", File: fmt.Sprintf("2026-12-%02d.jsonl", sec),
			End: int64(len(line)), Lines: []string{strings.TrimSpace(string(line))}})
		if err != nil || res.Accepted != 1 || res.UnknownEnds != 0 {
			t.Fatalf("%s: %+v, %v", file, res, err)
		}
	}
	const waited, background = "a671e70fa18dfe20e", "a6a28d0ef66e7e1a7"
	send("SubagentStart.json")
	send("PostToolUse.Agent.async.json")
	send("PostToolUse.SubagentHandback.json")
	if got := liveIDs(t, app); !strings.Contains(got, waited) || !strings.Contains(got, background) {
		t.Fatalf("anchor: live %q, want both", got)
	}
	send("PostToolUse.Agent.completed.json")
	if got := liveIDs(t, app); got != background {
		t.Errorf("live %q, want the one in the background", got)
	}
	send("PostToolUse.SubagentHandback.json", "toolu_01PopxEaEAGvxArux7w7RsdH", "toolu_later")
	if got := liveIDs(t, app); !strings.Contains(got, waited) {
		t.Errorf("live %q: a message woke it", got)
	}
	send("SubagentStop.foreground.json")
	if got := liveIDs(t, app); got != background {
		t.Errorf("live %q after its stop", got)
	}
}
