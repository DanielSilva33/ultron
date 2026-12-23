package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
)

// backfilled is e under the id a backfill gives it.
func backfilled(t *testing.T, e domain.SpoolEvent) domain.SpoolEvent {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range map[string]string{"session_id": e.Session, "agent_id": e.Agent, "hook_event_name": e.Hook} {
		if v != "" {
			raw[k], _ = json.Marshal(v)
		}
	}
	line, ok, err := edge.Synthesize(raw, "/Users/alice/code/demo-app", e.TS, e.Hook,
		edge.Options{Roots: []string{"/Users/alice/code"}, Policy: domain.Policy{Default: domain.TierStandard}, Host: "mac-1"})
	var syn struct{ ID, Event, Session, Agent string }
	if err != nil || !ok || json.Unmarshal(line, &syn) != nil || syn.Event != e.Hook || syn.Session != e.Session || syn.Agent != e.Agent {
		t.Fatalf("synthesized %s, %v, %v", line, ok, err)
	}
	e.ID = syn.ID
	return e
}

// The stored start of a is a backfill's; only the hook's own start is
// evidence, told apart by the id edge.Synthesize gives.
func TestRunStartsAndMoves(t *testing.T) {
	ctx := context.Background()
	app, admin := appDB(t)
	filled := func(i int, hook, session, agent string) domain.SpoolEvent {
		return backfilled(t, ev(i, hook, session, agent, nil))
	}
	evs := []domain.SpoolEvent{
		ev(1, "SessionStart", "orch", "", nil), filled(-3600, "SubagentStart", "orch", "a"),
		ev(60, "SubagentStart", "orch", "a", nil), ev(90, "SubagentStart", "orch", "a", nil),
		ev(70, "PostToolUse", "orch", "b", nil),
		// c copied the line a did; d and its backfilled end are its own.
		filled(-3600, "SubagentStart", "orch", "c"), ev(65, "PostToolUse", "orch", "c", nil),
		filled(-1800, "SubagentStart", "orch", "d"), filled(-1700, "SubagentStop", "orch", "d"),
		// e copied the first line of its session, f began with another session.
		filled(-7200, "SessionStart", "old", ""), filled(-7200, "SubagentStart", "old", "e"),
		filled(-3600, "SubagentStart", "old", "f"),
	}
	p := Projector{Pool: app}
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO api_usage (message_id, host_id, session_id, agent_id, model, ts, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens)
		VALUES ('m1', 'mac-1', 'orch', 'b', 'x', $1, 1, 1, 0, 0), ('m2', 'mac-1', 'orch', 'b', 'x', $2, 1, 1, 0, 0), ('m3', 'mac-1', 'orch', NULL, 'x', $1, 1, 1, 0, 0)`,
		t0.Add(75*time.Second), t0.Add(95*time.Second)); err != nil {
		t.Fatal(err)
	}
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	stored := func() map[string]domain.RunStart {
		t.Helper()
		rs, err := Reader{Pool: app}.RunStarts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]domain.RunStart{}
		for _, r := range rs {
			out[r.Run] = r
		}
		return out
	}
	got := stored()
	a, b := got["a"], got["b"]
	if len(got) != 6 || !a.Stored.Equal(at(-3600)) || a.LiveStart == nil || !a.LiveStart.Equal(at(60)) || a.FirstCall != nil {
		t.Errorf("a: %+v of %d runs", a, len(got))
	}
	if !b.Stored.Equal(at(70)) || b.LiveStart != nil || b.FirstCall == nil || !b.FirstCall.Equal(at(75)) {
		t.Errorf("b: %+v", b)
	}
	for run, want := range map[string]struct {
		first     *time.Time
		inherited bool
	}{"a": {a.LiveStart, true}, "b": {&b.Stored, false}, "c": {ptr(at(65)), true}, "d": {nil, false}, "e": {nil, true}, "f": {nil, false}} {
		r := got[run]
		if r.Inherited != want.inherited || (r.FirstEvent == nil) != (want.first == nil) || want.first != nil && !r.FirstEvent.Equal(*want.first) {
			t.Errorf("%s: %+v, want %+v", run, r, want)
		}
	}
	n, err := p.MoveStarts(ctx, []domain.StartMove{
		{Run: "a", From: at(-3600), To: at(60)}, {Run: "b", From: at(71), To: at(75)}, // b moved since
		{Run: "orch", From: at(-3600), To: at(60)}, {Run: "ghost", From: at(1), To: at(2)}, // a main run; none
	})
	if err != nil || n != 1 {
		t.Errorf("moved %d, %v; want a only", n, err)
	}
	var main time.Time
	if err := app.QueryRow(ctx, `SELECT started_at FROM agent_run WHERE id = 'orch'`).Scan(&main); err != nil || !main.Equal(at(-3600)) {
		t.Errorf("the main run moved to %s, %v", main, err)
	}
	if got := stored(); !got["a"].Stored.Equal(at(60)) || !got["b"].Stored.Equal(at(70)) {
		t.Errorf("after: %+v", got)
	}
}

// Only an agent's backfilled start can be older than all its session did.
func TestPredated(t *testing.T) {
	ctx := context.Background()
	app, _ := appDB(t)
	in := func(project string, e domain.SpoolEvent) domain.SpoolEvent { e.Project = project; return e }
	filled := func(i int, hook, session, agent, project string) domain.SpoolEvent {
		return in(project, backfilled(t, ev(i, hook, session, agent, nil)))
	}
	p := Projector{Pool: app}
	project := func(evs ...domain.SpoolEvent) {
		t.Helper()
		if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(name string, w domain.Predated) {
		t.Helper()
		if got, err := (Reader{Pool: app}).Predated(ctx, 5*time.Second); err != nil || got != w {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, w)
		}
	}
	project(
		// Older than the hooks, dated by its own transcript.
		filled(-9000, "SessionStart", "old", "", "p-old"), in("p-old", ev(1, "PostToolUse", "old", "", nil)),
		filled(-8000, "SubagentStart", "old", "x", "p-old"),
		// Its start was lost; its agent's own start is its first event.
		in("p-live", ev(2, "SubagentStart", "live", "y", nil)), in("p-live", ev(3, "Stop", "live", "", nil)),
		// No event of its own: nothing to judge by, its backfilled end is none.
		filled(-7000, "SubagentStart", "agents", "z", "p-agents"), filled(-6000, domain.BackfillEndHook, "agents", "", "p-agents"),
		// Off by the slack.
		in("p-near", ev(100, "SessionStart", "near", "", nil)), filled(95, "SubagentStart", "near", "n", "p-near"))
	want("right", domain.Predated{})
	project(filled(94, "SubagentStart", "near", "m", "p-near"))
	want("a session, its main run and its project", domain.Predated{Sessions: 1, MainRuns: 1, Projects: 1})
	project(filled(-9100, "SubagentStart", "old", "w", "p-live"))
	want("an agent in another project", domain.Predated{Sessions: 2, MainRuns: 2, Projects: 2})
}
