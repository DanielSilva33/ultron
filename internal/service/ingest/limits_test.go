package ingest

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// fakeLimits keeps the newest sample time per window and dedups on the key,
// as limit_sample does.
type fakeLimits struct {
	seen   map[string]bool
	latest map[string]time.Time
	got    []domain.LimitSample
}

func (f *fakeLimits) ProjectLimits(_ context.Context, ss []domain.LimitSample) (domain.LimitsResult, error) {
	var res domain.LimitsResult
	for _, s := range ss {
		f.got = append(f.got, s)
		win := string(s.Meter) + "/" + time.Duration(s.WindowMinutes).String()
		key := win + "@" + s.SampledAt.String()
		if f.seen[key] {
			res.Duplicate++
			continue
		}
		f.seen[key] = true
		res.Accepted++
		if s.SampledAt.After(f.latest[win]) {
			f.latest[win] = s.SampledAt
			res.Changed = true
		}
	}
	return res, nil
}

type countLimits struct{ n int }

func (c *countLimits) LimitsChanged() { c.n++ }

func limitsReq() api.LimitsRequest {
	return api.LimitsRequest{Meter: "anthropic-plan", SampledAt: now.Format(time.RFC3339Nano), Windows: []api.LimitWindowIn{
		{Minutes: 300, Utilization: 42, ResetsAt: now.Add(time.Hour).Format(time.RFC3339)},
		{Minutes: 10080, Utilization: 130},
	}}
}

func TestIngestLimitsNotifiesOncePerChange(t *testing.T) {
	f := &fakeLimits{seen: map[string]bool{}, latest: map[string]time.Time{}}
	n := &countLimits{}
	s := Service{L: f, Now: func() time.Time { return now }, LimitsNotify: n}
	res, err := s.IngestLimits(context.Background(), limitsReq())
	if err != nil || res.Accepted != 2 || n.n != 1 {
		t.Fatalf("first: %+v %v notified %d", res, err, n.n)
	}
	if f.got[1].ResetsAt != nil || f.got[1].Utilization != 130 || f.got[0].ResetsAt == nil {
		t.Errorf("samples: %+v", f.got)
	}
	res, err = s.IngestLimits(context.Background(), limitsReq())
	if err != nil || res.Duplicate != 2 || n.n != 1 {
		t.Errorf("duplicate notified: %+v %v notified %d", res, err, n.n)
	}
	later := limitsReq()
	later.SampledAt = now.Add(time.Minute).Format(time.RFC3339Nano)
	later.Windows = later.Windows[1:] // seven-day only
	if _, err := s.IngestLimits(context.Background(), later); err != nil || n.n != 2 {
		t.Errorf("seven-day-only change: %v notified %d", err, n.n)
	}
}

func TestIngestLimitsRefusesBadReadings(t *testing.T) {
	s := Service{L: &fakeLimits{seen: map[string]bool{}, latest: map[string]time.Time{}}, Now: func() time.Time { return now }}
	for name, mut := range map[string]func(*api.LimitsRequest){
		"meter none":    func(r *api.LimitsRequest) { r.Meter = "none" },
		"meter unknown": func(r *api.LimitsRequest) { r.Meter = "x" },
		"no windows":    func(r *api.LimitsRequest) { r.Windows = nil },
		"future":        func(r *api.LimitsRequest) { r.SampledAt = now.Add(48 * time.Hour).Format(time.RFC3339) },
		"clock ahead":   func(r *api.LimitsRequest) { r.SampledAt = now.Add(6 * time.Minute).Format(time.RFC3339) },
		"bad time":      func(r *api.LimitsRequest) { r.SampledAt = "yesterday" },
		"window 0":      func(r *api.LimitsRequest) { r.Windows[0].Minutes = 0 },
		"window long":   func(r *api.LimitsRequest) { r.Windows[0].Minutes = domain.MaxWindowMinutes + 1 },
		"window twice":  func(r *api.LimitsRequest) { r.Windows[1].Minutes = 300 },
		"negative":      func(r *api.LimitsRequest) { r.Windows[0].Utilization = -0.5 },
		"nan":           func(r *api.LimitsRequest) { r.Windows[0].Utilization = math.NaN() },
		"inf":           func(r *api.LimitsRequest) { r.Windows[0].Utilization = math.Inf(1) },
		"bad reset":     func(r *api.LimitsRequest) { r.Windows[0].ResetsAt = "soon" },
		"too many": func(r *api.LimitsRequest) {
			for i := range api.MaxLimitWindows {
				r.Windows = append(r.Windows, api.LimitWindowIn{Minutes: 1000 + i})
			}
		},
	} {
		req := limitsReq()
		mut(&req)
		if _, err := s.IngestLimits(context.Background(), req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
