// Package retention deletes rows past their retention window. It runs inside the
// brain on a ticker; every pass is idempotent.
package retention

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// SweepFunc deletes at most limit rows older than cutoff as ultron_app;
// fewer than limit means none is left.
type SweepFunc func(ctx context.Context, cutoff time.Time, limit int) (int64, error)

const (
	DefaultBatch      = 1000
	DefaultMaxBatches = 100
)

type Service struct {
	Table string // zero: limit_sample; names the log line only
	Sweep SweepFunc
	Log   *slog.Logger
	Now   func() time.Time
	Keep  time.Duration // zero: domain.LimitSampleRetention
	Batch int           // zero: DefaultBatch
	// MaxBatches bounds one pass; the next tick resumes. Zero: DefaultMaxBatches.
	MaxBatches int
}

// Pass deletes rows older than Keep in batches until a batch comes back
// short, and logs one line: info when it deleted something, debug otherwise,
// error on failure.
func (s Service) Pass(ctx context.Context) (int64, error) {
	start := time.Now()
	keep, batch, maxBatches := s.Keep, s.Batch, s.MaxBatches
	if keep <= 0 {
		keep = domain.LimitSampleRetention
	}
	if batch <= 0 {
		batch = DefaultBatch
	}
	if maxBatches <= 0 {
		maxBatches = DefaultMaxBatches
	}
	cutoff := s.Now().UTC().Add(-keep)
	var deleted int64
	var err error
	batches := 0
	for batches < maxBatches && ctx.Err() == nil {
		var n int64
		n, err = s.Sweep(ctx, cutoff, batch)
		deleted += n
		batches++
		if err != nil || n < int64(batch) {
			break
		}
	}
	attrs := []any{"table", cmp.Or(s.Table, "limit_sample"), "cutoff", cutoff, "deleted", deleted, "batches", batches,
		"duration_ms", time.Since(start).Milliseconds()}
	switch {
	case err != nil:
		s.Log.Error("retention_pass", append(attrs, "error", err.Error())...)
	case deleted == 0:
		s.Log.Debug("retention_pass", attrs...)
	default:
		s.Log.Info("retention_pass", attrs...)
	}
	return deleted, err
}

// Run passes once at start, then on every tick until ctx ends: a brain
// restarted more often than the tick would otherwise never sweep. A failed
// pass is logged and retried at the next tick.
func (s Service) Run(ctx context.Context, ticks <-chan time.Time) {
	_, _ = s.Pass(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			_, _ = s.Pass(ctx)
		}
	}
}
