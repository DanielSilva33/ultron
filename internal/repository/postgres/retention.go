package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Retention deletes rows past their retention window.
type Retention struct{ Pool *pgxpool.Pool }

// sweepLimitSQL deletes at most $2 samples older than $1. It walks the
// (meter, window) keys as limitsSQL does and range-scans each key's
// sampled_at through limit_sample_latest_idx: the index leads with meter, so
// a bare sampled_at predicate could not use it, and the handful of keys makes
// a second index on sampled_at pure write cost. Rows are never updated, so
// the ctid picked by the InitPlan is the row deleted.
const sweepLimitSQL = `WITH RECURSIVE k AS (
	(SELECT meter, window_minutes FROM limit_sample ORDER BY meter, window_minutes LIMIT 1)
	UNION ALL
	SELECT n.meter, n.window_minutes FROM k, LATERAL (
		SELECT l.meter, l.window_minutes FROM limit_sample l
		WHERE (l.meter, l.window_minutes) > (k.meter, k.window_minutes)
		ORDER BY l.meter, l.window_minutes LIMIT 1) n
)
DELETE FROM limit_sample WHERE ctid = ANY(ARRAY(
	SELECT o.ctid FROM k, LATERAL (
		SELECT l.ctid FROM limit_sample l
		WHERE l.meter = k.meter AND l.window_minutes = k.window_minutes AND l.sampled_at < $1
		LIMIT $2) o
	LIMIT $2))`

// SweepLimitSamples deletes one batch of samples sampled before cutoff and
// returns how many went; fewer than limit means none is left.
func (r Retention) SweepLimitSamples(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	tag, err := r.Pool.Exec(ctx, sweepLimitSQL, cutoff, limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
