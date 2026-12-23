package postgres

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// A message id seen again only lets its counts grow, since a transcript may
// log a call before its final usage, so a replay changes nothing; GREATEST
// skips NULL, so a re-ship fills the TTL split of a row stored without it.
// The first session/agent to report a message keeps it. The ctx columns only
// improve, and only from that owner's lines: NULL takes any method, 'none' takes 'chain', 'chain' is final, so a re-ship
// (ultron backfill) fills rows shipped without ctx and nothing clears them
// (but ResetCtx). The provenance (ctx_resolved_pm, harness_version) moves
// with ctx: written on insert and on the transition that writes ctx, so a
// final ctx keeps the harness that computed it (a missing version is filled
// by its owner, see versionFill). The version is the line's, so an edge that
// sends none (an older one) never clears it.
const upsertUsage = `INSERT INTO api_usage AS u (message_id, host_id, session_id, agent_id, model, ts,
	input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, harness, backend,
	ctx_method, ctx_system, ctx_tools, ctx_claude_md, ctx_skills, ctx_lessons, ctx_file_read, ctx_tool_output, ctx_brief, ctx_handback, ctx_assistant,
	ctx_resolved_pm, harness_version, cache_write_5m_tokens, cache_write_1h_tokens)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)
ON CONFLICT (message_id) DO UPDATE SET
	input_tokens = GREATEST(u.input_tokens, EXCLUDED.input_tokens),
	output_tokens = GREATEST(u.output_tokens, EXCLUDED.output_tokens),
	cache_creation_tokens = GREATEST(u.cache_creation_tokens, EXCLUDED.cache_creation_tokens),
	cache_read_tokens = GREATEST(u.cache_read_tokens, EXCLUDED.cache_read_tokens),
	cache_write_5m_tokens = GREATEST(u.cache_write_5m_tokens, EXCLUDED.cache_write_5m_tokens),
	cache_write_1h_tokens = GREATEST(u.cache_write_1h_tokens, EXCLUDED.cache_write_1h_tokens),
	ctx_method = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_method ELSE u.ctx_method END,
	ctx_system = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_system ELSE u.ctx_system END,
	ctx_tools = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_tools ELSE u.ctx_tools END,
	ctx_claude_md = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_claude_md ELSE u.ctx_claude_md END,
	ctx_skills = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_skills ELSE u.ctx_skills END,
	ctx_lessons = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_lessons ELSE u.ctx_lessons END,
	ctx_file_read = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_file_read ELSE u.ctx_file_read END,
	ctx_tool_output = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_tool_output ELSE u.ctx_tool_output END,
	ctx_brief = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_brief ELSE u.ctx_brief END,
	ctx_handback = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_handback ELSE u.ctx_handback END,
	ctx_assistant = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_assistant ELSE u.ctx_assistant END,
	ctx_resolved_pm = CASE WHEN ` + ctxBetter + ` THEN EXCLUDED.ctx_resolved_pm ELSE u.ctx_resolved_pm END,
	harness_version = CASE WHEN ` + ctxBetter + ` THEN COALESCE(EXCLUDED.harness_version, u.harness_version)
		WHEN ` + versionFill + ` THEN EXCLUDED.harness_version ELSE u.harness_version END
WHERE EXCLUDED.input_tokens > u.input_tokens OR EXCLUDED.output_tokens > u.output_tokens
	OR EXCLUDED.cache_creation_tokens > u.cache_creation_tokens OR EXCLUDED.cache_read_tokens > u.cache_read_tokens
	OR EXCLUDED.cache_write_5m_tokens > u.cache_write_5m_tokens OR EXCLUDED.cache_write_1h_tokens > u.cache_write_1h_tokens
	OR u.cache_write_5m_tokens IS NULL AND EXCLUDED.cache_write_5m_tokens IS NOT NULL
	OR ` + ctxBetter + ` OR ` + versionFill + `
RETURNING xmax = 0`

// ownLine: the line comes from the row's owner (same session and agent),
// not from a copy a resumed session or another agent ships.
// TODO(multi-host): ownLine ignores host_id; add u.host_id = EXCLUDED.host_id
// when a second host ships usage.
const ownLine = `u.session_id = EXCLUDED.session_id AND u.agent_id IS NOT DISTINCT FROM EXCLUDED.agent_id`

// ctxBetter is owner-gated: a copy never moves ctx or its
// provenance, so the version stays that of the harness that computed it.
const ctxBetter = `(` + ownLine + ` AND (EXCLUDED.ctx_method IS NOT NULL AND u.ctx_method IS NULL
		OR EXCLUDED.ctx_method = 'chain' AND u.ctx_method = 'none'))`

// versionFill gives a row stored without a version (by an older edge) the one
// its own transcript line carries: the same line and harness that computed
// its ctx. The share stays: it moves with ctx only.
const versionFill = `(u.harness_version IS NULL AND EXCLUDED.harness_version IS NOT NULL AND ` + ownLine + `)`

// ctxArgs is ctx_method, the ten classes and ctx_resolved_pm; a nil or
// 'none' ctx leaves the classes and the share NULL.
func ctxArgs(c *domain.Ctx) []any {
	out := make([]any, 2+domain.NumCtxClasses)
	if c == nil {
		return out
	}
	out[0] = string(c.Method)
	if c.Method == domain.CtxChain {
		for i, n := range c.N {
			out[1+i] = n
		}
		if c.ResolvedPM != nil {
			out[1+domain.NumCtxClasses] = *c.ResolvedPM
		}
	}
	return out
}

// ProjectUsage writes usage rows in one transaction, in message id order so
// concurrent hosts lock rows in one order. Accepted counts new message ids.
func (p Projector) ProjectUsage(ctx context.Context, host, hostKind string, rows []domain.UsageRow) (domain.IngestResult, error) {
	var res domain.IngestResult
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b domain.UsageRow) int { return strings.Compare(a.MessageID, b.MessageID) })
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		var seen *time.Time
		for _, r := range rows {
			if seen == nil || r.TS.After(*seen) {
				ts := r.TS
				seen = &ts
			}
		}
		if _, err := tx.Exec(ctx, upsertHost, host, hostKind, seen); err != nil {
			return fmt.Errorf("host: %w", err)
		}
		batch := &pgx.Batch{}
		inserted := make([]*bool, len(rows))
		for i, r := range rows {
			b := new(bool)
			inserted[i] = b
			args := append([]any{r.MessageID, host, r.Session, nz(r.Agent), r.Model, r.TS,
				r.Input, r.Output, r.CacheCreation, r.CacheRead, harnessOf(r.Harness), nz(string(r.Backend))}, ctxArgs(r.Ctx)...)
			args = append(args, nz(r.HarnessVersion))
			if s := r.CacheSplit; s != nil {
				args = append(args, s.W5m, s.W1h)
			} else {
				args = append(args, nil, nil)
			}
			batch.Queue(upsertUsage, args...).QueryRow(func(row pgx.Row) error {
				err := row.Scan(b)
				if err == pgx.ErrNoRows {
					return nil
				}
				return err
			})
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("usage: %w", err)
		}
		var fresh []domain.UsageRow
		for i, b := range inserted {
			if *b {
				res.Accepted++
				res.NewIDs = append(res.NewIDs, rows[i].MessageID)
				fresh = append(fresh, rows[i])
			} else {
				res.Duplicate++
			}
		}
		var err error
		res.Notices, err = p.gauge(ctx, tx, fresh)
		return err
	})
	if err != nil {
		res.Notices = nil
	}
	return res, err
}

// gauge folds the new calls of main sessions into each session's ctx_gauge
// in call order and stores the crossings. Only a first insert
// counts: a replay or a later line of the same call raises nothing. A call
// that arrives after a later one of its session is folded in arrival order.
func (p Projector) gauge(ctx context.Context, tx pgx.Tx, rows []domain.UsageRow) ([]domain.CtxNotice, error) {
	if !p.Gauge.On() {
		return nil, nil
	}
	rows = slices.DeleteFunc(rows, func(r domain.UsageRow) bool { return r.Agent != "" })
	if len(rows) == 0 {
		return nil, nil
	}
	slices.SortFunc(rows, func(a, b domain.UsageRow) int {
		return cmp.Or(strings.Compare(a.Session, b.Session), a.TS.Compare(b.TS), strings.Compare(a.MessageID, b.MessageID))
	})
	var sessions []string
	for _, r := range rows {
		if len(sessions) == 0 || sessions[len(sessions)-1] != r.Session {
			sessions = append(sessions, r.Session)
		}
	}
	// FOR UPDATE locks no row for a new session: insert it first, so a
	// concurrent batch of the same session waits for this one.
	if _, err := tx.Exec(ctx, `INSERT INTO ctx_gauge (session_id, armed)
		SELECT s, true FROM unnest($1::text[]) s ON CONFLICT (session_id) DO NOTHING`, sessions); err != nil {
		return nil, fmt.Errorf("ctx gauge: %w", err)
	}
	armed := map[string]bool{}
	q, err := tx.Query(ctx, `SELECT session_id, armed FROM ctx_gauge WHERE session_id = ANY($1) ORDER BY session_id FOR UPDATE`, sessions)
	if err != nil {
		return nil, fmt.Errorf("ctx gauge: %w", err)
	}
	var sid string
	var a bool
	if _, err := pgx.ForEachRow(q, []any{&sid, &a}, func() error { armed[sid] = a; return nil }); err != nil {
		return nil, fmt.Errorf("ctx gauge: %w", err)
	}
	var out []domain.CtxNotice
	batch := &pgx.Batch{}
	state := map[string]bool{}
	for _, r := range rows {
		cur, known := state[r.Session]
		if !known {
			cur = true
			if v, ok := armed[r.Session]; ok {
				cur = v
			}
		}
		n, next := p.Gauge.Step(cur, domain.CallCtx(r))
		state[r.Session] = next
		if n {
			c := domain.CtxNotice{MessageID: r.MessageID, Session: r.Session, TS: r.TS, Ctx: domain.CallCtx(r), Threshold: p.Gauge.Threshold}
			out = append(out, c)
			batch.Queue(`INSERT INTO ctx_notice (message_id, session_id, ts, ctx_tokens, threshold)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT (message_id) DO NOTHING`, c.MessageID, c.Session, c.TS, c.Ctx, c.Threshold)
		}
	}
	for _, s := range sessions {
		batch.Queue(`INSERT INTO ctx_gauge (session_id, armed) VALUES ($1, $2)
			ON CONFLICT (session_id) DO UPDATE SET armed = EXCLUDED.armed, updated_at = now()`, s, state[s])
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("ctx gauge: %w", err)
	}
	return out, nil
}

// ResetCtx turns the ctx of every row computed under harness version back to
// NULL, so a re-ship (ultron backfill --session) recomputes it: the
// repair for a hash drift that stayed 'chain'. The version and token counts
// stay. dryRun counts the rows by ctx_method and writes nothing.
func (p Projector) ResetCtx(ctx context.Context, version string, dryRun bool) (map[string]int64, error) {
	out := map[string]int64{}
	if dryRun {
		rows, err := p.Pool.Query(ctx, `SELECT ctx_method, count(*) FROM api_usage
			WHERE harness_version = $1 AND ctx_method IS NOT NULL GROUP BY 1`, version)
		if err != nil {
			return nil, err
		}
		var m string
		var n int64
		_, err = pgx.ForEachRow(rows, []any{&m, &n}, func() error { out[m] = n; return nil })
		return out, err
	}
	rows, err := p.Pool.Query(ctx, `WITH r AS (
		UPDATE api_usage AS u SET ctx_method = NULL, ctx_system = NULL, ctx_tools = NULL, ctx_claude_md = NULL,
			ctx_skills = NULL, ctx_lessons = NULL, ctx_file_read = NULL, ctx_tool_output = NULL, ctx_brief = NULL,
			ctx_handback = NULL, ctx_assistant = NULL, ctx_resolved_pm = NULL
		FROM (SELECT message_id, ctx_method FROM api_usage WHERE harness_version = $1 AND ctx_method IS NOT NULL FOR UPDATE) o
		WHERE u.message_id = o.message_id
		RETURNING o.ctx_method)
		SELECT ctx_method, count(*) FROM r GROUP BY 1`, version)
	if err != nil {
		return nil, err
	}
	var m string
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&m, &n}, func() error { out[m] = n; return nil })
	return out, err
}
