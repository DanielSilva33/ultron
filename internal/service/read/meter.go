package read

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

const (
	// MeterLookback bounds the fit's data: plan weights change with model
	// launches, so older samples describe another meter.
	MeterLookback   = 90 * 24 * time.Hour
	maxMeterSamples = 50_000
	// The status line reports a window's reset to the second; two samples
	// further apart than this belong to different windows.
	sameWindow = time.Minute
)

// MeterSteps joins the Anthropic plan's samples of one window length with
// the usage recorded between each consecutive pair of one window. Usage between two windows
// belongs to no step. A step is cut at every promotion boundary, so each
// usage row carries one scale.
func (s Service) MeterSteps(ctx context.Context, windowMinutes int) (api.MeterSteps, error) {
	since := s.now().Add(-MeterLookback)
	out := api.MeterSteps{Meter: string(domain.MeterAnthropicPlan), WindowMinutes: windowMinutes, Since: since,
		Promotions: []api.MeterPromotion{}, Steps: []api.MeterStep{}}
	promos := s.Promotions
	if promos == nil {
		promos = domain.PlanPromotions
	}
	samples, err := s.Store.MeterSamples(ctx, domain.MeterAnthropicPlan, windowMinutes, since, maxMeterSamples)
	if err != nil {
		return out, err
	}
	var window time.Time
	for i, c := range samples {
		if i == 0 || c.ResetsAt.Sub(window).Abs() > sameWindow {
			window = *c.ResetsAt
			continue
		}
		p := samples[i-1]
		out.Steps = append(out.Steps, api.MeterStep{Window: window, From: p.SampledAt, To: c.SampledAt,
			FromPct: p.Utilization, ToPct: c.Utilization, Usage: []api.MeterUsage{}})
	}
	if len(out.Steps) == 0 {
		return out, nil
	}
	first, last := out.Steps[0].From, out.Steps[len(out.Steps)-1].To
	var cuts []time.Time
	for _, st := range out.Steps {
		cuts = append(cuts, st.From, st.To)
	}
	for _, p := range promos {
		if p.Meter != domain.MeterAnthropicPlan || !p.To.After(first) || !p.From.Before(last) {
			continue
		}
		out.Promotions = append(out.Promotions, api.MeterPromotion{From: p.From, To: p.To, Scale: p.Scale, Source: p.Source})
		for _, at := range []time.Time{p.From, p.To} {
			if at.After(first) && at.Before(last) {
				cuts = append(cuts, at)
			}
		}
	}
	slices.SortFunc(cuts, time.Time.Compare)
	cuts = slices.CompactFunc(cuts, time.Time.Equal)
	buckets, err := s.Store.MeterUsage(ctx, cuts)
	if err != nil {
		return out, err
	}
	for _, b := range buckets {
		if b.Bucket < 1 || b.Bucket >= len(cuts) {
			continue
		}
		at := cuts[b.Bucket-1]
		// The step whose [From, To) holds the bucket's start, if any.
		i := sort.Search(len(out.Steps), func(i int) bool { return out.Steps[i].To.After(at) })
		if i == len(out.Steps) || out.Steps[i].From.After(at) {
			continue
		}
		u := b.MeterUsage
		u.Scale = domain.PlanScale(promos, domain.MeterAnthropicPlan, at)
		out.Steps[i].Usage = append(out.Steps[i].Usage, u)
	}
	return out, nil
}
