// Package meterfix generates synthetic meter steps from known weights, with
// the defects of the real data: an integer meter, sampling gaps, calls that
// land late, and usage no host recorded.
package meterfix

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Synth describes one dataset. The meter rises by
// K * familyScale * promotionScale * (fresh + Read*read + Out*output) / 1e6
// points, fresh being input + 1.25 * write5m + 2 * write1h.
type Synth struct {
	Seed    uint64
	Windows int
	K       float64 // points per million anchor input tokens
	Read    float64
	Out     float64
	// Gaps plants steps where the meter rose on usage recorded nowhere.
	Gaps bool
	// Foreign is the spread of a per-window factor of unrecorded usage
	// running beside the recorded one.
	Foreign float64
	// Drift is the spread of a per-window factor on the meter with mean
	// one: whatever makes one window's points cheaper than another's.
	Drift float64
	// PromoFrom is the first window counted at half weight; negative: none.
	PromoFrom int
	// Collinear ties cache reads to 16x the fresh tokens of every call,
	// within a relative jitter (0 is exact).
	Collinear bool
	Jitter    float64
}

type tokens struct{ in, w5m, w1h, read, out float64 }

func (t *tokens) add(o tokens) {
	t.in, t.w5m, t.w1h, t.read, t.out = t.in+o.in, t.w5m+o.w5m, t.w1h+o.w1h, t.read+o.read, t.out+o.out
}

var families = []struct {
	model string
	scale float64
}{{"claude-opus-5-5", 1}, {"claude-fable-5-2", 2}}

// Steps returns the dataset and the points planted as unrecorded usage in
// gaps.
func (c Synth) Steps() (api.MeterSteps, float64) {
	rng := rand.New(rand.NewPCG(c.Seed, 7))
	ln := func(sd float64) float64 { return math.Exp(sd * rng.NormFloat64()) }
	out := api.MeterSteps{Meter: "anthropic-plan", WindowMinutes: 300, Promotions: []api.MeterPromotion{}, Steps: []api.MeterStep{}}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	planted := 0.0
	for w := range c.Windows {
		start := base.Add(time.Duration(w) * 6 * time.Hour)
		reset := start.Add(5 * time.Hour)
		scale := 1.0
		if c.PromoFrom >= 0 && w >= c.PromoFrom {
			scale = 0.5
		}
		readMix, outMix, writeMix := ln(0.6), ln(0.6), ln(0.4)
		fable := rng.Float64() < 0.3
		foreign := 1 + c.Foreign*math.Abs(rng.NormFloat64())
		foreign *= math.Max(1+c.Drift*rng.NormFloat64(), 0.2)
		micro := 30 + rng.IntN(40)
		gapAt, littleAt := -1, -1
		if c.Gaps && rng.Float64() < 0.4 {
			gapAt = 5 + rng.IntN(micro-10)
		}
		if c.Gaps && rng.Float64() < 0.2 {
			littleAt = 5 + rng.IntN(micro-10)
		}
		meter := 15 * rng.Float64()
		late := 0.0
		at, pct := start, math.Floor(meter)
		use := make([]tokens, len(families))
		emit := func(to time.Time) {
			st := api.MeterStep{Window: reset, From: at, To: to, FromPct: pct, ToPct: math.Floor(meter), Usage: []api.MeterUsage{}}
			for i, f := range families {
				u := use[i]
				if u == (tokens{}) {
					continue
				}
				st.Usage = append(st.Usage, api.MeterUsage{Model: f.model, Scale: scale, Calls: 1, Input: int64(u.in), Output: int64(u.out),
					CacheRead: int64(u.read), W5m: int64(u.w5m), W1h: int64(u.w1h)})
			}
			out.Steps = append(out.Steps, st)
			at, pct = to, st.ToPct
			clear(use)
		}
		for i := range micro {
			now := start.Add(time.Duration(i+1) * 3 * time.Minute)
			if i == gapAt || i == littleAt {
				// Close the step so far, then a step of its own for the gap.
				emit(now.Add(-time.Minute))
				rise := 5 + 20*rng.Float64()
				before := math.Floor(meter)
				meter += rise
				planted += math.Floor(meter) - before
				if i == littleAt {
					use[0] = tokens{out: 500}
				}
				emit(now)
				continue
			}
			a := rng.ExpFloat64()
			t := tokens{in: math.Round(2000 * a * ln(0.5)), w5m: math.Round(15000 * a * writeMix * ln(0.5)), w1h: math.Round(60000 * a * writeMix * ln(0.5)),
				read: math.Round(3.5e6 * a * readMix * ln(0.5)), out: math.Round(37000 * a * outMix * ln(0.5))}
			if c.Collinear {
				t.w5m, t.w1h = 0, 0
				t.in = math.Round(100000 * a)
				t.read = math.Round(16 * t.in * (1 + c.Jitter*rng.NormFloat64()))
			}
			f := 0
			if fable && rng.Float64() < 0.7 {
				f = 1
			}
			use[f].add(t)
			points := c.K * families[f].scale * scale * (t.in + 1.25*t.w5m + 2*t.w1h + c.Read*t.read + c.Out*t.out) / 1e6 * foreign
			// Part of a call's cost reaches the meter after the next sample.
			lag := 0.3 * rng.Float64() * points
			meter += points - lag + late
			late = lag
			if i == micro-1 || rng.Float64() < 0.85 {
				emit(now)
			}
		}
	}
	return out, planted
}
