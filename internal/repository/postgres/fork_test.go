package postgres

import (
	"context"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func forkStop(i int, session, agent string) domain.SpoolEvent {
	return ev(i, "SubagentStop", session, agent, func(e *domain.SpoolEvent) { e.AgentType = "" })
}

// A SubagentStop with an empty agent_type (the compaction summariser) is a
// fork stop: no agent_run of its own, one fork_stop event on the main run,
// and the main run unchanged whatever its state, its open calls included.
func TestProjectorForkStopTouchesNoRun(t *testing.T) {
	app, _ := appDB(t)
	p, rp := Projector{Pool: app}, Reaper{Pool: app}
	ctx := context.Background()
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{
		ev(1, "SessionStart", "s-run", "", nil), ev(2, "PreToolUse", "s-run", "", bash("x1")),
		ev(3, "SessionStart", "s-idle", "", nil), ev(4, "Stop", "s-idle", "", nil),
		ev(5, "SessionStart", "s-kill", "", nil),
		ev(6, "SessionStart", "s-end", "", nil), ev(7, "SessionEnd", "s-end", "", nil),
	}, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: at(9), OpenTool: at(0)}); err != nil {
		t.Fatal(err)
	}
	sessions := []string{"s-run", "s-idle", "s-kill", "s-end"}
	snap := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, s := range sessions {
			var row string
			if err := app.QueryRow(ctx, `SELECT string_agg(r::text, ' | ' ORDER BY r.id) FROM agent_run r WHERE r.session_id = $1`, s).Scan(&row); err != nil {
				t.Fatal(err)
			}
			out[s] = row
		}
		return out
	}
	before := snap()
	forks := []domain.SpoolEvent{
		forkStop(20, "s-run", "f-run"), forkStop(21, "s-idle", "f-idle"),
		forkStop(22, "s-kill", "f-kill"), forkStop(23, "s-end", "f-end"),
		forkStop(24, "s-new", "f-new"),
	}
	for i := range 2 { // the second pass is a replay
		res, err := p.Project(ctx, batch(forks, int64(1+i), int64(2+i)))
		if err != nil {
			t.Fatal(err)
		}
		if want := [2]int{len(forks) * (1 - i), len(forks) * i}; [2]int{res.Accepted, res.Duplicate} != want {
			t.Errorf("pass %d: %+v, want accepted/duplicate %v", i, res, want)
		}
	}
	after := snap()
	for _, s := range sessions {
		if before[s] != after[s] {
			t.Errorf("%s main run moved:\n before %s\n after  %s", s, before[s], after[s])
		}
	}
	var killed string
	if err := app.QueryRow(ctx, `SELECT status FROM agent_run WHERE id = 's-kill'`).Scan(&killed); err != nil || killed != "killed" {
		t.Errorf("s-kill status = %q %v, want killed", killed, err)
	}
	if ids, n := deniedOf(t, app, "s-run"); len(ids) != 0 || n != 0 {
		t.Errorf("fork stop denied the open call: %v %d", ids, n)
	}

	var subRuns int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM agent_run WHERE kind = 'subagent' OR id LIKE 'f-%'`).Scan(&subRuns); err != nil || subRuns != 0 {
		t.Errorf("fork stops created %d agent_run rows (%v)", subRuns, err)
	}
	rows, err := app.Query(ctx, `SELECT run_id, subagent, hook FROM run_event WHERE type = 'fork_stop' ORDER BY run_id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var run, sub, hook string
		if err := rows.Scan(&run, &sub, &hook); err != nil {
			t.Fatal(err)
		}
		got = append(got, run+"/"+sub+"/"+hook)
	}
	rows.Close()
	want := []string{"s-end/f-end/SubagentStop", "s-idle/f-idle/SubagentStop", "s-kill/f-kill/SubagentStop",
		"s-new/f-new/SubagentStop", "s-run/f-run/SubagentStop"}
	if len(got) != len(want) {
		t.Fatalf("fork_stop events: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("fork_stop events: %v, want %v", got, want)
			break
		}
	}

	// A fork stop ahead of every main event leaves a placeholder main run
	// that the first real event overrides.
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(25, "Stop", "s-new", "", nil)}, 3, 4)); err != nil {
		t.Fatal(err)
	}
	var kind, status string
	if err := app.QueryRow(ctx, `SELECT kind, status FROM agent_run WHERE id = 's-new'`).Scan(&kind, &status); err != nil || kind != "main" || status != "idle" {
		t.Errorf("s-new = %s %s %v, want main idle", kind, status, err)
	}
}
