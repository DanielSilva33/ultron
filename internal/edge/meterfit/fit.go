// Package meterfit fits the plan meter's unpublished weights: how
// many points of the 5h meter one token of each billed category costs,
// relative to an input token of one model.
package meterfit

import (
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/cost"
)

const (
	// Anchor is the model whose input token weighs 1.
	Anchor = "claude-opus-5-5"
	// MinWindows: under this many usable windows the fit is refused.
	MinWindows = 20
	// Threshold is the cache-read weight the verdict is about.
	Threshold = 0.25

	// The unit of the fit. The meter is an integer, so a rise between two
	// samples is off by up to a point (sd 0.41), and a call can reach the
	// meter after the sample that follows it, which moves about a point
	// across a boundary and biases short units: on synthetic data 10-point
	// segments cover the truth 88% of the time, 40-point ones 96%, the same
	// as whole windows. So a window's kept steps are cut every segmentRise
	// points, and must rise minRise to count at all.
	segmentRise = 40.0
	minRise     = 5.0

	// A step is unattributed when the meter rose noUsageRise with no call
	// recorded, or rose littleRise while the fitted weights explain under
	// littleShare of it. Usage the step before did not consume carries
	// over, up to lateCall points.
	noUsageRise = 2.0
	littleRise  = 4.0
	littleShare = 0.25
	lateCall    = 1.0

	// unpricedShare of a step's tokens on a model without a list price
	// excludes the step: its family scale is unknown.
	unpricedShare = 0.02
	// minUnique: below this independent share a column's weight is not
	// identifiable, whatever the bootstrap says.
	minUnique = 0.05
	// wideSpread: the wide model anchors on uncached input alone; it is
	// printed only when that weight's interval spans less than this factor.
	wideSpread = 2.0
)

// Exclusion reasons, in print order.
const (
	WhyNoUsage  = "no recorded usage"
	WhyLittle   = "implausibly little recorded usage"
	WhyFell     = "meter fell"
	WhyUnpriced = "model without a list price"
)

var whys = []string{WhyNoUsage, WhyLittle, WhyFell, WhyUnpriced}

type Options struct {
	Boot int    // bootstrap replicates; 0 means 2000
	Seed uint64 // the replicate draws are a function of it
}

// Row is one category of a fitted model. Lo and Hi bound the 95% interval;
// Hi is +Inf when the anchor is not separated from zero. Tied rows are
// fixed to the anchor at their list-price ratio.
type Row struct {
	Category string
	Weight   float64
	Lo       float64
	Hi       float64
	List     float64
	Tied     bool
}

// Model is one fit. Scale is 5h points per million anchor input tokens.
type Model struct {
	Rows     []Row
	Scale    float64
	ScaleLo  float64
	ScaleHi  float64
	RMSE     float64 // 5h points per segment
	Unique   []float64
	ReadRow  int
	Segments int
}

type Excluded struct {
	Why    string
	Steps  int
	Points float64
}

type Report struct {
	Meter          string
	First, Last    time.Time
	Windows        int // windows with a step
	Usable         int // windows in the fit
	ShortWindows   int // rose under minRise
	CutWindows     int // no run of minRise left after exclusions
	Segments       int
	MeanRise       float64
	Excluded       []Excluded
	Unattributed   float64 // points
	TotalPoints    float64
	Unpriced       []string
	UnsplitShare   float64 // of cache-write tokens
	PromotionShare float64 // of fitted tokens counted at a promotion scale
	Promotions     []api.MeterPromotion
	Small          Model
	Wide           *Model
	WideWhy        string
	Verdict        string // above | below | undecided
	VerdictWhy     string
	Refused        string
}

type step struct {
	window time.Time
	rise   float64
	x      vec
	calls  int64
	why    string
}

type segment struct {
	x vec
	y float64
}

type window struct {
	segs []segment
	gram gram
}

func familyScale(model string) (float64, bool) {
	a, _ := cost.PriceOf(Anchor, false)
	p, ok := cost.PriceOf(model, false)
	return p.In / a.In, ok
}

// Fit runs the whole pipeline on the brain's steps.
func Fit(in api.MeterSteps, o Options) Report {
	if o.Boot <= 0 {
		o.Boot = 2000
	}
	list, _ := cost.PriceOf(Anchor, false)
	rep := Report{Meter: in.Meter, Promotions: in.Promotions}
	steps, unpriced := prepare(in.Steps, &rep)
	rep.Unpriced = unpriced

	// Fresh prompt tokens share one weight: input, and the cache writes at
	// their list-price ratio to it.
	small := []vec{{catIn: 1, catW5m: list.W5m / list.In, catW1h: list.W1h / list.In}, {catRead: 1}, {catOut: 1}}
	ws, _, _ := windows(steps)
	if b := fitBeta(ws, small); b[0]+b[1]+b[2] > 0 {
		flagLittle(steps, small, b)
	}
	ws, rep.ShortWindows, rep.CutWindows = windows(steps)
	rep.Usable = len(ws)
	var promo, tokens float64
	for _, w := range ws {
		rep.Segments += len(w.segs)
		for _, s := range w.segs {
			rep.MeanRise += s.y
		}
	}
	if rep.Segments > 0 {
		rep.MeanRise /= float64(rep.Segments)
	}
	for _, s := range steps {
		if s.rise > 0 {
			rep.TotalPoints += s.rise
		}
		if s.why == "" {
			continue
		}
		i := slices.Index(whys, s.why)
		rep.Excluded[i].Steps++
		rep.Excluded[i].Points += math.Max(s.rise, 0)
		if s.why == WhyNoUsage || s.why == WhyLittle {
			rep.Unattributed += s.rise
		}
	}
	for i, st := range in.Steps {
		for _, u := range st.Usage {
			if steps[i].why != "" {
				continue
			}
			n := float64(u.Input + u.Output + u.CacheRead + u.W5m + u.W1h + u.Unsplit)
			tokens += n
			if u.Scale > 0 && u.Scale != 1 {
				promo += n
			}
		}
	}
	if tokens > 0 {
		rep.PromotionShare = promo / tokens
	}
	if rep.Usable < MinWindows {
		rep.Refused = "refused: " + plural(rep.Usable, "usable window") + ", the fit needs " + plural(MinWindows, "")
		return rep
	}

	rng := rand.New(rand.NewPCG(o.Seed, o.Seed^0x9e3779b97f4a7c15))
	rep.Small = fitModel(ws, small, rng, o.Boot, []Row{
		{Category: "input", Weight: 1, Lo: 1, Hi: 1, List: 1, Tied: true},
		{Category: "cache write 5m", Weight: small[0][catW5m], Lo: small[0][catW5m], Hi: small[0][catW5m], List: list.W5m / list.In, Tied: true},
		{Category: "cache write 1h", Weight: small[0][catW1h], Lo: small[0][catW1h], Hi: small[0][catW1h], List: list.W1h / list.In, Tied: true},
		{Category: "cache read", List: list.Hit / list.In},
		{Category: "output", List: list.Out / list.In},
	}, []int{3, 4})
	rep.Small.ReadRow = 3

	wide := []vec{{catIn: 1}, {catW5m: 1}, {catW1h: 1}, {catRead: 1}, {catOut: 1}}
	wm := fitModel(ws, wide, rng, o.Boot, []Row{
		{Category: "input", Weight: 1, Lo: 1, Hi: 1, List: 1, Tied: true},
		{Category: "cache write 5m", List: list.W5m / list.In},
		{Category: "cache write 1h", List: list.W1h / list.In},
		{Category: "cache read", List: list.Hit / list.In},
		{Category: "output", List: list.Out / list.In},
	}, []int{1, 2, 3, 4})
	switch {
	case slices.Min(wm.Unique) < minUnique:
		rep.WideWhy = "a category moves with the others (independent share " + pct(slices.Min(wm.Unique)) + ")"
	case wm.ScaleLo <= 0 || wm.ScaleHi > wideSpread*wm.ScaleLo:
		rep.WideWhy = "uncached input is too small a share to anchor on: its own weight is not known within a factor of " + num(wideSpread)
	default:
		rep.Wide = &wm
	}

	r := rep.Small.Rows[rep.Small.ReadRow]
	u := rep.Small.Unique[1]
	switch {
	case u < minUnique:
		rep.Verdict, rep.VerdictWhy = "undecided", "cache reads move with the other categories (independent share "+pct(u)+"): no weight separates them"
	case r.Lo >= Threshold:
		rep.Verdict, rep.VerdictWhy = "above", "the whole interval is at or above the threshold"
	case r.Hi < Threshold:
		rep.Verdict, rep.VerdictWhy = "below", "the whole interval is below the threshold"
	default:
		rep.Verdict, rep.VerdictWhy = "undecided", "the interval crosses the threshold"
	}
	return rep
}

// prepare turns each step into regressors (million anchor-input tokens per
// category, family and promotion scale applied) and marks the steps that
// cannot be fitted on their own evidence.
func prepare(in []api.MeterStep, rep *Report) ([]step, []string) {
	for _, w := range whys {
		rep.Excluded = append(rep.Excluded, Excluded{Why: w})
	}
	seen := map[time.Time]bool{}
	unpriced := map[string]bool{}
	var write, unsplit float64
	out := make([]step, len(in))
	for i, st := range in {
		if i == 0 || st.From.Before(rep.First) {
			rep.First = st.From
		}
		if st.To.After(rep.Last) {
			rep.Last = st.To
		}
		seen[st.Window] = true
		s := step{window: st.Window, rise: st.ToPct - st.FromPct}
		var all, foreign float64
		for _, u := range st.Usage {
			scale := u.Scale
			if scale <= 0 {
				scale = 1
			}
			n := float64(u.Input + u.Output + u.CacheRead + u.W5m + u.W1h + u.Unsplit)
			all += n
			s.calls += u.Calls
			write += float64(u.W5m + u.W1h + u.Unsplit)
			unsplit += float64(u.Unsplit)
			f, ok := familyScale(u.Model)
			if !ok {
				if n > 0 {
					foreign += n
					unpriced[u.Model] = true
				}
				continue
			}
			f *= scale / 1e6
			s.x[catIn] += f * float64(u.Input)
			s.x[catW5m] += f * float64(u.W5m+u.Unsplit) // no TTL split: counted as 5m
			s.x[catW1h] += f * float64(u.W1h)
			s.x[catRead] += f * float64(u.CacheRead)
			s.x[catOut] += f * float64(u.Output)
		}
		switch {
		case s.rise < 0:
			s.why = WhyFell
		case s.calls == 0 && s.rise >= noUsageRise:
			s.why = WhyNoUsage
		case foreign > unpricedShare*all:
			s.why = WhyUnpriced
		}
		out[i] = s
	}
	rep.Windows = len(seen)
	if write > 0 {
		rep.UnsplitShare = unsplit / write
	}
	names := make([]string, 0, len(unpriced))
	for m := range unpriced {
		names = append(names, m)
	}
	sort.Strings(names)
	return out, names
}

// flagLittle marks the steps whose rise the first-pass weights b cannot
// explain. A call can land after the sample that follows it, so usage the
// previous step did not consume carries over, up to lateCall points.
func flagLittle(steps []step, t []vec, b []float64) {
	carry := 0.0
	for i := range steps {
		s := &steps[i]
		if i > 0 && !steps[i-1].window.Equal(s.window) || s.why != "" {
			carry = 0
		}
		if s.why != "" {
			continue
		}
		have := carry
		for j := range t {
			for k := range cats {
				have += b[j] * t[j][k] * s.x[k]
			}
		}
		if s.rise >= littleRise && have < littleShare*s.rise {
			s.why, carry = WhyLittle, 0
			continue
		}
		carry = math.Min(math.Max(have-s.rise, 0), lateCall)
	}
}

// windows cuts each window's kept steps into segments. An excluded step
// ends a run; a run is cut every segmentRise points and its tail joins the
// last segment. A window with no run of minRise points is not usable.
func windows(steps []step) (ws []window, short, cut int) {
	for i := 0; i < len(steps); {
		j := i
		for j < len(steps) && steps[j].window.Equal(steps[i].window) {
			j++
		}
		var w window
		excluded := false
		var run []segment
		var cur segment
		flush := func() {
			switch {
			case len(run) > 0:
				last := &run[len(run)-1]
				last.y += cur.y
				for k := range cats {
					last.x[k] += cur.x[k]
				}
			case cur.y >= minRise:
				run = append(run, cur)
			}
			w.segs = append(w.segs, run...)
			run, cur = nil, segment{}
		}
		for _, s := range steps[i:j] {
			if s.why != "" {
				excluded = true
				flush()
				continue
			}
			cur.y += s.rise
			for k := range cats {
				cur.x[k] += s.x[k]
			}
			if cur.y >= segmentRise {
				run = append(run, cur)
				cur = segment{}
			}
		}
		flush()
		for _, s := range w.segs {
			w.gram.add(s.x, s.y)
		}
		switch {
		case len(w.segs) > 0:
			ws = append(ws, w)
		case excluded:
			cut++
		default:
			short++
		}
		i = j
	}
	return ws, short, cut
}

func fitBeta(ws []window, t []vec) []float64 {
	var all gram
	for i := range ws {
		all.merge(&ws[i].gram)
	}
	return nnls(all.project(t))
}

// fitModel fits the columns t and bootstraps the weights by resampling
// whole windows: the segments of one window share its rounding, its late
// calls and whatever else used the account then, so they are one draw.
// rows[free[i]] takes column i+1 relative to column 0, the anchor.
func fitModel(ws []window, t []vec, rng *rand.Rand, boot int, rows []Row, free []int) Model {
	var all gram
	clusters := make([]*gram, len(ws))
	for i := range ws {
		clusters[i] = &ws[i].gram
		all.merge(clusters[i])
	}
	g, bv := all.project(t)
	b := nnls(g, bv)
	m := Model{Rows: rows, Scale: b[0], RMSE: rmse(g, bv, all.yy, all.n, b), Segments: all.n}
	for j := range t {
		m.Unique = append(m.Unique, unique(g, j))
	}
	ratio := func(b []float64, j int) float64 {
		if b[0] > 0 {
			return b[j] / b[0]
		}
		return math.Inf(1)
	}
	draws := make([][]float64, len(t))
	for range boot {
		var r gram
		for range clusters {
			r.merge(clusters[rng.IntN(len(clusters))])
		}
		rb := nnls(r.project(t))
		draws[0] = append(draws[0], rb[0])
		for j := 1; j < len(t); j++ {
			draws[j] = append(draws[j], ratio(rb, j))
		}
	}
	m.ScaleLo, m.ScaleHi = interval(draws[0])
	for i, row := range free {
		r := &m.Rows[row]
		r.Weight = ratio(b, i+1)
		r.Lo, r.Hi = interval(draws[i+1])
	}
	return m
}

// interval is the 95% percentile interval of the draws.
func interval(d []float64) (lo, hi float64) {
	slices.Sort(d)
	n := float64(len(d) - 1)
	return d[int(math.Floor(0.025*n))], d[int(math.Ceil(0.975*n))]
}
