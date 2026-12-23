package postgres

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// readDB seeds sample() (as project acme, item ULT-10: main sess-1 idle, subagent
// agent-1 done) plus a running main run sess-2 in demo-app, with usage for
// each, and returns the ultron_ro and ultron_app pools.
func readDB(t *testing.T) (ro, app *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app = db.Pool(t, "ultron_app")
	evs := sample()
	for i := range evs {
		if evs[i].Project != "" {
			evs[i].Project = "acme"
		}
	}
	evs[0].Item = "ULT-10"
	evs[3].CmdHead, evs[3].DurationMS = "go test", int64p(1500)
	evs = append(evs, ev(20, "SessionStart", "sess-2", "", func(e *domain.SpoolEvent) { e.Project = "demo-app"; e.Model = "opus" }))
	p := Projector{Pool: app}
	if _, err := p.Project(ctx, batch(evs, 0, 100)); err != nil {
		t.Fatal(err)
	}
	rows := []domain.UsageRow{
		{MessageID: "m1", Model: "opus", Session: "sess-1", TS: t0, Input: 10, Output: 20, CacheCreation: 30, CacheRead: 40},
		{MessageID: "m2", Model: "sonnet", Session: "sess-1", Agent: "agent-1", TS: t0, Input: 1, Output: 2, CacheCreation: 3, CacheRead: 4},
		{MessageID: "m3", Model: "opus", Session: "sess-2", TS: t0.Add(-48 * time.Hour), Input: 100},
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	return db.Pool(t, "ultron_ro"), app
}

func int64p(n int64) *int64 { return &n }

func ids(rs []api.AgentRun) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return strings.Join(out, ",")
}

func TestReaderRuns(t *testing.T) {
	ro, _ := readDB(t)
	rd, ctx := Reader{Pool: ro}, context.Background()
	runs := func(f api.RunFilter) []api.AgentRun {
		t.Helper()
		if f.Limit == 0 {
			f.Limit = 50
		}
		rs, err := rd.Runs(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	all := runs(api.RunFilter{})
	if got := ids(all); got != "sess-2,agent-1,sess-1" {
		t.Fatalf("order: %s", got)
	}
	byID := map[string]api.AgentRun{}
	for _, r := range all {
		byID[r.ID] = r
	}
	for id, want := range map[string]api.Tokens{"sess-1": {Input: 10, Output: 20, CacheRead: 40, CacheWrite: 30},
		"agent-1": {Input: 1, Output: 2, CacheRead: 4, CacheWrite: 3}} {
		tk := byID[id].Tokens
		c := tk.Ctx // one unattributed call each: counted, no classes
		tk.Ctx = nil
		if tk != want || c == nil || c.TotalCalls != 1 || c.Calls != 0 || c.Classes != nil {
			t.Errorf("%s tokens must be its own (the main run excludes the subagent's): %+v ctx %+v", id, tk, c)
		}
	}
	a := byID["agent-1"]
	if a.Agent != "backend-dev" || a.Kind != "subagent" || a.Status != "done" || a.EndedAt == nil ||
		a.Item != nil || a.ToolCalls != 3 || a.CostUSD != nil {
		t.Errorf("agent-1: %+v", a)
	}
	if m := byID["sess-1"]; m.Agent != "main" || m.Status != "idle" || m.EndedAt != nil {
		t.Errorf("sess-1: %+v", m)
	}

	live, stale := t0.Add(15*time.Second), t0.Add(25*time.Second)
	for name, c := range map[string]struct {
		f    api.RunFilter
		want string
	}{
		"project":      {api.RunFilter{Project: "demo-app"}, "sess-2"},
		"session":      {api.RunFilter{Session: "sess-1"}, "agent-1,sess-1"},
		"session none": {api.RunFilter{Session: "agent-1"}, ""},
		"status":       {api.RunFilter{Status: "done"}, "agent-1"},
		"model":        {api.RunFilter{Model: "sonnet"}, "agent-1"},
		"q item":       {api.RunFilter{Q: "ult-1"}, "sess-1"},
		"q escaped":    {api.RunFilter{Q: "%"}, ""},
		"q shown kind": {api.RunFilter{Q: "main"}, "sess-2,sess-1"},
		"live":         {api.RunFilter{LiveSince: &live}, "sess-2"},
		"live wide":    {api.RunFilter{LiveSince: &t0}, "sess-2,sess-1"},
		"stale":        {api.RunFilter{Stale: &api.StaleCutoffs{Quiet: stale, OpenTool: stale, KilledSince: t0}}, "sess-2"},
		"stale none":   {api.RunFilter{Stale: &api.StaleCutoffs{Quiet: live, OpenTool: live, KilledSince: t0}}, ""},
		"after":        {api.RunFilter{After: &api.RunCursor{StartedAt: byID["agent-1"].StartedAt, ID: "agent-1"}}, "sess-1"},
		"limit":        {api.RunFilter{Limit: 2}, "sess-2,agent-1"},
	} {
		if got := ids(runs(c.f)); got != c.want {
			t.Errorf("%s: got %q want %q", name, got, c.want)
		}
	}
	got, err := rd.RunsByID(ctx, []string{"agent-1", "nope"})
	if err != nil || ids(got) != "agent-1" {
		t.Errorf("by id: %v %v", ids(got), err)
	}
}

func TestReaderProjectsAndDetail(t *testing.T) {
	ro, _ := readDB(t)
	rd, ctx := Reader{Pool: ro}, context.Background()
	day := t0.Truncate(24 * time.Hour)
	w := api.ProjectWindow{LiveSince: t0, DayStart: day, WeekStart: day.AddDate(0, 0, -6)}
	ps, err := rd.Projects(ctx, w, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || ps[0].Slug != "demo-app" || ps[1].Slug != "acme" {
		t.Fatalf("projects: %+v", ps)
	}
	ap := ps[1]
	if ap.LiveAgents != 1 || ap.RunsToday != 2 || ap.TokensWeek != 110 || ap.Host != "mac-1" || ap.Tier == nil || *ap.Tier != "full" || ap.SpendWeekUSD != nil {
		t.Errorf("acme: %+v", ap)
	}
	if ps[0].TokensWeek != 100 || ps[0].LiveAgents != 1 {
		t.Errorf("demo-app: %+v", ps[0])
	}
	if _, ok, err := rd.Project(ctx, "nope", w); ok || err != nil {
		t.Errorf("missing project: ok=%v err=%v", ok, err)
	}
	if p, ok, err := rd.Project(ctx, "acme", w); !ok || err != nil || p.TokensWeek != 110 {
		t.Errorf("project: %+v %v %v", p, ok, err)
	}
	ss, err := rd.Sessions(ctx, "acme", 10)
	if err != nil || len(ss) != 1 || ss[0].ID != "sess-1" || !ss[0].StartedAt.Equal(t0.Add(time.Second)) {
		t.Errorf("sessions: %+v %v", ss, err)
	}
	tools, err := rd.ToolRuns(ctx, "acme", 10)
	if err != nil || len(tools) != 4 {
		t.Fatalf("tool runs: %+v %v", tools, err)
	}
	var gt api.ToolRun
	for _, x := range tools {
		if x.CmdHead != nil && *x.CmdHead == "go test" {
			gt = x
		}
	}
	if gt.ExitCode == nil || *gt.ExitCode != 0 || gt.RunID == nil || *gt.RunID != "agent-1" ||
		!gt.StartedAt.Equal(gt.FinishedAt.Add(-1500*time.Millisecond)) || gt.RawBytes != nil {
		t.Errorf("go test tool run: %+v", gt)
	}
	byID, err := rd.ToolRunsByID(ctx, []string{gt.ID, "00000000000000000000000000000001"})
	if err != nil || len(byID) != 1 {
		t.Errorf("tool runs by id (a SessionStart id is not a tool run): %+v %v", byID, err)
	}
}

// ULTRON-7: a project that only has items is listed, after the seen ones, with
// null for what only a session can tell. Items hold the slug in lower case, the
// registry in the folder's case: one project, one row.
func TestReaderProjectsWithItemsOnly(t *testing.T) {
	ro, app := readDB(t)
	rd, ctx := Reader{Pool: ro}, context.Background()
	if _, err := app.Exec(ctx, `INSERT INTO project (slug, root_path, last_seen) VALUES ('Demo-Cut', '', $1)`, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for id, project := range map[string]string{"CUT-1": "demo-cut", "SOLO-1": "demo-solo", "SOLO-2": "demo-solo", "APP-1": "demo-app", "GONE-1": "demo-gone"} {
		state := "backlog"
		if project == "demo-gone" {
			state = "dropped"
		}
		if _, err := app.Exec(ctx, `INSERT INTO item (id, project, kind, title, state, origin_trust, created_at, updated_at, last_seq)
			VALUES ($1, $2, 'task', 't', $4, 'operator', $3, $3, 1)`, id, project, t0, state); err != nil {
			t.Fatal(err)
		}
	}
	w := api.ProjectWindow{LiveSince: t0, DayStart: t0, WeekStart: t0}
	ps, err := rd.Projects(ctx, w, 10)
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, p := range ps {
		slugs = append(slugs, p.Slug)
	}
	if got := strings.Join(slugs, " "); got != "demo-app acme Demo-Cut demo-solo" {
		t.Fatalf("projects: %s", got)
	}
	bare := api.ProjectSummary{Slug: "demo-solo"}
	if ps[3] != bare {
		t.Errorf("an items-only project carries invented fields: %+v", ps[3])
	}
	if p, ok, err := rd.Project(ctx, "demo-solo", w); !ok || err != nil || p != bare {
		t.Errorf("its page: %+v ok=%v err=%v", p, ok, err)
	}
	if p, ok, err := rd.Project(ctx, "demo-gone", w); !ok || err != nil || p.Slug != "demo-gone" {
		t.Errorf("the page of a project whose items were all dropped: %+v ok=%v err=%v", p, ok, err)
	}
	if p, ok, err := rd.Project(ctx, "demo-cut", w); ok || err != nil {
		t.Errorf("the item spelling of a seen project is no second project: %+v ok=%v err=%v", p, ok, err)
	}
	if ps, err = rd.Projects(ctx, w, 3); err != nil || len(ps) != 3 || ps[2].Slug != "Demo-Cut" {
		t.Errorf("limit: %+v %v", ps, err)
	}
}

func TestReaderUsage(t *testing.T) {
	ro, _ := readDB(t)
	rd, ctx := Reader{Pool: ro}, context.Background()
	days, err := rd.UsageByDay(ctx, t0.AddDate(0, 0, -6).Truncate(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if days["2026-12-17"] != (api.Tokens{Input: 11, Output: 22, CacheRead: 44, CacheWrite: 33}) || days["2026-12-15"].Input != 100 || len(days) != 2 {
		t.Errorf("usage by day: %+v", days)
	}
}

func TestCheckReadOnly(t *testing.T) {
	ro, app := readDB(t)
	if err := CheckReadOnly(context.Background(), ro); err != nil {
		t.Errorf("ultron_ro: %v", err)
	}
	if err := CheckReadOnly(context.Background(), app); err == nil {
		t.Error("ultron_app passed the read-only check")
	}
}

// With sequential scans priced out, a Seq Scan means no index can serve the
// query, and each query must use the index it was given: a full scan of an
// unrelated index would also avoid "Seq Scan".
func TestReadQueriesUseIndexes(t *testing.T) {
	ro, _ := readDB(t)
	ctx := context.Background()
	since := t0
	// want lists one entry per scan that must carry an Index Cond, so an
	// index two subqueries ride is listed twice; order holds indexes a plan
	// uses only for their order.
	type plan struct {
		sql  string
		args []any
		want []string
	}
	order := map[string][]string{}
	cases := map[string]plan{
		"project":  {projectSelect + "\nWHERE p.slug = $4", []any{t0, t0, t0, "acme"}, []string{"project_pkey", "agent_run_project_started_idx", "session_project_seen_idx", "api_usage_session_idx"}},
		"sessions": {sessionsSQL, []any{"acme", 50}, []string{"session_project_seen_idx"}},
		"tools":    {toolSelect + "e.project_slug = $1 ORDER BY e.ts DESC LIMIT $2", []any{"acme", 50}, []string{"run_event_tool_idx"}},
		"tools id": {toolSelect + "e.event_id = ANY($1)", []any{[]string{"x"}}, []string{"run_event_pkey"}},
		"runs id":  {runSelect + "\nWHERE r.id = ANY($1)", []any{[]string{"x"}}, []string{"agent_run_pkey", "api_usage_agent_tokens_idx", "api_usage_main_tokens_idx"}},
		"usage":    {usageByDaySQL, []any{t0}, []string{"api_usage_ts_idx"}},
		"run cwd":  {runCwdSQL, []any{"x", writeTools}, []string{"agent_run_pkey", "session_pkey", "run_event_run_ts_idx", "run_event_run_ts_idx"}},
		"run mark": {lastMarkSQL, []any{"x"}, []string{"run_event_run_ts_idx"}},
		"run evs":  {cardEventsSQL, []any{"x", cardEvents, 5}, []string{"run_event_run_ts_idx"}},
	}
	for name, c := range map[string]struct {
		f           api.RunFilter
		want, order []string
	}{
		"runs":         {api.RunFilter{Limit: 50}, nil, []string{"agent_run_started_idx"}},
		"runs project": {api.RunFilter{Project: "acme", Limit: 50}, []string{"agent_run_project_started_idx"}, nil},
		"runs live":    {api.RunFilter{LiveSince: &since, Limit: 50}, nil, nil},
		"runs stale":   {api.RunFilter{Stale: &api.StaleCutoffs{Quiet: since, OpenTool: since, KilledSince: since}, Limit: 50}, []string{"run_event_run_ts_idx", "run_event_run_ts_idx", "api_usage_main_tokens_idx"}, nil},
		"runs after":   {api.RunFilter{After: &api.RunCursor{StartedAt: t0, ID: "x"}, Limit: 50}, []string{"agent_run_started_idx"}, nil},
	} {
		q, args := runsSQL(c.f)
		cases[name] = plan{q, args, c.want}
		order[name] = c.order
	}
	for name, c := range cases {
		err := pgx.BeginFunc(ctx, ro, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+c.sql, c.args...)
			if err != nil {
				return err
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			text := strings.Join(lines, "\n")
			if strings.Contains(text, "Seq Scan") {
				t.Errorf("%s: sequential scan\n%s", name, text)
			}
			used, cond := indexScans(lines)
			need := map[string]int{}
			for _, idx := range c.want {
				need[idx]++
			}
			for idx, n := range need {
				if cond[idx] < n {
					t.Errorf("%s: %d scan(s) of %s with an Index Cond, want %d\n%s", name, cond[idx], idx, n, text)
				}
			}
			for _, idx := range order[name] {
				if used[idx] == 0 {
					t.Errorf("%s: plan does not use %s\n%s", name, idx, text)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

var indexScanRe = regexp.MustCompile(`(?:Scan(?: Backward)? using|Bitmap Index Scan on) (\S+)`)

// indexScans counts, per index, the EXPLAIN scan nodes that use it and
// those whose own Index Cond (the node's next line) bounds the scan.
func indexScans(lines []string) (used, cond map[string]int) {
	used, cond = map[string]int{}, map[string]int{}
	for i, l := range lines {
		m := indexScanRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		used[m[1]]++
		if i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "Index Cond:") {
			cond[m[1]]++
		}
	}
	return used, cond
}

// TE-01: a run sums the classes of its attributed calls only, against
// their own input, and counts all its calls; a run with none attributed
// carries no classes.
func TestReaderRunsCtxTotals(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	chain := func(id string, sys, asst int64) domain.UsageRow {
		c := &domain.Ctx{Method: domain.CtxChain}
		c.N[domain.CtxSystem], c.N[domain.CtxAssistant] = sys, asst
		return domain.UsageRow{MessageID: id, Model: "claude-opus-x", Session: "sess-1", TS: t0, Input: 5, CacheRead: 100, CacheCreation: 10, Ctx: c}
	}
	none := chain("msg_ctx_none", 0, 0)
	none.Ctx = &domain.Ctx{Method: domain.CtxNone}
	rows := []domain.UsageRow{chain("msg_ctx_1", 60, 40), chain("msg_ctx_2", 70, 45), none}
	if _, err := (Projector{Pool: app}).ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	rs, err := Reader{Pool: ro}.Runs(ctx, api.RunFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	unattributed := 0 // sess-1 calls: the three above and one seeded
	for _, r := range rs {
		c := r.Tokens.Ctx
		switch r.ID {
		case "sess-1":
			if c == nil || c.Calls != 2 || c.TotalCalls != 4 || c.Input != 230 || c.Classes["system"] != 130 || c.Classes["assistant"] != 85 || c.Classes["tools"] != 0 || len(c.Classes) != 10 {
				t.Fatalf("sess-1 ctx %+v", c)
			}
		default:
			if c != nil && (c.Calls != 0 || c.Classes != nil || c.Input != 0) {
				t.Fatalf("%s ctx %+v", r.ID, c)
			}
			if c != nil && c.TotalCalls > 0 {
				unattributed++
			}
		}
	}
	if unattributed == 0 {
		t.Fatal("no unattributed run counted its calls")
	}
}

func TestReaderRunDetail(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	const s, a = "sess-1", "agent-1"
	evs := []domain.SpoolEvent{
		ev(30, "mark", s, a, func(e *domain.SpoolEvent) { e.Desc = "first | next: second" }),
		ev(31, "mark", s, a, func(e *domain.SpoolEvent) { e.Desc = "second | next: done" }),
		ev(32, "PreToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.ToolUse = "tu-9" }),
		ev(33, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Edit" }),
		ev(34, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.Exit = intp(0) }),
		ev(36, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Read" }),
		ev(35, "mark", "sess-2", "", func(e *domain.SpoolEvent) { e.Project = "demo-app"; e.Desc = "other run" }),
	}
	if _, err := (Projector{Pool: app}).Project(ctx, batch(evs, 100, 200)); err != nil {
		t.Fatal(err)
	}
	rd := Reader{Pool: ro}
	d, ok, err := rd.RunDetail(ctx, a, 5)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if d.Run.ID != a || d.Run.Agent != "backend-dev" || d.LastMark == nil || d.LastMark.Text != "second | next: done" ||
		!d.LastMark.TS.Equal(t0.Add(31*time.Second)) {
		t.Errorf("run %+v mark %+v", d.Run, d.LastMark)
	}
	if d.Cwd == nil || *d.Cwd != "." {
		t.Errorf("cwd %v", d.Cwd)
	}
	// The last five tool events, oldest first; tool_pre and marks are not tool events.
	var got []string
	for _, e := range d.Events {
		x := "-"
		if e.ExitCode != nil {
			x = strconv.Itoa(*e.ExitCode)
		}
		got = append(got, e.Type+":"+deref(e.Tool)+":"+x)
	}
	if strings.Join(got, ",") != "tool_fail:Bash:1,commit:Bash:-,tool_post:Edit:-,tool_post:Bash:0,tool_post:Read:-" {
		t.Errorf("events %v", got)
	}
	if d, _, _ := rd.RunDetail(ctx, a, 2); len(d.Events) != 2 || d.Events[0].ExitCode == nil || deref(d.Events[1].Tool) != "Read" {
		t.Errorf("limit 2: %+v", d.Events)
	}
	if d, ok, err := rd.RunDetail(ctx, "sess-2", 5); !ok || err != nil || d.LastMark == nil || d.LastMark.Text != "other run" || len(d.Events) != 0 {
		t.Errorf("sess-2: %+v %v %v", d, ok, err)
	}
	if _, ok, err := rd.RunDetail(ctx, "nope", 5); ok || err != nil {
		t.Errorf("missing run: ok=%v err=%v", ok, err)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// A run's cwd comes from its earliest event carrying one, whatever the
// arrival order; a subagent's never moves its session's, and a run whose
// events carry none (the telemetry tier) reads null.
func TestReaderRunCwd(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	cwd := func(c string) func(*domain.SpoolEvent) { return func(e *domain.SpoolEvent) { e.Cwd = c } }
	late := []domain.SpoolEvent{
		ev(12, "PreToolUse", "sess-c", "agent-c", func(e *domain.SpoolEvent) { e.Cwd = "wt/later"; e.Tool = "Bash"; e.ToolUse = "tu-c" }),
		ev(3, "SessionStart", "sess-c", "", cwd("main-dir")),
	}
	early := []domain.SpoolEvent{
		ev(10, "SubagentStart", "sess-c", "agent-c", cwd(".worktrees/demo/DEMO-7")),
		ev(11, "PreToolUse", "sess-c", "agent-t", func(e *domain.SpoolEvent) { e.Tier = domain.TierTelemetry; e.Tool = "Bash"; e.ToolUse = "tu-t" }),
	}
	for i, b := range [][]domain.SpoolEvent{late, early} {
		if _, err := (Projector{Pool: app}).Project(ctx, batch(b, int64(i*100), int64(i*100+100))); err != nil {
			t.Fatal(err)
		}
	}
	rd := Reader{Pool: ro}
	for _, c := range []struct{ run, runCwd, sessCwd string }{
		{"agent-c", ".worktrees/demo/DEMO-7", "main-dir"},
		{"sess-c", "main-dir", "main-dir"},
		{"agent-t", "<nil>", "main-dir"},
	} {
		d, ok, err := rd.RunDetail(ctx, c.run, 5)
		if !ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v", c.run, ok, err)
		}
		got := func(p *string) string {
			if p == nil {
				return "<nil>"
			}
			return *p
		}
		if got(d.RunCwd) != c.runCwd || got(d.Cwd) != c.sessCwd {
			t.Errorf("%s: run_cwd %s cwd %s, want %s %s", c.run, got(d.RunCwd), got(d.Cwd), c.runCwd, c.sessCwd)
		}
	}
}

// write_target is the run's own latest successful file write: not a read,
// not a failed write, not another run's.
func TestReaderRunWriteTarget(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	tool := func(name, use, target string) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Tool, e.ToolUse, e.Target = name, use, target }
	}
	evs := []domain.SpoolEvent{
		ev(1, "SubagentStart", "sess-w", "agent-w", nil),
		ev(2, "SubagentStart", "sess-w", "agent-x", nil),
		ev(3, "SubagentStart", "sess-w", "agent-n", nil),
		ev(4, "PostToolUse", "sess-w", "agent-w", tool("Edit", "t1", "wt/A/old.go")),
		ev(6, "PostToolUse", "sess-w", "agent-w", tool("Write", "t2", "wt/A/new.go")),
		ev(7, "PostToolUse", "sess-w", "agent-w", tool("Read", "t3", "wt/B/read.go")),
		ev(8, "PostToolUseFailure", "sess-w", "agent-w", tool("Edit", "t4", "wt/C/failed.go")),
		ev(9, "PostToolUse", "sess-w", "agent-x", tool("Edit", "t5", "wt/D/other.go")),
		ev(10, "PostToolUse", "sess-w", "agent-n", tool("Bash", "t6", "")),
	}
	for i := range evs {
		evs[i].ID = fmt.Sprintf("%032x", 500+i) // readDB seeded ids 1..11
	}
	if _, err := (Projector{Pool: app}).Project(ctx, batch(evs, 0, 100)); err != nil {
		t.Fatal(err)
	}
	rd := Reader{Pool: ro}
	for run, want := range map[string]string{"agent-w": "wt/A/new.go", "agent-x": "wt/D/other.go", "agent-n": "<nil>"} {
		d, ok, err := rd.RunDetail(ctx, run, 5)
		if !ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v", run, ok, err)
		}
		got := "<nil>"
		if d.WriteTarget != nil {
			got = *d.WriteTarget
		}
		if got != want {
			t.Errorf("%s: write_target %s, want %s", run, got, want)
		}
	}
}

// bash_cwd is the target of the run's own latest Bash call that ran (post,
// fail or commit): not a tool_pre, not another tool's target, not another run's.
func TestReaderRunBashCwd(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	tool := func(name, use, target string) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Tool, e.ToolUse, e.Target = name, use, target }
	}
	evs := []domain.SpoolEvent{
		ev(1, "SubagentStart", "sess-b", "agent-b", nil),
		ev(2, "SubagentStart", "sess-b", "agent-f", nil),
		ev(3, "SubagentStart", "sess-b", "agent-n", nil),
		ev(4, "PostToolUse", "sess-b", "agent-b", tool("Bash", "t1", "wt/old")),
		ev(5, "PostToolUse", "sess-b", "agent-b", tool("Bash", "t2", "wt/new")),
		ev(6, "PostToolUse", "sess-b", "agent-b", tool("Bash", "t3", "")),
		ev(7, "PreToolUse", "sess-b", "agent-b", tool("Bash", "t4", "wt/pre")),
		ev(8, "PostToolUse", "sess-b", "agent-b", tool("Read", "t5", "wt/read")),
		ev(9, "PostToolUseFailure", "sess-b", "agent-f", tool("Bash", "t6", "wt/failed")),
		ev(10, "PostToolUse", "sess-b", "agent-n", tool("Edit", "t7", "wt/x.go")),
		ev(11, "SubagentStart", "sess-b", "agent-c", nil),
		ev(12, "PostToolUse", "sess-b", "agent-c", tool("Bash", "t8", "wt/before")),
		ev(13, "PostToolUse", "sess-b", "agent-c", func(e *domain.SpoolEvent) {
			e.Tool, e.ToolUse, e.Target, e.Commit = "Bash", "t9", "wt/commit", "abc1234"
		}),
	}
	for i := range evs {
		evs[i].ID = fmt.Sprintf("%032x", 600+i) // readDB seeded ids 1..11
	}
	if _, err := (Projector{Pool: app}).Project(ctx, batch(evs, 0, 100)); err != nil {
		t.Fatal(err)
	}
	rd := Reader{Pool: ro}
	for run, want := range map[string]string{"agent-b": "wt/new", "agent-f": "wt/failed", "agent-n": "<nil>", "agent-c": "wt/commit"} {
		d, ok, err := rd.RunDetail(ctx, run, 5)
		if !ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v", run, ok, err)
		}
		got := "<nil>"
		if d.BashCwd != nil {
			got = *d.BashCwd
		}
		if got != want {
			t.Errorf("%s: bash_cwd %s, want %s", run, got, want)
		}
	}
}

// TE-01b: a run's tokens.ctx carries its calls per harness version and its
// chain calls per percent of hashes resolved, from the same scan.
func TestReaderRunsProvenance(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	row := func(id, version string, c *domain.Ctx) domain.UsageRow {
		return domain.UsageRow{MessageID: id, Model: "claude-opus-x", Session: "sess-1", TS: t0, Input: 5, HarnessVersion: version, Ctx: c}
	}
	rows := []domain.UsageRow{
		row("msg_p1", "2.1.340", chainPM(1, pm(500))),
		row("msg_p2", "2.1.340", chainPM(1, pm(509))),
		row("msg_p3", "2.1.345", chainPM(1, pm(1000))),
		row("msg_p4", "2.1.340", &domain.Ctx{Method: domain.CtxNone}),
		row("msg_p5", "", chainPM(1, pm(120))),
	}
	if _, err := (Projector{Pool: app}).ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	rs, err := Reader{Pool: ro}.Runs(ctx, api.RunFilter{Session: "sess-1", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rs {
		c := r.Tokens.Ctx
		if r.ID != "sess-1" {
			if c != nil && (c.Versions != nil || c.Resolved != nil) {
				t.Fatalf("%s has provenance %+v", r.ID, c)
			}
			continue
		}
		found = true
		if c == nil || c.TotalCalls != 6 || c.Calls != 4 || len(c.Versions) != 2 || c.Versions["2.1.340"] != 3 || c.Versions["2.1.345"] != 1 ||
			len(c.Resolved) != 3 || c.Resolved[50] != 2 || c.Resolved[100] != 1 || c.Resolved[12] != 1 || c.Input != 20 {
			t.Fatalf("sess-1 ctx %+v", c)
		}
	}
	if !found {
		t.Fatal("no sess-1 run")
	}
}
