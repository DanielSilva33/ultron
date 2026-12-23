package ingest

import (
	"context"
	"fmt"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// LimitsProjector stores plan-limit samples, deduplicated on (meter, window,
// sampled_at).
type LimitsProjector interface {
	ProjectLimits(ctx context.Context, samples []domain.LimitSample) (domain.LimitsResult, error)
}

// LimitsNotifier hears when the latest sample of a window moved. It must not
// block.
type LimitsNotifier interface {
	LimitsChanged()
}

// IngestLimits validates one meter reading; any error is ErrInvalid. The
// edge already drops a bad window, so a bad one here is a broken client.
func (s Service) IngestLimits(ctx context.Context, req api.LimitsRequest) (api.LimitsResponse, error) {
	samples, err := s.parseLimits(req)
	if err != nil {
		return api.LimitsResponse{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	res, err := s.L.ProjectLimits(ctx, samples)
	if err != nil {
		return api.LimitsResponse{}, err
	}
	if res.Changed && s.LimitsNotify != nil {
		s.LimitsNotify.LimitsChanged()
	}
	return api.LimitsResponse{Accepted: res.Accepted, Duplicate: res.Duplicate}, nil
}

// maxClockAhead bounds a sample's future: a skewed writer would otherwise
// hide every newer sample until its clock catches up.
const maxClockAhead = 5 * time.Minute

func (s Service) parseLimits(req api.LimitsRequest) ([]domain.LimitSample, error) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	meter := domain.Meter(req.Meter)
	if !meter.HasLimits() {
		return nil, fmt.Errorf("meter")
	}
	at, err := time.Parse(time.RFC3339Nano, req.SampledAt)
	if err != nil || at.Before(minTS) || at.After(now().Add(maxClockAhead)) {
		return nil, fmt.Errorf("sampled_at")
	}
	if len(req.Windows) == 0 || len(req.Windows) > api.MaxLimitWindows {
		return nil, fmt.Errorf("windows: want 1-%d", api.MaxLimitWindows)
	}
	seen := map[int]bool{}
	out := make([]domain.LimitSample, 0, len(req.Windows))
	for i, w := range req.Windows {
		if w.Minutes < 1 || w.Minutes > domain.MaxWindowMinutes || seen[w.Minutes] {
			return nil, fmt.Errorf("windows[%d].minutes", i)
		}
		seen[w.Minutes] = true
		if !domain.ValidUtilization(w.Utilization) {
			return nil, fmt.Errorf("windows[%d].utilization", i)
		}
		smp := domain.LimitSample{Meter: meter, WindowMinutes: w.Minutes, Utilization: w.Utilization, SampledAt: at.UTC()}
		if w.ResetsAt != "" {
			r, err := time.Parse(time.RFC3339Nano, w.ResetsAt)
			if err != nil || r.Before(minTS) {
				return nil, fmt.Errorf("windows[%d].resets_at", i)
			}
			r = r.UTC()
			smp.ResetsAt = &r
		}
		out = append(out, smp)
	}
	return out, nil
}
