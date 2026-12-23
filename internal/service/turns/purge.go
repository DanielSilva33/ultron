package turns

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type PurgeStore interface {
	PurgeTurns(ctx context.Context, w domain.TurnPurge, dry bool) (int64, error)
	SweepTurns(ctx context.Context, cutoff time.Time) (int64, error)
}

// Purger deletes turns: on an operator's word, and past the retention.
type Purger struct {
	Store PurgeStore
	Now   func() time.Time
}

func (p Purger) Purge(ctx context.Context, req api.TurnPurgeRequest) (api.TurnPurgeResponse, error) {
	res := api.TurnPurgeResponse{DryRun: req.DryRun}
	n := 0
	for _, s := range []string{req.Session, req.Project, req.Before} {
		if s != "" {
			n++
		}
	}
	w := domain.TurnPurge{Session: req.Session, Project: req.Project}
	switch {
	case n != 1:
		return res, fmt.Errorf("%w: want exactly one of session, project or before", ErrInvalid)
	case req.Session != "" && !idRe.MatchString(req.Session):
		return res, fmt.Errorf("%w: session: not an id", ErrInvalid)
	case req.Project != "" && !slugRe.MatchString(req.Project):
		return res, fmt.Errorf("%w: project: not a slug", ErrInvalid)
	case req.Before != "":
		t, err := time.Parse(time.DateOnly, req.Before)
		if err != nil || t.After(p.Now()) {
			return res, fmt.Errorf("%w: before: want a past YYYY-MM-DD", ErrInvalid)
		}
		w.Before = t
	}
	var err error
	res.Turns, err = p.Store.PurgeTurns(ctx, w, req.DryRun)
	return res, err
}

// Run sweeps once at start and on every tick; keep 0 keeps every turn.
func (p Purger) Run(ctx context.Context, ticks <-chan time.Time, keep time.Duration, log *slog.Logger) {
	if keep <= 0 {
		return
	}
	for {
		n, err := p.Store.SweepTurns(ctx, p.Now().Add(-keep))
		if err != nil {
			log.Error("turn_retention", "error", err.Error())
		} else if n > 0 {
			log.Info("turn_retention", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
