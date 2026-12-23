package e2e

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
)

// --items gives the runs the brain holds without an item the one their
// transcripts name, and changes nothing else about any run.
func TestBackfillItems(t *testing.T) {
	ctx := context.Background()
	app, client, _ := backfillBrain(t)
	root := filepath.Join(t.TempDir(), "code")
	on, off := filepath.Join(root, "demo-app"), filepath.Join(root, "secret-lab")
	tree := func(item string) string { return filepath.Join(on, ".worktrees", "demo", item) }
	for _, d := range []string{off, tree("DEMO-1"), tree("DEMO-2"), tree("DEMO-3")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	transcripts := filepath.Join(t.TempDir(), "projects")
	line := func(cwd, ts, extra string) string {
		return `{"type":"user","cwd":"` + cwd + `","timestamp":"2026-12-01T` + ts + `Z"` + extra + `}`
	}
	main := func(session, cwd, source string) {
		writeFile(t, filepath.Join(transcripts, "p", session+".jsonl"),
			line(cwd, "10:00:00", `,"attachment":{"hookName":"SessionStart:`+source+`"}`), line(cwd, "10:09:00", ""))
	}
	sub := func(session, agent, cwd, desc string) {
		p := filepath.Join(transcripts, "p", session, "subagents", "agent-"+agent)
		writeFile(t, p+".jsonl", line(cwd, "10:01:00", ""), line(cwd, "10:02:00", ""))
		writeFile(t, p+".meta.json", `{"agentType":"backend-dev","finished":true,"description":"`+desc+`"}`)
	}
	main("s-orch", on, "startup")
	sub("s-orch", "described", tree("DEMO-2"), "Bob - Back - Opus | DEMO-1 run b")
	sub("s-orch", "placed", tree("DEMO-2"), "Explore the code")
	sub("s-orch", "nothing", on, "Explore the code")
	sub("s-orch", "held", on, "Ann - Back - Opus | DEMO-1")
	main("s-tree", tree("DEMO-3"), "startup")
	main("s-clear", tree("DEMO-3"), "clear")
	main("s-compact", tree("DEMO-3"), "compact")
	main("s-lead", tree("DEMO-3"), "startup") // opened in a worktree, then launched another item
	sub("s-lead", "led", on, "Ann - Back - Opus | DEMO-1")
	main("s-off", off, "startup")

	o := backfill.Options{Root: transcripts, Roots: []string{root}, Host: "mac-1", HostKind: "mac", Client: client,
		Policy: domain.Policy{Default: domain.TierStandard, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}}}
	if _, err := backfill.Backfill(ctx, o); err != nil {
		t.Fatal(err)
	}
	read := func(cols string) map[string]string {
		rows, err := app.Query(ctx, `SELECT id, concat_ws('/', `+cols+`) FROM agent_run`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, v string
			if err := rows.Scan(&id, &v); err != nil {
				t.Fatal(err)
			}
			out[id] = v
		}
		return out
	}
	// The item as /v1/runs says it, and the stored round.
	items := func() map[string]string {
		runs, err := postgres.Reader{Pool: app}.Runs(ctx, api.RunFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		out := read(`round`)
		for _, r := range runs {
			it := "-"
			if r.Item != nil {
				it = *r.Item
			}
			out[r.ID] = strings.TrimSuffix(it+"/"+out[r.ID], "/")
		}
		return out
	}
	const restCols = `status, status_at, status_event, started_at, last_seen, ended_at, model, agent_type, cwd, tool_calls`
	labels := map[string]string{"s-orch": "-", "described": "DEMO-1/run b", "placed": "DEMO-2", "nothing": "-",
		"s-tree": "DEMO-3", "s-clear": "-", "s-compact": "-", "s-lead": "-", "led": "DEMO-1"}
	labels["held"] = "DEMO-1"
	if got := items(); !maps.Equal(got, labels) {
		t.Errorf("a whole backfill:\n got %v\nwant %v", got, labels)
	}
	labels["held"] = "DEMO-9"
	// As the runs stored before the item was on the run: no label, but one
	// already placed by its weakest source.
	blank := func() {
		if _, err := app.Exec(ctx, `UPDATE agent_run SET item_ref = NULL, item_key = NULL, round = NULL`); err != nil {
			t.Fatal(err)
		}
		if _, err := app.Exec(ctx, `UPDATE agent_run SET item_ref = 'DEMO-9', item_key = '3 x' WHERE id = 'held'`); err != nil {
			t.Fatal(err)
		}
	}
	blank()
	sub("s-orch", "stranger", on, "Bob - Back - Opus | DEMO-1") // the brain has no such run
	// Its file now reads two hours older than the run the brain holds.
	writeFile(t, filepath.Join(transcripts, "p", "s-orch", "subagents", "agent-described.jsonl"),
		line(tree("DEMO-2"), "08:01:00", ""), line(tree("DEMO-2"), "08:02:00", ""))
	before, rest := items(), read(restCols)

	o.Items = true
	first := backfill.Labels{Description: 2, Worktree: 2, None: 4, Orchestrator: 1, Held: 1, Unlinked: 1, Unknown: 2}
	o.DryRun = true
	if st, err := backfill.Backfill(ctx, o); err != nil || st.Labels != first || st.Events != 4 || !maps.Equal(items(), before) {
		t.Fatalf("dry run: %+v, %v; want %+v and no write", st, err, first)
	}
	o.DryRun = false
	for _, pass := range []string{"first", "after a reset"} {
		st, err := backfill.Backfill(ctx, o)
		if err != nil || st.Labels != first || st.Accepted+st.Duplicate != 4 || st.Rejected != 0 || st.UsageRows != 0 {
			t.Errorf("%s: %+v, %v; want %+v", pass, st, err, first)
		}
		if got := items(); !maps.Equal(got, labels) {
			t.Errorf("%s:\n got %v\nwant %v", pass, got, labels)
		}
		again := backfill.Labels{None: 4, Orchestrator: 1, Held: 5, Unlinked: 5, Unknown: 2}
		if st, err := backfill.Backfill(ctx, o); err != nil || st.Labels != again || st.Events != 0 {
			t.Errorf("%s, re-run: %+v, %v; want %+v and nothing sent", pass, st, err, again)
		}
		if got := read(restCols); !maps.Equal(got, rest) {
			t.Errorf("%s: the rest of a run moved\n got %v\nwant %v", pass, got, rest)
		}
		blank()
	}
	var free int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM run_event WHERE description ~ 'Bob|Explore'`).Scan(&free); err != nil || free != 0 {
		t.Errorf("%d events carry a description's free text, %v", free, err)
	}
}
