package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// WriteSweep is Write with the sweep's reads in the same transaction. They
// lock no run, so the lock order stays Write's; a second brain waits for the
// item lock, then reads what the first one left.
func (p Item) WriteSweep(ctx context.Context, fn func(domain.SweepTx) error) error {
	return p.Write(ctx, func(tx domain.ItemTx) error { return fn(tx.(*itemTx)) })
}

// leaseHeld: window minutes of the Claude plan were at hold or more at some
// time in the lease of w: a sample inside it, or the last one before it when
// its window was still open. Samples stop with the agents, so the second is
// the common case. Both ride limit_sample_latest_idx.
func leaseHeld(minutes int, hold string) string {
	return fmt.Sprintf(`(%[2]s > 0 AND (EXISTS (SELECT 1 FROM limit_sample l
		WHERE l.meter = '%[3]s' AND l.window_minutes = %[1]d AND l.sampled_at > w.updated_at
			AND l.sampled_at <= w.updated_at + $2::interval AND l.resets_at > l.sampled_at AND l.utilization >= %[2]s)
	OR coalesce((SELECT l.utilization >= %[2]s AND l.resets_at > w.updated_at FROM limit_sample l
		WHERE l.meter = '%[3]s' AND l.window_minutes = %[1]d AND l.sampled_at <= w.updated_at
		ORDER BY l.sampled_at DESC LIMIT 1), false)))`, minutes, hold, domain.MeterAnthropicPlan)
}

// leaseStart is where the last lease began, in leaseSQL's parameters.
const leaseStart = `($1::timestamptz - $2::interval)`

// aheadOK is how far the hook's clock may run ahead of the database's before
// status running stops counting by itself, as maxClockAhead of a limit sample.
const aheadOK = `interval '5 minutes'`

// runSeen is when run r was last seen by the database's clock, never past
// last_seen: ingest takes an event dated up to a day ahead, and that one pins
// last_seen until its time comes, so every event since the cutoff counts, each
// no later than its receipt. NULL: last_seen is ahead and no event says when
// it came. A subagent's event moves its main run too, so a main run reads its
// whole session and a subagent only itself. Rides run_event_run_ts_idx; a run
// quiet since the cutoff reads its last event only.
func runSeen(since string) string {
	newest := func(run string) string {
		return fmt.Sprintf(`(SELECT max(LEAST(e.ts, e.ingested_at)) FROM run_event e
		WHERE e.run_id = %s AND e.ts BETWEEN LEAST(r.last_seen, %s) AND r.last_seen)`, run, since)
	}
	return `coalesce(CASE r.kind WHEN 'main' THEN (SELECT max(` + newest("x.id") + `) FROM agent_run x WHERE x.session_id = r.session_id)
		ELSE ` + newest("r.id") + ` END, CASE WHEN r.last_seen <= now() THEN r.last_seen END)`
}

var (
	// The runs come from agent_run_item_idx, the claim from
	// item_event_item_idx, the newest posted verdict from gate_head_item_idx:
	// a red one moves no item, so only its post shows it. A running run counts
	// however long it is silent (the reaper ends it), unless its last_seen is a
	// wrong clock's. A run last seen before the claim is an older round and
	// explains nothing.
	leaseSQL = `WITH w AS MATERIALIZED (
	SELECT id, updated_at, lane_until FROM item WHERE state = 'running' AND updated_at <= ` + leaseStart + `
	ORDER BY updated_at, id LIMIT $3
)
SELECT w.id,
	EXISTS (SELECT 1 FROM agent_run r WHERE r.item_id = w.id AND ` + runSeen(leaseStart) + ` >
			CASE WHEN r.status = 'running' THEN LEAST(r.last_seen - ` + aheadOK + `, ` + leaseStart + `) ELSE ` + leaseStart + ` END
		AND NOT ` + orchestrates + `)
	OR coalesce((SELECT h.at > ` + leaseStart + ` FROM gate_head h WHERE h.item_id = w.id ORDER BY h.id DESC LIMIT 1), false),
	coalesce((SELECT r.status FROM agent_run r WHERE r.item_id = w.id AND NOT ` + orchestrates + `
		AND ` + runSeen(leaseStart) + ` >= (SELECT max(e.at) FROM item_event e WHERE e.item_id = w.id AND e.op = 'claim')
		ORDER BY ` + runSeen(leaseStart) + ` DESC, r.id DESC LIMIT 1), ''),
	` + leaseHeld(300, "$4::float8") + ` OR ` + leaseHeld(10080, "$5::float8") + `,
	coalesce(w.lane_until > $1 AND (SELECT e.data->>'holder' FROM item_event e WHERE e.item_id = w.id AND e.op = 'claim'
		ORDER BY e.seq DESC LIMIT 1) ~ '` + domain.LaneHolderPattern + `', false)
FROM w ORDER BY w.updated_at, w.id`

	// A second block in a row is the operator's: it must not fill the batch.
	transientDueSQL = `SELECT id FROM item WHERE state = 'blocked' AND block_kind = 'transient'
	AND run_after <= $1 AND block_count < $2 ORDER BY run_after, id LIMIT $3`
)

// Lapsed turns the JIT off for its transaction: the planner prices leaseSQL as
// if every run were a main one, and compiling it takes longer than running it.
func (w *itemTx) Lapsed(ctx context.Context, c domain.LeaseCheck) ([]domain.Lapse, error) {
	if _, err := w.tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return nil, err
	}
	rows, err := w.tx.Query(ctx, leaseSQL, c.At, c.Lease, c.Limit, c.Hold5h, c.Hold7d)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (l domain.Lapse, err error) {
		return l, row.Scan(&l.ItemID, &l.Live, &l.LastRun, &l.Held, &l.Lane)
	})
}

func (w *itemTx) TransientDue(ctx context.Context, at time.Time, limit int) ([]string, error) {
	rows, err := w.tx.Query(ctx, transientDueSQL, at, domain.BlockRepeat, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
