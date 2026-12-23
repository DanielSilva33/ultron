package postgres

import (
	"context"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// A sample at or past its own reset describes a window that is over.
const meterSamplesSQL = `SELECT l.sampled_at, l.utilization, l.resets_at FROM limit_sample l
WHERE l.meter = $1 AND l.window_minutes = $2 AND l.sampled_at >= $3 AND l.resets_at > l.sampled_at
ORDER BY l.sampled_at DESC LIMIT $4`

// MeterSamples reads the newest max samples of one (meter, window) from
// since on, oldest first.
func (rd Reader) MeterSamples(ctx context.Context, m domain.Meter, minutes int, since time.Time, max int) ([]domain.LimitSample, error) {
	rows, err := rd.Pool.Query(ctx, meterSamplesSQL, m, minutes, since, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.LimitSample{}
	for rows.Next() {
		s := domain.LimitSample{Meter: m, WindowMinutes: minutes}
		var resets time.Time
		if err := rows.Scan(&s.SampledAt, &s.Utilization, &resets); err != nil {
			return nil, err
		}
		s.SampledAt, resets = s.SampledAt.UTC(), resets.UTC()
		s.ResetsAt = &resets
		out = append(out, s)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

// Calls billed to the Anthropic plan: Claude Code on the vendor backend (a
// NULL backend predates the label). width_bucket numbers the interval
// between two cuts from 1.
const meterUsageSQL = `SELECT width_bucket(a.ts, $1::timestamptz[]), a.model, count(*),
	sum(a.input_tokens), sum(a.output_tokens), sum(a.cache_read_tokens),
	sum(COALESCE(a.cache_write_5m_tokens, 0)), sum(COALESCE(a.cache_write_1h_tokens, 0)),
	sum(CASE WHEN a.cache_write_5m_tokens IS NULL THEN a.cache_creation_tokens ELSE 0 END)
FROM api_usage a
WHERE a.ts >= $2 AND a.ts < $3 AND a.harness = 'claude-code' AND COALESCE(a.backend, 'anthropic') = 'anthropic'
GROUP BY 1, 2 ORDER BY 1, 2`

// MeterUsage sums the Anthropic-plan calls between each pair of consecutive
// cuts (ascending) per model. Buckets without a call are absent.
func (rd Reader) MeterUsage(ctx context.Context, cuts []time.Time) ([]api.MeterBucket, error) {
	out := []api.MeterBucket{}
	if len(cuts) < 2 {
		return out, nil
	}
	rows, err := rd.Pool.Query(ctx, meterUsageSQL, cuts, cuts[0], cuts[len(cuts)-1])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b api.MeterBucket
		if err := rows.Scan(&b.Bucket, &b.Model, &b.Calls, &b.Input, &b.Output, &b.CacheRead, &b.W5m, &b.W1h, &b.Unsplit); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
