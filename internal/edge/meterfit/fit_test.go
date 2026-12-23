package meterfit

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/meterfit/meterfix"
)

func inside(lo, v, hi float64) bool { return lo <= v && v <= hi }

func excluded(r Report, why string) Excluded {
	for _, e := range r.Excluded {
		if e.Why == why {
			return e
		}
	}
	return Excluded{}
}

// Honesty: data generated from known weights, through an integer meter,
// sampling gaps, late calls and unrecorded usage, gives the weights back
// inside the 95% interval about as often as it claims, on both sides of
// the threshold, and never the wrong verdict.
func TestRecoversKnownWeights(t *testing.T) {
	const sets = 60
	for _, c := range []struct {
		k, read float64
		verdict string
	}{{2, 0.05, "below"}, {0.45, 0.6, "above"}} {
		var read, out, scale int
		for seed := range sets {
			in, planted := meterfix.Synth{Seed: uint64(1 + seed), Windows: 40, K: c.k, Read: c.read, Out: 5, Gaps: true, PromoFrom: -1}.Steps()
			r := Fit(in, Options{Seed: 1, Boot: 400})
			if r.Refused != "" || r.Usable != 40 {
				t.Fatalf("read %v seed %d: usable %d, %q", c.read, seed, r.Usable, r.Refused)
			}
			rd, o := r.Small.Rows[3], r.Small.Rows[4]
			if rd.Category != "cache read" || o.Category != "output" {
				t.Fatalf("rows %+v", r.Small.Rows)
			}
			if inside(rd.Lo, c.read, rd.Hi) {
				read++
			}
			if inside(o.Lo, 5, o.Hi) {
				out++
			}
			if inside(r.Small.ScaleLo, c.k, r.Small.ScaleHi) {
				scale++
			}
			if r.Verdict != c.verdict {
				t.Errorf("read %v seed %d: verdict %q (%s), want %q", c.read, seed, r.Verdict, r.VerdictWhy, c.verdict)
			}
			// The interval is informative, not merely wide.
			if rd.Hi-rd.Lo > c.read {
				t.Errorf("read %v seed %d: interval [%.3f, %.3f] wider than the weight", c.read, seed, rd.Lo, rd.Hi)
			}
			if r.Small.RMSE > 0.1*r.MeanRise {
				t.Errorf("read %v seed %d: fit error %.2f points", c.read, seed, r.Small.RMSE)
			}
			// Unrecorded usage is found, counted and kept out of the fit.
			if planted < 100 || math.Abs(r.Unattributed-planted) > 0.1*planted {
				t.Errorf("read %v seed %d: %.0f points unattributed, %.0f planted", c.read, seed, r.Unattributed, planted)
			}
			if excluded(r, WhyNoUsage).Steps == 0 {
				t.Errorf("read %v seed %d: excluded %+v", c.read, seed, r.Excluded)
			}
		}
		if min(read, out, scale) < sets*85/100 {
			t.Errorf("read %v: 95%% intervals held the truth in %d (cache read), %d (output) and %d (scale) of %d datasets, want 85%%", c.read, read, out, scale, sets)
		}
	}
}

// A fit that ignores a promotion (every usage row at scale 1) is wrong: the
// promotion windows cost half, so no single scale fits both halves.
func TestIgnoringThePromotionIsWrong(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		in, _ := meterfix.Synth{Seed: seed, Windows: 40, K: 2, Read: 0.05, Out: 5, Gaps: true, PromoFrom: 20}.Steps()
		with := Fit(in, Options{Seed: 1})
		if !inside(with.Small.ScaleLo, 2, with.Small.ScaleHi) || !inside(with.Small.Rows[3].Lo, 0.05, with.Small.Rows[3].Hi) {
			t.Errorf("seed %d, promotion applied: scale [%.3f, %.3f], read [%.3f, %.3f]", seed,
				with.Small.ScaleLo, with.Small.ScaleHi, with.Small.Rows[3].Lo, with.Small.Rows[3].Hi)
		}
		if with.PromotionShare < 0.3 || with.PromotionShare > 0.7 {
			t.Errorf("seed %d: promotion share %.2f", seed, with.PromotionShare)
		}
		for i := range in.Steps {
			for j := range in.Steps[i].Usage {
				in.Steps[i].Usage[j].Scale = 1
			}
		}
		without := Fit(in, Options{Seed: 1})
		// Wrong either way: the scale interval misses the truth, or it is
		// several times wider because no single scale fits both halves.
		ww, wo := with.Small.ScaleHi-with.Small.ScaleLo, without.Small.ScaleHi-without.Small.ScaleLo
		if inside(without.Small.ScaleLo, 2, without.Small.ScaleHi) && wo < 5*ww {
			t.Errorf("seed %d, promotion ignored: scale interval [%.3f, %.3f] holds the truth and is as tight as [%.3f, %.3f]", seed,
				without.Small.ScaleLo, without.Small.ScaleHi, with.Small.ScaleLo, with.Small.ScaleHi)
		}
		if without.Small.RMSE < 2*with.Small.RMSE {
			t.Errorf("seed %d: fit error %.2f ignoring the promotion, %.2f applying it", seed, without.Small.RMSE, with.Small.RMSE)
		}
	}
}

// Honesty: when cache reads move with the fresh tokens, no weight separates
// them and the verdict says so, whatever number the solver lands on.
func TestCollinearIsUndecided(t *testing.T) {
	for _, jitter := range []float64{0, 0.02} {
		for seed := uint64(1); seed <= 3; seed++ {
			in, _ := meterfix.Synth{Seed: seed, Windows: 40, K: 2, Read: 0.05, Out: 5, PromoFrom: -1, Collinear: true, Jitter: jitter}.Steps()
			r := Fit(in, Options{Seed: 1})
			if r.Refused != "" || r.Verdict != "undecided" || r.Wide != nil {
				t.Errorf("jitter %v seed %d: verdict %q (%s), wide %v, %q", jitter, seed, r.Verdict, r.VerdictWhy, r.Wide != nil, r.Refused)
			}
			if jitter == 0 && (r.Small.Unique[1] > 1e-6 || !strings.Contains(r.VerdictWhy, "independent share")) {
				t.Errorf("seed %d: independent share %g, %q", seed, r.Small.Unique[1], r.VerdictWhy)
			}
		}
	}
	// The anchor: the same generator untied is decided.
	in, _ := meterfix.Synth{Seed: 1, Windows: 40, K: 2, Read: 0.05, Out: 5, PromoFrom: -1}.Steps()
	if r := Fit(in, Options{Seed: 1}); r.Verdict != "below" || r.Small.Unique[1] < 0.3 {
		t.Errorf("untied: verdict %q, independent share %.2f", r.Verdict, r.Small.Unique[1])
	}
}

// The interval must hold the truth about as often as it claims when the
// segments of one window share a disturbance. Resampling segments as if
// they were independent makes it too narrow.
func TestIntervalCoversWhenWindowsDiffer(t *testing.T) {
	const sets = 200
	var read, scale, segs int
	for seed := range sets {
		in, _ := meterfix.Synth{Seed: uint64(1000 + seed), Windows: 24, K: 8, Read: 0.05, Out: 5, Drift: 0.15, PromoFrom: -1}.Steps()
		r := Fit(in, Options{Seed: 1, Boot: 400})
		if r.Refused != "" {
			t.Fatal(r.Refused)
		}
		segs += r.Segments
		if inside(r.Small.Rows[3].Lo, 0.05, r.Small.Rows[3].Hi) {
			read++
		}
		if inside(r.Small.ScaleLo, 8, r.Small.ScaleHi) {
			scale++
		}
	}
	// Several segments per window, or resampling either way is the same.
	if segs < 4*24*sets {
		t.Fatalf("%d segments over %d windows", segs, 24*sets)
	}
	if read < sets*85/100 || scale < sets*85/100 {
		t.Errorf("95%% intervals held the truth in %d (cache read) and %d (scale) of %d datasets, want 85%%", read, scale, sets)
	}
}

func TestRefusesUnderTwentyWindows(t *testing.T) {
	fit := func(n int) Report {
		in, _ := meterfix.Synth{Seed: 5, Windows: n, K: 2, Read: 0.05, Out: 5, PromoFrom: -1}.Steps()
		return Fit(in, Options{Seed: 1, Boot: 200})
	}
	r := fit(19)
	if r.Usable != 19 || !strings.Contains(r.Refused, "19 usable windows") || r.Small.Rows != nil || r.Verdict != "" {
		t.Fatalf("19 windows: %+v", r)
	}
	var b bytes.Buffer
	r.Print(&b)
	if s := b.String(); !strings.Contains(s, "refused: 19 usable windows, the fit needs 20") || strings.Contains(s, "verdict") || !strings.Contains(s, "windows: 19 seen") {
		t.Errorf("refusal output:\n%s", s)
	}
	if r := fit(20); r.Refused != "" || r.Usable != 20 || r.Verdict == "" {
		t.Fatalf("20 windows: usable %d, %q, verdict %q", r.Usable, r.Refused, r.Verdict)
	}
}

func handSteps(win int, rises ...float64) []api.MeterStep {
	reset := time.Date(2026, 12, 1, 5*win, 0, 0, 0, time.UTC)
	var out []api.MeterStep
	pct := 0.0
	for i, r := range rises {
		st := api.MeterStep{Window: reset, From: reset.Add(time.Duration(i-300) * time.Minute), To: reset.Add(time.Duration(i-299) * time.Minute), FromPct: pct, ToPct: pct + r}
		// One 1h-write token per point: fresh tokens at 2 per token.
		st.Usage = []api.MeterUsage{{Model: Anchor, Scale: 1, Calls: 1, W1h: int64(math.Abs(r) * 1e6)}}
		pct += r
		out = append(out, st)
	}
	return out
}

// The unit of the fit: an excluded step ends a run, a run is cut every 40
// points and keeps its tail, and a window needs a run of 5 points.
func TestSegmentsAndWindowCounts(t *testing.T) {
	var in api.MeterSteps
	add := func(win int, rises ...float64) { in.Steps = append(in.Steps, handSteps(win, rises...)...) }
	add(0, 25, 25, 25, 25, 12) // 50 | 50 + 12: the tail joins the last segment
	add(1, 30, -3, 4, 3, 30)   // a fall cuts it: 30 | 37
	add(2, 2, 2)               // rose under 5 points
	add(3, 4, -1, 4)           // two runs of 4: nothing left
	add(4, 6)                  // one small usable window
	add(5, 3, 3)               // 6
	add(6, 45, 1, -2, 2, 1.5)  // 46 | 3.5 (dropped)
	var rep Report
	steps, _ := prepare(in.Steps, &rep)
	ws, short, cut := windows(steps)
	var got [][]float64
	for _, w := range ws {
		var ys []float64
		for _, s := range w.segs {
			ys = append(ys, s.y)
			// Regressors travel with the rise: 1M 1h-write tokens per point.
			if math.Abs(s.x[catW1h]-s.y) > 1e-9 {
				t.Errorf("segment %v carries %v tokens", s.y, s.x[catW1h])
			}
		}
		got = append(got, ys)
	}
	want := [][]float64{{50, 62}, {30, 37}, {6}, {6}, {46}}
	if len(got) != len(want) || short != 1 || cut != 1 {
		t.Fatalf("segments %v, short %d, cut %d", got, short, cut)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Fatalf("window %d: %v, want %v", i, got[i], want[i])
		}
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Errorf("window %d: %v, want %v", i, got[i], want[i])
			}
		}
	}
	fell := 0
	for _, s := range steps {
		if s.why == WhyFell {
			fell++
		}
	}
	if rep.Windows != 7 || fell != 3 {
		t.Errorf("windows %d, %d steps fell", rep.Windows, fell)
	}
}

func TestStepExclusions(t *testing.T) {
	in := handSteps(0, 5, 5, 5, 5, 5, 5)
	in[1].Usage = nil                                                                                              // rose 5 with no call
	in[2].Usage = append(in[2].Usage, api.MeterUsage{Model: "claude-next-9", Scale: 1, Calls: 1, Output: 400_000}) // 7% of the tokens
	in[3].Usage = append(in[3].Usage, api.MeterUsage{Model: "<synthetic>", Scale: 1, Calls: 1})                    // no tokens: harmless
	in[4].Usage = append(in[4].Usage, api.MeterUsage{Model: "claude-next-9", Scale: 1, Calls: 1, Output: 50_000})  // 1%: kept
	in[5].Usage[0].Scale = 0.5
	var rep Report
	steps, unpriced := prepare(in, &rep)
	var why []string
	for _, s := range steps {
		why = append(why, s.why)
	}
	if strings.Join(why, "|") != "|"+WhyNoUsage+"|"+WhyUnpriced+"|||" {
		t.Errorf("reasons %q", why)
	}
	if len(unpriced) != 1 || unpriced[0] != "claude-next-9" {
		t.Errorf("unpriced %v", unpriced)
	}
	// 5M 1h-write tokens; half of them count under a 0.5 promotion.
	if steps[0].x[catW1h] != 5 || steps[5].x[catW1h] != 2.5 {
		t.Errorf("regressors %v, %v", steps[0].x, steps[5].x)
	}
	// A flat step with no call is not a finding.
	flat := handSteps(1, 0, 1)
	flat[0].Usage, flat[1].Usage = nil, nil
	if s, _ := prepare(flat, &Report{}); s[0].why != "" || s[1].why != "" {
		t.Errorf("flat: %+v", s)
	}
}

// A rise the usage cannot explain is unattributed, unless the step before
// left usage unconsumed: a call can land after the next sample.
func TestLittleUsageAllowsOneLateCall(t *testing.T) {
	small := []vec{{catIn: 1, catW5m: 1.25, catW1h: 2}, {catRead: 1}, {catOut: 1}}
	b := []float64{0.5, 0, 0} // one point per 1M 1h-write tokens
	use := func(points float64) vec { return vec{catW1h: points} }
	w := time.Unix(0, 0)
	steps := []step{
		{window: w, rise: 5, x: use(5)},
		{window: w, rise: 6, x: use(1)},   // 17% explained
		{window: w, rise: 3, x: use(0.1)}, // under 4 points: rounding and lag
		{window: w, rise: 2, x: use(8)},   // 6 points left over
		{window: w, rise: 4, x: use(0)},   // a late call explains 1 of 4
		{window: w, rise: 5, x: use(0)},   // nothing carries twice
	}
	flagLittle(steps, small, b)
	var why []string
	for _, s := range steps {
		why = append(why, s.why)
	}
	if strings.Join(why, "|") != "|"+WhyLittle+"||||"+WhyLittle {
		t.Errorf("reasons %q", why)
	}
}

func TestPrintStatesTheVerdictAndTheAssumptions(t *testing.T) {
	in, _ := meterfix.Synth{Seed: 1, Windows: 40, K: 2, Read: 0.05, Out: 5, Gaps: true, PromoFrom: 20}.Steps()
	in.Promotions = []api.MeterPromotion{{From: time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC), Scale: 0.5, Source: "https://example.com/promo"}}
	var b bytes.Buffer
	Fit(in, Options{Seed: 1}).Print(&b)
	s := b.String()
	for _, want := range []string{
		"windows: 40 seen, 40 in the fit", "points unattributed: ", "counted at 0.5x (https://example.com/promo)",
		"cache read       0.0", "output           ", "tied to input", "list price", "fit error: ", "1 point of the 5h meter = ",
		"wide model (every category free): not identifiable, not printed", "verdict: cache read weight is below 0.25x input",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if t.Failed() {
		return
	}
	t.Log("\n" + s)
}
