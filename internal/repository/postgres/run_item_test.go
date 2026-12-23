package postgres

import (
	"context"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
)

func std(mut func(*domain.SpoolEvent)) func(*domain.SpoolEvent) {
	return func(e *domain.SpoolEvent) {
		e.Project, e.Tier = "demo-app", domain.TierStandard
		if mut != nil {
			mut(e)
		}
	}
}

func spawn(i int, child, desc string) domain.SpoolEvent {
	return ev(i, "PostToolUse", "orch", "", std(func(e *domain.SpoolEvent) {
		e.Tool, e.Child, e.Desc, e.Subagent = "Agent", child, desc, "backend-dev"
	}))
}

// nightEvents is one orchestrator session that runs three items; its shell
// later sits in one of their worktrees.
func nightEvents() []domain.SpoolEvent {
	in := func(item string) func(*domain.SpoolEvent) {
		return std(func(e *domain.SpoolEvent) { e.Cwd, e.Item = ".worktrees/demo/"+item, item })
	}
	cd := func(dir string) func(*domain.SpoolEvent) {
		return std(func(e *domain.SpoolEvent) { e.Tool, e.Target = "Bash", dir })
	}
	return []domain.SpoolEvent{
		ev(1, "SessionStart", "orch", "", std(func(e *domain.SpoolEvent) { e.Source = "startup" })),
		// a: the description beats the cwd inherited from the shell.
		ev(2, "SubagentStart", "orch", "a", in("DEMO-9")),
		spawn(3, "a", "Bob - Back - Opus | DEMO-1 run b"),
		spawn(4, "b", "Ann - Review - Opus | DEMO-2"),
		ev(5, "SubagentStart", "orch", "b", std(nil)),
		ev(6, "PostToolUse", "orch", "b", cd(".worktrees/demo/DEMO-9/web")),
		// c: no item in the description: its worktree, over an earlier cd.
		spawn(7, "c", "Explore | the code"),
		ev(8, "PostToolUse", "orch", "c", cd(".worktrees/demo/DEMO-9")),
		ev(9, "PreToolUse", "orch", "c", in("DEMO-3")),
		// d: only its first cd places it; e: nothing does.
		ev(10, "PostToolUse", "orch", "d", cd(".worktrees/demo/DEMO-3")),
		ev(11, "PostToolUse", "orch", "d", cd(".worktrees/demo/DEMO-9")),
		ev(12, "PostToolUse", "orch", "e", std(func(e *domain.SpoolEvent) { e.Tool, e.Desc = "Agent", "x | DEMO-9" })),
		ev(13, "SessionStart", "orch", "", std(func(e *domain.SpoolEvent) {
			e.Source, e.Cwd, e.Item = "compact", ".worktrees/demo/DEMO-1", "DEMO-1"
		})),
		ev(14, "PostToolUse", "orch", "", in("DEMO-1")),
		ev(15, "SubagentStop", "orch", "b", std(nil)),
	}
}

func runItems(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, concat_ws('/', coalesce(item_ref, '-'), coalesce(item_id, '-'), round) FROM agent_run`)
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

// seedItem stores a proposed item, by the writer that links the runs.
func seedItem(t *testing.T, app *pgxpool.Pool, id string) {
	t.Helper()
	err := Item{Pool: app}.Write(context.Background(), func(tx domain.ItemTx) error {
		_, err := tx.Apply(context.Background(), domain.ItemEvent{ItemID: id, Op: domain.OpPropose, By: "agent", Channel: "cli", At: t0,
			Data: domain.ItemData{Kind: domain.ItemTask, Project: "demo-app", Title: strp(id)}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func strp(s string) *string { return &s }

func TestRunItemPrecedence(t *testing.T) {
	app, su := appDB(t)
	ctx := context.Background()
	seedItem(t, app, "DEMO-1")
	p := Projector{Pool: app}
	want := map[string]string{"orch": "-/-", "a": "DEMO-1/DEMO-1/run b", "b": "DEMO-2/-", "c": "DEMO-3/-", "d": "DEMO-3/-", "e": "-/-"}
	check := func(when string) {
		t.Helper()
		if got := runItems(t, app); !maps.Equal(got, want) {
			t.Fatalf("%s:\n got %v\nwant %v", when, got, want)
		}
	}
	identity := func() string {
		t.Helper()
		var s string
		if err := app.QueryRow(ctx, `SELECT string_agg(concat_ws('/', id, project_slug, kind, coalesce(agent_type, '-'), status), ' ' ORDER BY id)
			FROM agent_run`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	evs := nightEvents()
	for i := range 12 { // arrival order, then shuffles, each from no row at all
		if _, err := su.Exec(ctx, `DELETE FROM run_event; DELETE FROM agent_run; DELETE FROM session; DELETE FROM project`); err != nil {
			t.Fatal(err)
		}
		shuffled := slices.Clone(evs)
		if i > 0 {
			rand.New(rand.NewSource(int64(i))).Shuffle(len(evs), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		}
		for _, e := range shuffled {
			if _, err := p.Project(ctx, batch([]domain.SpoolEvent{e}, 0, 1)); err != nil {
				t.Fatal(err)
			}
		}
		check(fmt.Sprint("order ", i))
		if got, want := identity(), "a/demo-app/subagent/backend-dev/running b/demo-app/subagent/backend-dev/done"+
			" c/demo-app/subagent/backend-dev/running d/demo-app/subagent/backend-dev/running"+
			" e/demo-app/subagent/backend-dev/running orch/demo-app/main/-/running"; got != want {
			t.Fatalf("order %d:\n got %s\nwant %s", i, got, want)
		}
	}
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	check("replay")
	seedItem(t, app, "DEMO-3")
	want["c"], want["d"] = "DEMO-3/DEMO-3", "DEMO-3/DEMO-3"
	check("an item created after its runs")
}

// An item created while its run's last event sits in an open transaction:
// neither side sees the other, and the next reaper tick links them.
func TestReaperLinksTheRunThatRacedItsItem(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(1, "SessionStart", "orch", "", std(nil))}, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		b, counts := &pgx.Batch{}, []*int(nil)
		queueEvent(b, "mac-1", spawn(2, "a", "x | DEMO-1"), &counts, map[string]bool{})
		queueEvent(b, "mac-1", spawn(3, "b", "x | DEMO-2"), &counts, map[string]bool{})
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err
		}
		seedItem(t, app, "DEMO-1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unlinked := func() (out []string) {
		runs, err := Reader{Pool: app}.Runs(ctx, api.RunFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range runs {
			if r.ItemUnlinked {
				out = append(out, r.ID)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := unlinked(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("unlinked before the tick: %v, want both", got)
	}
	for _, want := range [][]string{{"a"}, {}} {
		res, err := Reaper{Pool: app}.Reap(ctx, domain.ReapCutoffs{})
		if err != nil || !slices.Equal(res.Linked, want) || len(res.IDs) != 0 {
			t.Errorf("tick: %+v, %v; want %v linked", res, err, want)
		}
	}
	if got := unlinked(); !slices.Equal(got, []string{"b"}) {
		t.Errorf("unlinked after the tick: %v, want b, whose item has no row", got)
	}
}

// A session opened in a worktree works on that item, until it launches an
// agent for another one, whichever event arrives first.
func TestMainRunItem(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	start := ev(1, "SessionStart", "orch", "", std(func(e *domain.SpoolEvent) {
		e.Source, e.Cwd, e.Item = "startup", ".worktrees/demo/DEMO-1", "DEMO-1"
	}))
	// What /v1/runs says of the main run, by session and by a search for q.
	mainItem := func(q string) string {
		t.Helper()
		out := "-"
		for _, f := range []api.RunFilter{{Session: "orch", Limit: 50}, {Q: q, Limit: 50}} {
			runs, err := Reader{Pool: app}.Runs(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			found := "-"
			for _, r := range runs {
				if r.ID == "orch" && r.Item != nil {
					found = *r.Item
				}
				if r.ID == "orch" && r.Item == nil && f.Q != "" {
					t.Errorf("a search for %s finds the orchestrator", q)
				}
			}
			if f.Q != "" && found != out {
				t.Errorf("by session %s, by search %s", out, found)
			}
			out = found
		}
		return out
	}
	// Its start was never captured: the first one seen is a compaction's.
	compact := start
	compact.Source = "compact"
	// A /clear starts a session wherever the shell sits.
	cleared := start
	cleared.Source = "clear"
	for _, c := range []struct {
		name, main string
		evs        []domain.SpoolEvent
	}{
		{"alone", "DEMO-1", []domain.SpoolEvent{start}},
		{"compaction only", "-", []domain.SpoolEvent{compact}},
		{"cleared", "-", []domain.SpoolEvent{cleared}},
		{"same item", "DEMO-1", []domain.SpoolEvent{start, spawn(2, "a", "x | DEMO-1 review")}},
		{"other item", "-", []domain.SpoolEvent{start, spawn(3, "b", "x | DEMO-2")}},
		{"start last", "-", []domain.SpoolEvent{spawn(3, "b", "x | DEMO-2"), start}},
		{"one agent named twice", "DEMO-1", []domain.SpoolEvent{start, spawn(2, "a", "x | DEMO-1"), spawn(3, "a", "x | DEMO-2")}},
		{"named twice, the later first", "DEMO-1", []domain.SpoolEvent{start, spawn(3, "a", "x | DEMO-2"), spawn(2, "a", "x | DEMO-1")}},
	} {
		if _, err := app.Exec(ctx, `UPDATE agent_run SET item_ref = NULL, item_id = NULL, item_key = NULL`); err != nil {
			t.Fatal(err)
		}
		for _, e := range c.evs {
			if _, err := p.Project(ctx, batch([]domain.SpoolEvent{e}, 0, 1)); err != nil {
				t.Fatal(err)
			}
		}
		if got := mainItem("DEMO-1"); got != c.main {
			t.Errorf("%s: main %s, want %s", c.name, got, c.main)
		}
	}
}

func TestDowngradePurgesRunItem(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	evs := append(nightEvents(), ev(30, "Stop", "orch", "", func(e *domain.SpoolEvent) {
		e.Project, e.Tier = "demo-app", domain.TierTelemetry
	}))
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	var runs, kept int
	if err := app.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE item_ref IS NOT NULL OR item_key IS NOT NULL OR round IS NOT NULL)
		FROM agent_run`).Scan(&runs, &kept); err != nil || runs != 6 || kept != 0 {
		t.Errorf("runs=%d with an item=%d err=%v, want 6 and 0", runs, kept, err)
	}
}

// K/19 section 7 row 4: one session that ran three items gives three sums,
// each the sum of its runs as /v1/runs reads them. A main run opened in the
// item's worktree counts its own calls; the orchestrator's go to no item.
func TestItemBoardSumsItsRuns(t *testing.T) {
	svc, app, _ := itemDB(t)
	ctx := context.Background()
	for _, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4"} {
		seedItem(t, app, id)
	}
	evs := append(nightEvents(),
		ev(20, "SessionStart", "solo", "", std(func(e *domain.SpoolEvent) { e.Source, e.Cwd, e.Item = "startup", ".worktrees/demo/DEMO-1", "DEMO-1" })),
		ev(21, "SubagentStart", "solo", "f", std(nil)),
		ev(22, "SessionStart", "lead", "", std(func(e *domain.SpoolEvent) { e.Source, e.Cwd, e.Item = "startup", ".worktrees/demo/DEMO-1", "DEMO-1" })),
		ev(23, "PostToolUse", "lead", "", std(func(e *domain.SpoolEvent) { e.Tool, e.Child, e.Desc = "Agent", "g", "x | DEMO-4" })))
	p := Projector{Pool: app}
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	use := func(msg, session, agent string, n int64) domain.UsageRow {
		return domain.UsageRow{MessageID: msg, Model: "opus", Session: session, Agent: agent, TS: t0, Input: n, Output: 2 * n, CacheCreation: 3 * n, CacheRead: 4 * n}
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{
		use("m1", "orch", "", 1_000_000), use("m2", "orch", "a", 1), use("m3", "orch", "a", 10), use("m4", "orch", "b", 100),
		use("m5", "orch", "c", 1000), use("m6", "orch", "d", 10_000), use("m7", "solo", "", 100_000), use("m8", "solo", "f", 10_000_000),
		use("m9", "lead", "", 100_000_000),
	}); err != nil {
		t.Fatal(err)
	}
	runs, err := Reader{Pool: app}.Runs(ctx, api.RunFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	sums := map[string]int64{}
	for _, r := range runs {
		if r.Item != nil {
			sums[*r.Item] += r.Tokens.Total()
		}
	}
	type row struct {
		agent, run string
		tokens     int64
	}
	got, want := map[string]row{}, map[string]row{
		"DEMO-1": {"main", "solo", 1_000_110}, "DEMO-2": {"backend-dev", "b", 1000}, "DEMO-3": {"backend-dev", "d", 110_000}, "DEMO-4": {"subagent", "g", 0},
	}
	page, err := svc.Board(ctx, domain.ItemFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range page.Items {
		got[v.ID] = row{v.Agent, v.RunID, v.Tokens}
		if v.Tokens != sums[v.ID] {
			t.Errorf("%s: board %d tokens, its runs %d", v.ID, v.Tokens, sums[v.ID])
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("board:\n got %+v\nwant %+v", got, want)
	}
	if v, err := svc.View(ctx, "DEMO-1"); err != nil || v.Tokens != want["DEMO-1"].tokens {
		t.Errorf("one item: %d tokens, %v", v.Tokens, err)
	}
}

// A child works in its own cwd's project, not its launcher's, whichever
// event comes first; below standard it keeps no label.
func TestSpawnedRunTakesItsOwnProject(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	n := 0
	for _, c := range []struct {
		name                string
		launcher, childTier domain.Tier
		want                string
	}{
		{"standard", domain.TierStandard, domain.TierStandard, "lib/DEMO-1/run b"},
		{"telemetry child", domain.TierStandard, domain.TierTelemetry, "lib/-"},
		{"telemetry launcher", domain.TierTelemetry, domain.TierStandard, "lib/-"},
	} {
		for _, order := range [][]int{{0, 1, 2}, {1, 0, 2}, {1, 2, 0}} {
			if _, err := app.Exec(ctx, `UPDATE project SET tier = 'telemetry'`); err != nil {
				t.Fatal(err)
			}
			n++
			s, a := fmt.Sprint("s", n), fmt.Sprint("a", n)
			in := func(slug string, tier domain.Tier) func(*domain.SpoolEvent) {
				return func(e *domain.SpoolEvent) { e.Project, e.Tier = slug, tier }
			}
			call := ev(10*n+1, "PostToolUse", s, "", in("demo-app", c.launcher))
			call.Tool, call.Child, call.Desc = "Agent", a, "x | DEMO-1 run b"
			evs := []domain.SpoolEvent{call,
				ev(10*n+2, "SubagentStart", s, a, in("lib", c.childTier)), ev(10*n+3, "SubagentStop", s, a, in("lib", c.childTier))}
			for _, i := range order {
				if _, err := p.Project(ctx, batch(evs[i:i+1], 0, 1)); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			if err := app.QueryRow(ctx, `SELECT concat_ws('/', project_slug, coalesce(item_ref, '-'), round) FROM agent_run WHERE id = $1`, a).Scan(&got); err != nil || got != c.want {
				t.Errorf("%s, order %v: %s, %v; want %s", c.name, order, got, err, c.want)
			}
		}
	}
}

// The child an Agent call names comes from the call's result: a claim on a
// main run, or on another session's agent, changes nothing.
func TestAgentCallLabelsOnlyItsSessionsAgents(t *testing.T) {
	app, _ := appDB(t)
	evs := []domain.SpoolEvent{
		ev(1, "SessionStart", "orch", "", std(nil)),
		ev(2, "SessionStart", "other", "", std(nil)),
		ev(3, "SubagentStart", "other", "theirs", std(nil)),
		ev(4, "SubagentStart", "orch", "ours", std(nil)),
		spawn(5, "theirs", "x | DEMO-1"), spawn(6, "other", "x | DEMO-1"), spawn(7, "orch", "x | DEMO-1"), spawn(8, "ours", "x | DEMO-1"),
	}
	if _, err := (Projector{Pool: app}).Project(context.Background(), batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"orch": "-/-", "other": "-/-", "theirs": "-/-", "ours": "DEMO-1/-"}
	if got := runItems(t, app); !maps.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

// The writes that look runs up never scan the table.
func TestRunItemPlans(t *testing.T) {
	_, app, su := itemDB(t)
	ctx := context.Background()
	if _, err := su.Exec(ctx, `
		INSERT INTO project (slug, tier) VALUES ('demo-app', 'full');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) SELECT 's' || g, 'demo-app', 'mac-1', now(), now() FROM generate_series(1, 500) g;
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_key)
		SELECT 'r' || g, 's' || (1 + g % 500), 'demo-app', 'mac-1', CASE WHEN g % 9 = 0 THEN 'main' ELSE 'subagent' END, 'done', now(), '', now(), now(),
			'DEMO-' || (1 + g % 2000), '1 k' FROM generate_series(1, 4000) g;
		ANALYZE agent_run`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, sql string
		args      []any
		want      map[string]int
	}{
		{"link a new item", itemRunsSQL, []any{"DEMO-7"}, map[string]int{"agent_run_item_ref_idx": 1, "agent_run_pkey": 1}},
		{"link on a tick", linkRunsSQL, nil, map[string]int{"agent_run_item_ref_idx": 1, "agent_run_pkey": 1}},
		{"lock a batch's runs", lockRunsSQL, []any{[]string{"r1", "r2"}, []string{"s1"}, []string{"other"}},
			map[string]int{"agent_run_pkey": 1, "agent_run_session_idx": 1, "agent_run_project_started_idx": 1}},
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
		if c.sql == linkRunsSQL { // it may walk every item
			delete(used, "item_pkey")
		}
		if err != nil || !maps.Equal(used, c.want) || !maps.Equal(cond, c.want) || strings.Contains(text, "Seq Scan") {
			t.Errorf("%s: %v; scans %v, with an Index Cond %v; want %v\n%s", c.name, err, used, cond, c.want, text)
		}
	}
}

// A forged or foreign line may carry a description of maxText bytes: its
// round is cut, and neither it nor the rest of its batch is lost.
func TestLongRoundLandsWithItsBatch(t *testing.T) {
	app, _ := appDB(t)
	long := strings.Repeat("é", 400)
	line := func(id int, hook, rest string) string {
		return fmt.Sprintf(`{"v":1,"id":"%032x","ts":"%s","event":"%s","session":"orch","project":"demo-app","tier":"standard"%s}`,
			id, t0.Format(time.RFC3339), hook, rest)
	}
	req := api.IngestRequest{Host: "mac-1", HostKind: "mac", File: "2026-12-01.jsonl", Lines: []string{
		line(1, "PostToolUse", `,"tool":"Agent","child":"a","desc":"| DEMO-1 `+long+`"`),
		line(2, "SubagentStart", `,"agent":"b","desc":"| DEMO-2 `+long+`"`),
		line(3, "PostToolUse", `,"tool":"Read"`),
	}}
	for _, l := range req.Lines {
		req.End += int64(len(l)) + 1
	}
	svc := ingest.Service{P: Projector{Pool: app}, Now: func() time.Time { return t0 }}
	res, err := svc.Ingest(context.Background(), req)
	if err != nil || res.Accepted != 3 || len(res.Rejected) != 0 || res.Cursor != req.End {
		t.Fatalf("%+v, %v; want 3 accepted", res, err)
	}
	round := strings.Repeat("é", 160)
	want := map[string]string{"orch": "-/-", "a": "DEMO-1/-/" + round, "b": "DEMO-2/-/" + round}
	if got := runItems(t, app); !maps.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}
