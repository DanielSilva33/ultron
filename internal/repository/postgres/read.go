package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Reader serves the read API. Its pool must act as ultron_ro.
type Reader struct{ Pool *pgxpool.Pool }

// CheckReadOnly refuses a pool that can write: the read API must never run
// as ultron_app or a superuser.
func CheckReadOnly(ctx context.Context, pool *pgxpool.Pool) error {
	var canWrite bool
	err := pool.QueryRow(ctx, `SELECT has_table_privilege('agent_run', 'INSERT')
	OR has_table_privilege('api_usage', 'INSERT') OR has_table_privilege('run_event', 'UPDATE')`).Scan(&canWrite)
	if err != nil {
		return fmt.Errorf("read-only check: %w", err)
	}
	if canWrite {
		return errors.New("read-only pool can write: connect it as ultron_ro")
	}
	return nil
}

const liveRun = `r.ended_at IS NULL AND r.status IN ('running', 'idle') AND r.last_seen >= `

// staleRun: what the reaper killed lately (ended_at bounds the list), or
// would kill at its next pass (its own predicate).
func staleRun(quiet, openTool, killedSince string) string {
	return fmt.Sprintf(`(r.status = 'killed' AND r.ended_at >= %s OR r.status = 'running' AND %s)`,
		killedSince, reapable(quiet, openTool))
}

// orchestrates: r is a main run that launched an agent for another item, so
// its own label stands for nothing. Read from the children's labels as they
// are now: a stored answer would depend on the order they arrived in.
const orchestrates = `(r.kind = 'main' AND r.item_ref IS NOT NULL AND EXISTS (SELECT 1 FROM agent_run c
	WHERE c.session_id = r.id AND c.kind = 'subagent' AND c.item_key < '2' AND c.item_ref <> r.item_ref))`

// runItemRef is the item r works for.
const runItemRef = `(CASE WHEN NOT ` + orchestrates + ` THEN r.item_ref END)`

// A main run owns the session's usage rows without an agent id; a subagent
// run owns the rows carrying its id. g groups them by (harness_version,
// share percent) so one scan also yields the run's provenance.
const runSelect = `SELECT r.id, r.session_id, r.project_slug, r.host_id, ` + runItemRef + `, r.item_id IS NULL AND ` + runItemRef + ` IS NOT NULL, COALESCE(r.agent_type, r.kind), r.kind,
	r.model, r.effort, r.status, r.started_at, r.last_seen, r.ended_at, r.tool_calls, r.tool_denied, r.harness, r.backend,
	u.input, u.output, u.cache_read, u.cache_write, u.ctx_calls, u.ctx_total, u.ctx_input, u.ctx_system, u.ctx_tools, u.ctx_claude_md, u.ctx_skills, u.ctx_lessons, u.ctx_file_read, u.ctx_tool_output, u.ctx_brief, u.ctx_handback, u.ctx_assistant,
	u.p_version, u.p_pct, u.p_calls, n.ts, n.ctx_tokens, n.threshold
FROM agent_run r
CROSS JOIN LATERAL (
	SELECT COALESCE(sum(g.input), 0)::bigint AS input, COALESCE(sum(g.output), 0)::bigint AS output,
		COALESCE(sum(g.cache_read), 0)::bigint AS cache_read, COALESCE(sum(g.cache_write), 0)::bigint AS cache_write,
		COALESCE(sum(g.ctx_calls), 0)::bigint AS ctx_calls, COALESCE(sum(g.calls), 0)::bigint AS ctx_total,
		COALESCE(sum(g.ctx_input), 0)::bigint AS ctx_input,
		COALESCE(sum(g.ctx_system), 0)::bigint AS ctx_system,
		COALESCE(sum(g.ctx_tools), 0)::bigint AS ctx_tools,
		COALESCE(sum(g.ctx_claude_md), 0)::bigint AS ctx_claude_md,
		COALESCE(sum(g.ctx_skills), 0)::bigint AS ctx_skills,
		COALESCE(sum(g.ctx_lessons), 0)::bigint AS ctx_lessons,
		COALESCE(sum(g.ctx_file_read), 0)::bigint AS ctx_file_read,
		COALESCE(sum(g.ctx_tool_output), 0)::bigint AS ctx_tool_output,
		COALESCE(sum(g.ctx_brief), 0)::bigint AS ctx_brief,
		COALESCE(sum(g.ctx_handback), 0)::bigint AS ctx_handback,
		COALESCE(sum(g.ctx_assistant), 0)::bigint AS ctx_assistant,
		array_agg(g.v ORDER BY g.v, g.pct) FILTER (WHERE g.v IS NOT NULL OR g.pct IS NOT NULL) AS p_version,
		array_agg(g.pct ORDER BY g.v, g.pct) FILTER (WHERE g.v IS NOT NULL OR g.pct IS NOT NULL) AS p_pct,
		array_agg(g.calls ORDER BY g.v, g.pct) FILTER (WHERE g.v IS NOT NULL OR g.pct IS NOT NULL) AS p_calls
	FROM (
		SELECT x.harness_version AS v, (x.ctx_resolved_pm / 10)::int AS pct, count(*) AS calls,
			sum(x.input_tokens) AS input, sum(x.output_tokens) AS output,
			sum(x.cache_read_tokens) AS cache_read, sum(x.cache_creation_tokens) AS cache_write,
			count(*) FILTER (WHERE x.ctx_method = 'chain') AS ctx_calls,
			sum(x.input_tokens + x.cache_read_tokens + x.cache_creation_tokens) FILTER (WHERE x.ctx_method = 'chain') AS ctx_input,
			sum(x.ctx_system) AS ctx_system, sum(x.ctx_tools) AS ctx_tools, sum(x.ctx_claude_md) AS ctx_claude_md,
			sum(x.ctx_skills) AS ctx_skills, sum(x.ctx_lessons) AS ctx_lessons, sum(x.ctx_file_read) AS ctx_file_read,
			sum(x.ctx_tool_output) AS ctx_tool_output, sum(x.ctx_brief) AS ctx_brief, sum(x.ctx_handback) AS ctx_handback,
			sum(x.ctx_assistant) AS ctx_assistant
		FROM (
			SELECT a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_creation_tokens, a.ctx_method, a.ctx_system, a.ctx_tools, a.ctx_claude_md, a.ctx_skills, a.ctx_lessons, a.ctx_file_read, a.ctx_tool_output, a.ctx_brief, a.ctx_handback, a.ctx_assistant, a.ctx_resolved_pm, a.harness_version
			FROM api_usage a WHERE r.kind = 'subagent' AND a.agent_id = r.id
			UNION ALL
			SELECT a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_creation_tokens, a.ctx_method, a.ctx_system, a.ctx_tools, a.ctx_claude_md, a.ctx_skills, a.ctx_lessons, a.ctx_file_read, a.ctx_tool_output, a.ctx_brief, a.ctx_handback, a.ctx_assistant, a.ctx_resolved_pm, a.harness_version
			FROM api_usage a WHERE r.kind = 'main' AND a.session_id = r.session_id AND a.agent_id IS NULL
		) x
		GROUP BY 1, 2
	) g
) u
LEFT JOIN LATERAL (
	SELECT n.ts, n.ctx_tokens, n.threshold FROM ctx_notice n
	WHERE r.kind = 'main' AND r.ended_at IS NULL AND n.session_id = r.session_id
		AND EXISTS (SELECT 1 FROM ctx_gauge cg WHERE cg.session_id = r.session_id AND NOT cg.armed)
	ORDER BY n.ts DESC LIMIT 1
) n ON true`

func scanRun(row pgx.Row) (api.AgentRun, error) {
	var r api.AgentRun
	var c api.CtxTotals
	var n [domain.NumCtxClasses]int64
	dst := []any{&r.ID, &r.SessionID, &r.ProjectSlug, &r.HostID, &r.Item, &r.ItemUnlinked, &r.Agent, &r.Kind,
		&r.Model, &r.Effort, &r.Status, &r.StartedAt, &r.LastSeen, &r.EndedAt, &r.ToolCalls, &r.ToolDenied, &r.Harness,
		&r.Backend, &r.Tokens.Input, &r.Tokens.Output, &r.Tokens.CacheRead, &r.Tokens.CacheWrite, &c.Calls, &c.TotalCalls, &c.Input}
	for i := range n {
		dst = append(dst, &n[i])
	}
	var pv []*string
	var pp []*int32
	var pn []int64
	var nAt *time.Time
	var nCtx, nThr *int64
	dst = append(dst, &pv, &pp, &pn, &nAt, &nCtx, &nThr)
	if err := row.Scan(dst...); err != nil {
		return r, err
	}
	if nAt != nil {
		r.CtxNotice = &api.CtxNotice{At: *nAt, CtxTokens: *nCtx, Threshold: *nThr}
	}
	for i, calls := range pn {
		if pv[i] != nil {
			if c.Versions == nil {
				c.Versions = map[string]int64{}
			}
			c.Versions[*pv[i]] += calls
		}
		if pp[i] != nil {
			if c.Resolved == nil {
				c.Resolved = map[int]int64{}
			}
			c.Resolved[int(*pp[i])] += calls
		}
	}
	if c.Calls > 0 {
		c.Classes = make(map[string]int64, len(n))
		for i, v := range n {
			c.Classes[domain.CtxClassNames[i]] = v
		}
	}
	if c.TotalCalls > 0 {
		r.Tokens.Ctx = &c
	}
	return r, nil
}

// Runs lists runs newest first.
func (rd Reader) Runs(ctx context.Context, f api.RunFilter) ([]api.AgentRun, error) {
	q, args := runsSQL(f)
	return collectRuns(ctx, rd.Pool, q, args...)
}

// runsSQL adds only the filters set, so each shape keeps its own
// index-friendly plan.
func runsSQL(f api.RunFilter) (string, []any) {
	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.Project != "" {
		where = append(where, "r.project_slug = "+arg(f.Project))
	}
	if f.Session != "" {
		where = append(where, "r.session_id = "+arg(f.Session))
	}
	if f.Status != "" {
		where = append(where, "r.status = "+arg(f.Status))
	}
	if f.Model != "" {
		where = append(where, "r.model = "+arg(f.Model))
	}
	if f.Q != "" {
		p := arg("%" + likeEscape(f.Q) + "%")
		where = append(where, fmt.Sprintf("(r.id ILIKE %[1]s OR %[2]s ILIKE %[1]s OR COALESCE(r.agent_type, r.kind) ILIKE %[1]s OR r.project_slug ILIKE %[1]s)", p, runItemRef))
	}
	if f.LiveSince != nil {
		where = append(where, liveRun+arg(*f.LiveSince))
	}
	if f.Stale != nil {
		where = append(where, staleRun(arg(f.Stale.Quiet), arg(f.Stale.OpenTool), arg(f.Stale.KilledSince)))
	}
	if f.After != nil {
		where = append(where, fmt.Sprintf("(r.started_at, r.id) < (%s, %s)", arg(f.After.StartedAt), arg(f.After.ID)))
	}
	q := runSelect
	if len(where) > 0 {
		q += "\nWHERE " + strings.Join(where, " AND ")
	}
	return q + "\nORDER BY r.started_at DESC, r.id DESC LIMIT " + arg(f.Limit), args
}

// RunsByID returns the runs among ids, in no particular order.
func (rd Reader) RunsByID(ctx context.Context, ids []string) ([]api.AgentRun, error) {
	return collectRuns(ctx, rd.Pool, runSelect+"\nWHERE r.id = ANY($1)", ids)
}

func collectRuns(ctx context.Context, pool *pgxpool.Pool, q string, args ...any) ([]api.AgentRun, error) {
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []api.AgentRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const (
	runCwdSQL = `SELECT r.cwd, s.cwd,
	(SELECT e.target FROM run_event e WHERE e.run_id = r.id AND e.type = 'tool_post' AND e.tool = ANY($2)
		AND e.target IS NOT NULL ORDER BY e.ts DESC, e.seq DESC LIMIT 1),
	(SELECT e.target FROM run_event e WHERE e.run_id = r.id AND e.type IN ('tool_post', 'tool_fail', 'commit') AND e.tool = 'Bash'
		AND e.target IS NOT NULL ORDER BY e.ts DESC, e.seq DESC LIMIT 1)
	FROM agent_run r
	JOIN session s ON s.id = r.session_id
	WHERE r.id = $1`
	lastMarkSQL = `SELECT ts, COALESCE(description, '') FROM run_event
	WHERE run_id = $1 AND type = 'mark' ORDER BY ts DESC, seq DESC LIMIT 1`
	cardEventsSQL = `SELECT ts, type, tool, exit_code FROM (
		SELECT ts, seq, type, tool, exit_code FROM run_event
		WHERE run_id = $1 AND type = ANY($2) ORDER BY ts DESC, seq DESC LIMIT $3
	) e ORDER BY ts, seq`
)

// writeTools are the tools whose target places a run that never moved
// its cwd (a subagent working in a worktree through absolute paths).
var writeTools = []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}

// cardEvents are the event types a resume card lists.
var cardEvents = []string{"tool_post", "tool_fail", "commit", "tool_denied"}

// RunDetail returns the run with its own and its session cwd, its last mark and its last
// n tool events; ok is false when no such run exists. Every query rides
// run_event_run_ts_idx or a primary key.
func (rd Reader) RunDetail(ctx context.Context, id string, n int) (api.RunDetail, bool, error) {
	rs, err := rd.RunsByID(ctx, []string{id})
	if err != nil || len(rs) == 0 {
		return api.RunDetail{}, false, err
	}
	d := api.RunDetail{Run: rs[0], Events: []api.RunEvent{}}
	err = rd.Pool.QueryRow(ctx, runCwdSQL, id, writeTools).Scan(&d.RunCwd, &d.Cwd, &d.WriteTarget, &d.BashCwd)
	if err != nil {
		return api.RunDetail{}, false, err
	}
	var m api.RunMark
	err = rd.Pool.QueryRow(ctx, lastMarkSQL, id).Scan(&m.TS, &m.Text)
	switch {
	case err == nil:
		d.LastMark = &m
	case !errors.Is(err, pgx.ErrNoRows):
		return api.RunDetail{}, false, err
	}
	rows, err := rd.Pool.Query(ctx, cardEventsSQL, id, cardEvents, n)
	if err != nil {
		return api.RunDetail{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var e api.RunEvent
		if err := rows.Scan(&e.TS, &e.Type, &e.Tool, &e.ExitCode); err != nil {
			return api.RunDetail{}, false, err
		}
		d.Events = append(d.Events, e)
	}
	return d, true, rows.Err()
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

const projectSelect = `SELECT p.slug, p.root_path, p.tier, COALESCE(p.host_id, ''), p.first_seen, p.last_seen,
	(SELECT count(*) FROM agent_run r WHERE r.project_slug = p.slug AND ` + liveRun + `$1) AS live,
	(SELECT count(*) FROM agent_run r WHERE r.project_slug = p.slug AND r.started_at >= $2) AS today,
	(SELECT COALESCE(sum(a.input_tokens + a.output_tokens + a.cache_read_tokens + a.cache_creation_tokens), 0)
		FROM session s JOIN api_usage a ON a.session_id = s.id
		WHERE s.project_slug = p.slug AND a.ts >= $3) AS tokens_week
FROM project p`

// itemProjects names the projects that have items and no registry row. Items
// hold the slug in lower case, the registry in the folder's case.
const itemProjects = `SELECT DISTINCT i.project FROM item i
WHERE NOT EXISTS (SELECT 1 FROM project q WHERE lower(q.slug) = i.project)`

// Runs and sessions reference project, so the zero counts of the second arm
// are facts; the rest is unknown until a session is seen there. A project whose
// items were all dropped leaves the list; Project still answers for it.
const projectsSQL = projectSelect + `
UNION ALL
SELECT o.project, NULL, NULL, '', NULL, NULL, 0, 0, 0 FROM (` + itemProjects + ` AND i.state <> 'dropped') o
ORDER BY live DESC, last_seen DESC NULLS LAST, slug LIMIT $4`

func scanProject(row pgx.Row) (api.ProjectSummary, error) {
	var p api.ProjectSummary
	err := row.Scan(&p.Slug, &p.RootPath, &p.Tier, &p.Host, &p.FirstSeen, &p.LastSeen,
		&p.LiveAgents, &p.RunsToday, &p.TokensWeek)
	return p, err
}

// Projects lists projects, live ones first, then by last activity; those that
// only have items come last.
func (rd Reader) Projects(ctx context.Context, w api.ProjectWindow, limit int) ([]api.ProjectSummary, error) {
	rows, err := rd.Pool.Query(ctx, projectsSQL, w.LiveSince, w.DayStart, w.WeekStart, limit)
	if err != nil {
		return nil, err
	}
	out := []api.ProjectSummary{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Project returns one project, also one that only has items; ok is false when
// it does not exist.
func (rd Reader) Project(ctx context.Context, slug string, w api.ProjectWindow) (p api.ProjectSummary, ok bool, err error) {
	p, err = scanProject(rd.Pool.QueryRow(ctx, projectSelect+"\nWHERE p.slug = $4",
		w.LiveSince, w.DayStart, w.WeekStart, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		p = api.ProjectSummary{Slug: slug}
		err = rd.Pool.QueryRow(ctx, "SELECT EXISTS ("+itemProjects+" AND i.project = $1)", slug).Scan(&ok)
		return p, ok, err
	}
	return p, err == nil, err
}

const sessionsSQL = `SELECT id, project_slug, host_id, channel, model, harness, backend, started_at, ended_at
FROM session WHERE project_slug = $1 ORDER BY last_seen DESC LIMIT $2`

// Sessions lists a project's sessions, most recently active first.
func (rd Reader) Sessions(ctx context.Context, slug string, limit int) ([]api.Session, error) {
	rows, err := rd.Pool.Query(ctx, sessionsSQL, slug, limit)
	if err != nil {
		return nil, err
	}
	out := []api.Session{}
	for rows.Next() {
		var s api.Session
		if err := rows.Scan(&s.ID, &s.ProjectSlug, &s.HostID, &s.Channel, &s.Model, &s.Harness, &s.Backend, &s.StartedAt, &s.EndedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// The predicate on type must match run_event_tool_idx for the index to apply.
const toolSelect = `SELECT e.event_id, e.run_id, e.project_slug, e.tool, e.cmd_head, e.exit_code, e.duration_ms, e.ts
FROM run_event e WHERE e.type IN ('tool_post', 'tool_fail', 'commit') AND e.project_slug IS NOT NULL AND `

// ToolRuns lists a project's finished tool calls, newest first.
func (rd Reader) ToolRuns(ctx context.Context, slug string, limit int) ([]api.ToolRun, error) {
	return collectTools(ctx, rd.Pool, toolSelect+"e.project_slug = $1 ORDER BY e.ts DESC LIMIT $2", slug, limit)
}

// ToolRunsByID returns the finished tool calls among event ids.
func (rd Reader) ToolRunsByID(ctx context.Context, ids []string) ([]api.ToolRun, error) {
	return collectTools(ctx, rd.Pool, toolSelect+"e.event_id = ANY($1)", ids)
}

func collectTools(ctx context.Context, pool *pgxpool.Pool, q string, args ...any) ([]api.ToolRun, error) {
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []api.ToolRun{}
	for rows.Next() {
		var t api.ToolRun
		var exit *int32
		if err := rows.Scan(&t.ID, &t.RunID, &t.ProjectSlug, &t.Tool, &t.CmdHead, &exit, &t.DurationMS, &t.FinishedAt); err != nil {
			rows.Close()
			return nil, err
		}
		if exit != nil {
			n := int(*exit)
			t.ExitCode = &n
		}
		t.StartedAt = t.FinishedAt
		if t.DurationMS != nil {
			t.StartedAt = t.FinishedAt.Add(-time.Duration(*t.DurationMS) * time.Millisecond)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// sessionUsageSQL takes the calls of the session's runs as Runs counts them
// (main: the session's rows without an agent; subagent: the agent's rows), so
// its sums match the run totals. One UNION ALL arm per kind, as in Runs: an OR
// with an IN sublink cannot use an index.
const sessionUsageSQL = `SELECT coalesce(a.agent_id, ''), a.model,
	a.input_tokens + a.cache_read_tokens + a.cache_creation_tokens > $2,
	count(*), sum(a.input_tokens), sum(a.output_tokens), sum(a.cache_read_tokens), sum(a.cache_creation_tokens),
	coalesce(sum(a.cache_write_5m_tokens), 0), coalesce(sum(a.cache_write_1h_tokens), 0),
	coalesce(sum(a.cache_creation_tokens) FILTER (WHERE a.cache_write_5m_tokens IS NULL), 0)
FROM (
	SELECT a.agent_id, a.model, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_creation_tokens,
		a.cache_write_5m_tokens, a.cache_write_1h_tokens
	FROM agent_run r JOIN api_usage a ON a.agent_id = r.id
	WHERE r.session_id = $1 AND r.kind = 'subagent'
	UNION ALL
	SELECT a.agent_id, a.model, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_creation_tokens,
		a.cache_write_5m_tokens, a.cache_write_1h_tokens
	FROM api_usage a
	WHERE a.session_id = $1 AND a.agent_id IS NULL AND EXISTS (SELECT 1 FROM agent_run r WHERE r.session_id = $1 AND r.kind = 'main')
) a
GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`

// SessionUsage sums one session's calls by run, model and prompt size.
func (rd Reader) SessionUsage(ctx context.Context, session string) ([]api.UsageBucket, error) {
	rows, err := rd.Pool.Query(ctx, sessionUsageSQL, session, api.LongPrompt)
	if err != nil {
		return nil, err
	}
	out := []api.UsageBucket{}
	for rows.Next() {
		var b api.UsageBucket
		if err := rows.Scan(&b.Agent, &b.Model, &b.Long, &b.Calls, &b.Input, &b.Output, &b.CacheRead, &b.CacheWrite,
			&b.W5m, &b.W1h, &b.Unsplit); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

const usageByDaySQL = `SELECT to_char(a.ts AT TIME ZONE 'UTC', 'YYYY-MM-DD'),
	sum(a.input_tokens), sum(a.output_tokens), sum(a.cache_read_tokens), sum(a.cache_creation_tokens)
FROM api_usage a WHERE a.ts >= $1 GROUP BY 1`

// UsageByDay sums token usage per UTC day from since on. Days without usage
// are absent.
func (rd Reader) UsageByDay(ctx context.Context, since time.Time) (map[string]api.Tokens, error) {
	rows, err := rd.Pool.Query(ctx, usageByDaySQL, since)
	if err != nil {
		return nil, err
	}
	out := map[string]api.Tokens{}
	for rows.Next() {
		var day string
		var t api.Tokens
		if err := rows.Scan(&day, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite); err != nil {
			rows.Close()
			return nil, err
		}
		out[day] = t
	}
	return out, rows.Err()
}
