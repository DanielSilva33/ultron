package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Reaper marks runs that stopped without a stop event (SIGKILL sends none).
type Reaper struct{ Pool *pgxpool.Pool }

// sessionEnded: the run's session ended at or after its last activity (a
// resumed session moves past its old end).
const sessionEnded = `EXISTS (SELECT 1 FROM session s WHERE s.id = r.session_id AND s.ended_at >= r.last_seen)`

// reapable is the reaper's predicate on a running run r, with the quiet and
// open-tool cutoffs as SQL params. Quiet counts hook events (last_seen) and
// the run's API calls (transcript movement). An open tool call is a
// PreToolUse with no Post/Failure/denial for its tool_use id; a pending
// permission prompt is one too (the projector closes it as denied at turn end).
func reapable(quiet, openTool string) string {
	return fmt.Sprintf(`(r.last_seen < %[1]s
	AND NOT EXISTS (SELECT 1 FROM api_usage a WHERE r.kind = 'subagent' AND a.agent_id = r.id AND a.ts >= %[1]s)
	AND NOT EXISTS (SELECT 1 FROM api_usage a WHERE r.kind = 'main' AND a.session_id = r.session_id
		AND a.agent_id IS NULL AND a.ts >= %[1]s)
	AND NOT EXISTS (SELECT 1 FROM run_event p WHERE p.run_id = r.id AND p.ts >= %[2]s AND p.type = 'tool_pre'
		AND p.tool_use IS NOT NULL AND NOT EXISTS (SELECT 1 FROM run_event q WHERE q.tool_use = p.tool_use
			AND q.run_id = r.id AND q.type IN ('tool_post', 'tool_fail', 'commit', 'tool_denied')))
	OR %[3]s)`, quiet, openTool, sessionEnded)
}

// reapSQL keeps (status_at, status_event), so the projector lets any newer
// event revive the run. idle waits for a human and is never reaped. A run a
// batch holds is active: it is skipped, and judged again on the next tick.
var reapSQL = `WITH w AS (
	SELECT r.id FROM agent_run r WHERE r.status = 'running' AND ` + reapable("$1", "$2") + `
	ORDER BY r.id FOR NO KEY UPDATE OF r SKIP LOCKED
)
UPDATE agent_run r SET status = 'killed', ended_at = r.last_seen FROM w WHERE r.id = w.id
RETURNING r.id, NOT ` + sessionEnded

// linkRunsSQL links the runs whose item was created while their last event
// was still in an open transaction: neither side saw the other. A locked
// run waits for the next tick.
const linkRunsSQL = `WITH w AS (
	SELECT r.id, i.id AS item FROM agent_run r JOIN item i ON i.id = r.item_ref
	WHERE r.item_ref IS NOT NULL AND r.item_id IS NULL
	ORDER BY r.id FOR NO KEY UPDATE OF r SKIP LOCKED
)
UPDATE agent_run r SET item_id = w.item FROM w WHERE r.id = w.id RETURNING r.id`

// Reap links the runs still without their item's row, then kills what
// reapSQL selects; a second call with the same cutoffs is a
// no-op. A run both quiet and orphaned counts as session_ended.
func (rp Reaper) Reap(ctx context.Context, c domain.ReapCutoffs) (domain.ReapResult, error) {
	var res domain.ReapResult
	rows, err := rp.Pool.Query(ctx, linkRunsSQL)
	if err != nil {
		return res, err
	}
	if res.Linked, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return res, err
	}
	rows, err = rp.Pool.Query(ctx, reapSQL, c.Quiet, c.OpenTool)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var inactive bool
		if err := rows.Scan(&id, &inactive); err != nil {
			return res, err
		}
		res.IDs = append(res.IDs, id)
		if inactive {
			res.Inactive++
		} else {
			res.SessionEnded++
		}
	}
	slices.Sort(res.IDs)
	return res, rows.Err()
}
