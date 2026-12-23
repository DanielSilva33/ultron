package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// A backfill's event is dated from a transcript, so it is no evidence. Its id
// is edge.Synthesize's hash of the run and the hook, never a hook's own id.
const (
	backfillEvent = `(e.hook IN ('SessionStart', 'SessionEnd', 'SubagentStart', 'SubagentStop', '` + domain.BackfillEndHook + `')
	AND e.event_id = encode(substring(sha256('backfill\000'::bytea || convert_to(e.session_id, 'UTF8') || '\000'::bytea ||
	convert_to(CASE WHEN e.run_id = e.session_id THEN '' ELSE e.run_id END, 'UTF8') || '\000'::bytea ||
	convert_to(e.hook, 'UTF8') || '\000'::bytea || convert_to(e.hook, 'UTF8') || '\000'::bytea) FOR 16), 'hex'))`

	runStartsSQL = `WITH ev AS MATERIALIZED (
	SELECT e.run_id, e.session_id, e.hook, e.ts, ` + backfillEvent + ` AS filled FROM run_event e WHERE e.run_id IS NOT NULL
), own AS (
	SELECT run_id, min(ts) FILTER (WHERE hook = 'SubagentStart') AS start, min(ts) AS first FROM ev WHERE NOT filled GROUP BY run_id
), filled AS MATERIALIZED (
	SELECT run_id, session_id, ts FROM ev WHERE filled AND hook IN ('SessionStart', 'SubagentStart')
), call AS (
	SELECT agent_id, min(ts) AS ts FROM api_usage WHERE agent_id IS NOT NULL GROUP BY agent_id
)
SELECT r.id, r.started_at, own.start, own.first, call.ts, EXISTS (
	SELECT FROM filled f WHERE f.session_id = r.session_id AND f.ts = r.started_at AND f.run_id <> r.id)
FROM agent_run r LEFT JOIN own ON own.run_id = r.id LEFT JOIN call ON call.agent_id = r.id
WHERE r.kind = 'subagent' ORDER BY r.id`

	// A backfill's SessionStart is its session's own first line.
	predatedSQL = `WITH ev AS MATERIALIZED (
	SELECT e.session_id, e.project_slug, e.ts FROM run_event e
	WHERE NOT ` + backfillEvent + ` OR e.run_id = e.session_id AND e.hook = 'SessionStart'
), s AS (SELECT session_id, min(ts) - $1::interval AS ts FROM ev GROUP BY session_id
), p AS (SELECT project_slug, min(ts) - $1::interval AS ts FROM ev GROUP BY project_slug)
SELECT (SELECT count(*) FROM session x JOIN s ON s.session_id = x.id WHERE x.started_at < s.ts),
	(SELECT count(*) FROM agent_run x JOIN s ON s.session_id = x.id WHERE x.kind = 'main' AND x.started_at < s.ts),
	(SELECT count(*) FROM project x JOIN p ON p.project_slug = x.slug WHERE x.first_seen < p.ts)`

	moveStartsSQL = `UPDATE agent_run r SET started_at = m.new
FROM unnest($1::text[], $2::timestamptz[], $3::timestamptz[]) AS m (id, old, new)
WHERE r.id = m.id AND r.kind = 'subagent' AND r.started_at = m.old`
)

// RunStarts reads every subagent run. It scans: only an operator's repair and
// a doctor ask.
func (r Reader) RunStarts(ctx context.Context) ([]domain.RunStart, error) {
	rows, err := r.Pool.Query(ctx, runStartsSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.RunStart])
}

// Predated scans like RunStarts, for the same callers.
func (r Reader) Predated(ctx context.Context, slack time.Duration) (p domain.Predated, err error) {
	err = r.Pool.QueryRow(ctx, predatedSQL, slack).Scan(&p.Sessions, &p.MainRuns, &p.Projects)
	return p, err
}

// MoveStarts moves the runs still at their old start, all in one transaction.
func (p Projector) MoveStarts(ctx context.Context, moves []domain.StartMove) (n int, err error) {
	ids, from, to := make([]string, len(moves)), make([]time.Time, len(moves)), make([]time.Time, len(moves))
	for i, m := range moves {
		ids[i], from[i], to[i] = m.Run, m.From, m.To
	}
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockRunsSQL, ids, nil, nil); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, moveStartsSQL, ids, from, to)
		n = int(tag.RowsAffected())
		return err
	})
	return n, err
}
