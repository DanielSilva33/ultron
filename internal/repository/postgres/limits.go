package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// The RETURNING flag reads the snapshot from before the insert: true when no
// newer sample of the same window exists, so the row is now the latest.
const insertLimit = `INSERT INTO limit_sample (meter, window_minutes, utilization, resets_at, sampled_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (meter, window_minutes, sampled_at) DO NOTHING
RETURNING NOT EXISTS (SELECT 1 FROM limit_sample l
	WHERE l.meter = $1 AND l.window_minutes = $2 AND l.sampled_at > $5)`

// ProjectLimits inserts samples in one transaction; a sample already stored
// is a duplicate and changes nothing.
func (p Projector) ProjectLimits(ctx context.Context, samples []domain.LimitSample) (domain.LimitsResult, error) {
	var res domain.LimitsResult
	samples = slices.Clone(samples)
	slices.SortFunc(samples, func(a, b domain.LimitSample) int {
		if c := strings.Compare(string(a.Meter), string(b.Meter)); c != 0 {
			return c
		}
		return a.WindowMinutes - b.WindowMinutes
	})
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		res = domain.LimitsResult{}
		for _, s := range samples {
			var latest bool
			err := tx.QueryRow(ctx, insertLimit, s.Meter, s.WindowMinutes, s.Utilization, s.ResetsAt, s.SampledAt).Scan(&latest)
			switch {
			case err == pgx.ErrNoRows:
				res.Duplicate++
			case err != nil:
				return fmt.Errorf("limit: %w", err)
			default:
				res.Accepted++
				res.Changed = res.Changed || latest
			}
		}
		return nil
	})
	return res, err
}

// limitsSQL walks the distinct (meter, window) keys through the index, then
// takes the newest row of each: a DISTINCT ON would read every sample kept.
// $1 is now: a window past its reset reads utilization NULL.
const limitsSQL = `WITH RECURSIVE k AS (
	(SELECT meter, window_minutes FROM limit_sample ORDER BY meter, window_minutes LIMIT 1)
	UNION ALL
	SELECT n.meter, n.window_minutes FROM k, LATERAL (
		SELECT l.meter, l.window_minutes FROM limit_sample l
		WHERE (l.meter, l.window_minutes) > (k.meter, k.window_minutes)
		ORDER BY l.meter, l.window_minutes LIMIT 1) n
)
SELECT k.meter, k.window_minutes,
	CASE WHEN s.resets_at < $1 THEN NULL ELSE s.utilization END, s.resets_at, s.sampled_at
FROM k, LATERAL (
	SELECT l.utilization, l.resets_at, l.sampled_at FROM limit_sample l
	WHERE l.meter = k.meter AND l.window_minutes = k.window_minutes
	ORDER BY l.sampled_at DESC LIMIT 1) s
ORDER BY k.meter, k.window_minutes`

// Limits reads the latest sample of every (meter, window) as of now.
func (rd Reader) Limits(ctx context.Context, now time.Time) (api.Limits, error) {
	rows, err := rd.Pool.Query(ctx, limitsSQL, now)
	if err != nil {
		return api.Limits{}, err
	}
	defer rows.Close()
	out := api.Limits{Meters: []api.LimitMeter{}}
	for rows.Next() {
		var meter string
		var w api.LimitWindow
		if err := rows.Scan(&meter, &w.Minutes, &w.Utilization, &w.ResetsAt, &w.SampledAt); err != nil {
			return api.Limits{}, err
		}
		w.SampledAt = w.SampledAt.UTC()
		if w.ResetsAt != nil {
			r := w.ResetsAt.UTC()
			w.ResetsAt = &r
		}
		n := len(out.Meters)
		if n == 0 || out.Meters[n-1].ID != meter {
			out.Meters = append(out.Meters, api.LimitMeter{ID: meter, Windows: []api.LimitWindow{}})
			n++
		}
		m := &out.Meters[n-1]
		m.Windows = append(m.Windows, w)
		if w.SampledAt.After(m.SampledAt) {
			m.SampledAt = w.SampledAt
		}
	}
	return out, rows.Err()
}
