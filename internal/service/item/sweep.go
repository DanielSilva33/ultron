package item

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// sweepBatch bounds each list of one pass; the rest waits for the next tick.
const sweepBatch = 50

// SweepStore is repository/postgres.Item.
type SweepStore interface {
	WriteSweep(ctx context.Context, fn func(domain.SweepTx) error) error
}

// Sweeper makes the moves no caller makes: it renews or ends the claims
// whose lease ran out and lifts the transient blocks whose time has come.
// One value runs in one goroutine; two brains take turns on the item lock.
type Sweeper struct {
	Store  SweepStore
	Log    *slog.Logger
	Now    func() time.Time // nil: time.Now
	Lease  time.Duration    // 0: claims never run out
	Hold7d float64          // percent; 0: no weekly hold
	// Grace is how long no claim ends after a start, or after a gap in the
	// ticks (the host slept): the brain did not hear the runs meanwhile, and
	// the reaper may have just killed a live one.
	Grace time.Duration
	// Every is the time between two ticks. A gap is Grace or two ticks,
	// the longer: with one tick every tick would look like a gap.
	Every time.Duration

	last, since time.Time
}

// Pass sweeps once and logs one line.
func (s *Sweeper) Pass(ctx context.Context) (res domain.SweepResult, err error) {
	at := Service{Now: s.Now}.now()
	if s.last.IsZero() || at.Sub(s.last) >= max(s.Grace, 2*s.Every) {
		s.since = at
	}
	s.last = at
	start := time.Now()
	leases := s.Lease > 0 && at.Sub(s.since) >= s.Grace
	err = s.Store.WriteSweep(ctx, func(tx domain.SweepTx) error {
		res = domain.SweepResult{}
		if leases {
			if err := s.leases(ctx, tx, at, &res); err != nil {
				return err
			}
		}
		due, err := tx.TransientDue(ctx, at, sweepBatch)
		if err != nil {
			return err
		}
		for _, id := range due {
			it, moved, err := try(ctx, tx, id, domain.OpUnblock, at)
			if err == nil && moved {
				res.Unblocked = append(res.Unblocked, id)
				_, err = Settle(ctx, tx, it, at)
			}
			if err != nil {
				return err
			}
		}
		over, err := tx.IdeasOver(ctx, sweepBatch)
		if err != nil {
			return err
		}
		for _, id := range over {
			if _, moved, err := try(ctx, tx, id, domain.OpDone, at); err != nil {
				return err
			} else if moved {
				res.Closed = append(res.Closed, id)
			}
		}
		return nil
	})
	attrs := []any{"leases", leases, "renewed", res.Renewed, "paused", res.Paused, "expired", res.Expired,
		"blocked", res.Blocked, "unblocked", res.Unblocked, "closed", res.Closed, "refused", res.Refused, "duration_ms", time.Since(start).Milliseconds()}
	switch {
	case errors.Is(err, domain.ErrItemBusy):
		s.Log.Warn("item_sweep", "error", err.Error())
	case err != nil:
		s.Log.Error("item_sweep", "error", err.Error())
	case len(res.Refused) > 0:
		s.Log.Warn("item_sweep", attrs...)
	case res.Moved() == 0:
		s.Log.Debug("item_sweep", attrs...)
	default:
		s.Log.Info("item_sweep", attrs...)
	}
	if err != nil {
		return domain.SweepResult{}, err
	}
	return res, nil
}

func (s *Sweeper) leases(ctx context.Context, tx domain.SweepTx, at time.Time, res *domain.SweepResult) error {
	lapsed, err := tx.Lapsed(ctx, domain.LeaseCheck{At: at, Lease: s.Lease, Hold5h: domain.LeaseHold5h, Hold7d: s.Hold7d, Limit: sweepBatch})
	if err != nil {
		return err
	}
	for _, l := range lapsed {
		op, pause := l.Verdict()
		if op == domain.OpExpire { // a session's idea: with a card it was planned, and is not worked on again
			_, planned, err := try(ctx, tx, l.ItemID, domain.OpPlan, at)
			if err != nil {
				return err
			}
			if planned {
				continue
			}
		}
		it, err := tx.Apply(ctx, domain.ItemEvent{ItemID: l.ItemID, Op: op, By: domain.PrincipalBrain, Channel: brainChannel, At: at,
			Data: domain.ItemData{LeaseS: int64(s.Lease / time.Second), Pause: pause}})
		// One such row must not hold every other claim and block.
		if errors.Is(err, domain.ErrItemConflict) || errors.Is(err, domain.ErrItemInvalid) {
			res.Refused = append(res.Refused, l.ItemID)
			continue
		}
		if err != nil {
			return err
		}
		list := &res.Expired
		switch {
		case op == domain.OpRenew:
			list = &res.Renewed
		case it.State == domain.ItemBlocked:
			list = &res.Blocked
		case pause != "":
			list = &res.Paused
		}
		*list = append(*list, l.ItemID)
	}
	return nil
}

// Run passes on every tick until ctx ends. A failed pass is retried at the
// next tick; the first line says what the loop runs with, the last one that
// it was wired and waited for.
func (s *Sweeper) Run(ctx context.Context, ticks <-chan time.Time) {
	s.Log.Info("item_sweep_started", "lease", s.Lease.String(), "hold_7d", s.Hold7d, "grace", s.Grace.String(), "every", s.Every.String())
	for {
		select {
		case <-ctx.Done():
			s.Log.Info("item_sweep_stopped")
			return
		case <-ticks:
			_, _ = s.Pass(ctx)
		}
	}
}
