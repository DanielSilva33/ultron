package read

import (
	"context"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func (s *fakeStore) MeterSamples(context.Context, domain.Meter, int, time.Time, int) ([]domain.LimitSample, error) {
	return nil, nil
}
func (s *fakeStore) MeterUsage(context.Context, []time.Time) ([]api.MeterBucket, error) {
	return nil, nil
}

type call struct {
	at    time.Time
	model string
	out   int64
}

// meterStore buckets calls the way width_bucket does: bucket b holds
// cuts[b-1] <= ts < cuts[b].
type meterStore struct {
	fakeStore
	samples []domain.LimitSample
	calls   []call
	since   time.Time
	minutes int
}

func (m *meterStore) MeterSamples(_ context.Context, _ domain.Meter, minutes int, since time.Time, _ int) ([]domain.LimitSample, error) {
	m.minutes = minutes
	m.since = since
	return m.samples, nil
}

func (m *meterStore) MeterUsage(_ context.Context, cuts []time.Time) ([]api.MeterBucket, error) {
	var out []api.MeterBucket
	for _, c := range m.calls {
		b := 0
		for _, cut := range cuts {
			if !cut.After(c.at) {
				b++
			}
		}
		if b >= 1 && b < len(cuts) {
			out = append(out, api.MeterBucket{Bucket: b, MeterUsage: api.MeterUsage{Model: c.model, Calls: 1, Output: c.out}})
		}
	}
	return out, nil
}

func TestMeterStepsJoinsUsagePerWindowAndPromotion(t *testing.T) {
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	sample := func(when time.Time, pct float64, resets time.Time) domain.LimitSample {
		return domain.LimitSample{Meter: domain.MeterAnthropicPlan, WindowMinutes: 300, Utilization: pct, SampledAt: when, ResetsAt: &resets}
	}
	st := &meterStore{
		samples: []domain.LimitSample{
			sample(at(10, 0), 5, at(14, 0)),
			sample(at(10, 10), 8, at(14, 0).Add(20*time.Second)), // the same window, reported a little off
			sample(at(10, 30), 8, at(14, 0)),
			sample(at(15, 0), 2, at(20, 0)),
			sample(at(15, 20), 6, at(20, 0)),
		},
		calls: []call{
			{at(9, 59), "m", 1},   // before the first sample
			{at(10, 5), "m", 2},   // step 0
			{at(10, 10), "m", 4},  // on a sample: the later step
			{at(12, 0), "m", 8},   // between two windows: no step
			{at(15, 5), "m", 16},  // step 2, before the promotion
			{at(15, 15), "m", 32}, // step 2, inside it
			{at(15, 20), "m", 64}, // on the last sample
		},
	}
	promo := domain.PlanPromotion{Meter: domain.MeterAnthropicPlan, From: at(15, 10), To: at(40, 0), Scale: 0.5, Source: "https://example.com/promo"}
	now := at(16, 0)
	svc := Service{Store: st, Now: func() time.Time { return now },
		Promotions: []domain.PlanPromotion{promo, {Meter: domain.MeterOpenAIPlan, From: at(10, 0), To: at(11, 0), Scale: 3}}}
	got, err := svc.MeterSteps(context.Background(), 300)
	if err != nil {
		t.Fatal(err)
	}
	if !st.since.Equal(now.Add(-MeterLookback)) || got.Meter != "anthropic-plan" || got.WindowMinutes != 300 {
		t.Fatalf("since %v, %s/%d", st.since, got.Meter, got.WindowMinutes)
	}
	if len(got.Promotions) != 1 || got.Promotions[0].Scale != 0.5 || got.Promotions[0].Source != promo.Source {
		t.Fatalf("promotions: %+v", got.Promotions)
	}
	type row struct {
		scale float64
		out   int64
	}
	want := []struct {
		from, to, window time.Time
		a, b             float64
		usage            []row
	}{
		{at(10, 0), at(10, 10), at(14, 0), 5, 8, []row{{1, 2}}},
		{at(10, 10), at(10, 30), at(14, 0), 8, 8, []row{{1, 4}}},
		{at(15, 0), at(15, 20), at(20, 0), 2, 6, []row{{1, 16}, {0.5, 32}}},
	}
	if len(got.Steps) != len(want) {
		t.Fatalf("steps: %+v", got.Steps)
	}
	for i, w := range want {
		g := got.Steps[i]
		if !g.From.Equal(w.from) || !g.To.Equal(w.to) || !g.Window.Equal(w.window) || g.FromPct != w.a || g.ToPct != w.b {
			t.Errorf("step %d: %+v", i, g)
		}
		if len(g.Usage) != len(w.usage) {
			t.Errorf("step %d usage: %+v, want %+v", i, g.Usage, w.usage)
			continue
		}
		for j, u := range w.usage {
			if g.Usage[j].Scale != u.scale || g.Usage[j].Output != u.out {
				t.Errorf("step %d usage %d: %+v, want %+v", i, j, g.Usage[j], u)
			}
		}
	}
}

func TestMeterStepsOfTheSevenDayWindow(t *testing.T) {
	st := &meterStore{}
	got, err := Service{Store: st}.MeterSteps(context.Background(), 10080)
	if err != nil || st.minutes != 10080 || got.WindowMinutes != 10080 {
		t.Fatalf("read %d, answered %d: %v", st.minutes, got.WindowMinutes, err)
	}
}

func TestMeterStepsEmpty(t *testing.T) {
	got, err := Service{Store: &meterStore{}}.MeterSteps(context.Background(), 300)
	if err != nil || got.Steps == nil || len(got.Steps) != 0 || got.Promotions == nil {
		t.Fatalf("%+v %v", got, err)
	}
}

// The dated constant: half weight from 2026-12-21 19:00Z to 2027-01-04.
func TestPlanScaleHoliday2026(t *testing.T) {
	for at, want := range map[string]float64{
		"2026-12-21T18:59:59Z": 1, "2026-12-21T19:00:00Z": 0.5, "2027-01-03T23:59:59Z": 0.5, "2027-01-04T00:00:00Z": 1,
	} {
		ts, _ := time.Parse(time.RFC3339, at)
		if got := domain.PlanScale(domain.PlanPromotions, domain.MeterAnthropicPlan, ts); got != want {
			t.Errorf("%s: %v, want %v", at, got, want)
		}
		if got := domain.PlanScale(domain.PlanPromotions, domain.MeterOpenAIPlan, ts); got != 1 {
			t.Errorf("openai %s: %v", at, got)
		}
	}
}
