// Package reaper marks runs that died without a stop event as killed. It runs
// inside the brain on a ticker; every pass is idempotent.
package reaper

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Store applies one pass as ultron_app.
type Store interface {
	Reap(ctx context.Context, c domain.ReapCutoffs) (domain.ReapResult, error)
}

// Notifier hears about the runs a pass killed or linked (the stream feed). It must not
// block.
type Notifier interface {
	Committed(runs, toolEvents []string)
}

const maxLoggedIDs = 20

type Service struct {
	Store  Store
	Notify Notifier // nil: nobody listens
	Log    *slog.Logger
	Now    func() time.Time
	After  time.Duration // zero: domain.DefaultReapAfter
	// OpenToolAfter bounds how long an open tool call shields a quiet run;
	// zero: domain.DefaultReapOpenToolAfter.
	OpenToolAfter time.Duration
}

// Pass kills the runs quiet for After (with no tool call open for less than
// OpenToolAfter), or orphaned by their session, and logs
// one line: info when it killed or linked something, debug otherwise, error on failure.
func (s Service) Pass(ctx context.Context) (domain.ReapResult, error) {
	start := time.Now()
	after := s.After
	if after <= 0 {
		after = domain.DefaultReapAfter
	}
	openTool := s.OpenToolAfter
	if openTool <= 0 {
		openTool = domain.DefaultReapOpenToolAfter
	}
	now := s.Now().UTC()
	c := domain.ReapCutoffs{Quiet: now.Add(-after), OpenTool: now.Add(-openTool)}
	res, err := s.Store.Reap(ctx, c)
	attrs := []any{"cutoff", c.Quiet, "open_tool_cutoff", c.OpenTool, "killed", len(res.IDs), "inactive", res.Inactive,
		"session_ended", res.SessionEnded, "linked", len(res.Linked), "duration_ms", time.Since(start).Milliseconds()}
	switch {
	case err != nil:
		s.Log.Error("reaper_pass", append(attrs, "error", err.Error())...)
		return res, err
	case len(res.IDs)+len(res.Linked) == 0:
		s.Log.Debug("reaper_pass", attrs...)
		return res, nil
	}
	s.Log.Info("reaper_pass", append(attrs, "runs", res.IDs[:min(len(res.IDs), maxLoggedIDs)])...)
	if s.Notify != nil {
		s.Notify.Committed(slices.Concat(res.IDs, res.Linked), nil)
	}
	return res, nil
}

// Run passes on every tick until ctx ends. A failed pass is logged and
// retried at the next tick.
func (s Service) Run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			_, _ = s.Pass(ctx)
		}
	}
}
