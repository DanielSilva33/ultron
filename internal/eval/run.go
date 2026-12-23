package eval

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

// Cut-offs. Returned tokens and stale hits count the top Returned results:
// what an agent actually reads.
const (
	Returned = 5
	Mid      = 10
	Deep     = 20
	MRRDepth = Mid
)

const (
	RoleLeg      = "leg"
	RoleBaseline = "baseline"
)

// Entry is a ranker and its role; only legs are gated.
type Entry struct {
	Ranker Ranker
	Role   string
}

// Result is one `ultron eval` run, written as JSON. It holds ids and
// anchors, never query text.
type Result struct {
	Version   int            `json:"version"`
	Set       string         `json:"set"`
	SetDigest string         `json:"set_digest"`
	StartedAt time.Time      `json:"started_at"`
	Corpus    *CorpusRef     `json:"corpus,omitempty"` // absent in older results
	Rankers   []RankerResult `json:"rankers"`
}

type RankerResult struct {
	Name    string             `json:"name"`
	Role    string             `json:"role"`
	Summary Metrics            `json:"summary"`
	Subsets map[string]Metrics `json:"subsets"`
	PTPairs *PairDelta         `json:"pt_pairs,omitempty"`
	Gate    *GateResult        `json:"gate,omitempty"`
	Queries []QueryResult      `json:"queries"`
}

type QueryResult struct {
	ID     string `json:"id"`
	Subset string `json:"subset"`
	Lang   string `json:"lang"`
	Pair   string `json:"pair,omitempty"`
	// Labeled: the query has expect labels, so it counts toward recall.
	Labeled bool    `json:"labeled"`
	Rank    int     `json:"rank"` // 1-based rank of the first expected hit in the top 20; 0 = miss
	Hit5    bool    `json:"hit5"`
	Hit10   bool    `json:"hit10"`
	Hit20   bool    `json:"hit20"`
	RR      float64 `json:"rr"` // reciprocal rank, cut at 10
	Stale   *bool   `json:"stale,omitempty"`
	// Order: the right answer is in the top 20 with no wrong label above
	// it; nil when the query names none.
	Order  *bool `json:"order,omitempty"`
	Leaks  int   `json:"leaks"`
	Tokens int   `json:"tokens"`
	// InAnswer: the lines a search prints hold an expected hit, in the first
	// five or by title. AnswerTokens is what they cost; 0 when the leg prints none.
	InAnswer     bool     `json:"in_answer,omitempty"`
	AnswerTokens int      `json:"answer_tokens,omitempty"`
	LatencyMS    float64  `json:"latency_ms"`
	Calls        *int     `json:"calls,omitempty"`
	Top          []string `json:"top"`
}

type Metrics struct {
	Queries   int      `json:"queries"`
	RecallAt5 Interval `json:"recall_at_5"`
	// InAnswer is the share found in the answer; nil for a leg that prints none.
	InAnswer     *Interval `json:"in_answer,omitempty"`
	RecallAt10   Interval  `json:"recall_at_10"`
	RecallAt20   Interval  `json:"recall_at_20"`
	MRRAt10      float64   `json:"mrr_at_10"`
	StaleChecked int       `json:"stale_checked"`
	StaleHitRate float64   `json:"stale_hit_rate"`
	// OrderRate: of the OrderChecked queries that name a wrong answer, the
	// share that return the right one above every wrong one.
	OrderChecked       int        `json:"order_checked,omitempty"`
	OrderRate          float64    `json:"order_rate,omitempty"`
	ScopeLeaks         int        `json:"scope_leaks"` // queries with any out-of-scope hit
	TokensMedian       float64    `json:"tokens_median"`
	TokensP95          float64    `json:"tokens_p95"`
	AnswerTokensMedian float64    `json:"answer_tokens_median,omitempty"`
	LatencyP50MS       float64    `json:"latency_p50_ms"`
	LatencyP95MS       float64    `json:"latency_p95_ms"`
	Calls              *CallStats `json:"calls_to_answer,omitempty"`
}

// CallStats: Answered of Asked labeled queries were answered by some grep
// call; Median and P95 are over the answered ones.
type CallStats struct {
	Asked    int     `json:"asked"`
	Answered int     `json:"answered"`
	Median   float64 `json:"median"`
	P95      float64 `json:"p95"`
}

// PairDelta compares translated queries with their English twins at R@5.
type PairDelta struct {
	Pairs       int     `json:"pairs"`
	PTRecallAt5 float64 `json:"pt_recall_at_5"`
	ENRecallAt5 float64 `json:"en_recall_at_5"`
	DeltaPoints float64 `json:"delta_points"` // (pt - en) * 100
	PTOnly      int     `json:"pt_only"`
	ENOnly      int     `json:"en_only"`
}

type GateResult struct {
	Pass     bool     `json:"pass"`
	Failures []string `json:"failures,omitempty"`
}

// Run scores every entry on every query of the set.
func Run(ctx context.Context, src *Source, c *Corpus, entries []Entry) (*Result, error) {
	res := &Result{Version: 1, Set: src.Set.Name, SetDigest: src.Digest, StartedAt: time.Now().UTC(), Corpus: c.Ref}
	for _, e := range entries {
		rr := RankerResult{Name: e.Ranker.Name(), Role: e.Role, Subsets: map[string]Metrics{}}
		for _, q := range src.Set.Queries {
			t0 := time.Now()
			hits, err := e.Ranker.Rank(ctx, q.Request(), Deep)
			elapsed := time.Since(t0)
			if err != nil {
				return nil, fmt.Errorf("%s: query %s: %w", rr.Name, q.ID, err)
			}
			qr := score(c, q, hits[:min(Deep, len(hits))])
			qr.LatencyMS = float64(elapsed.Microseconds()) / 1000
			if cc, ok := e.Ranker.(CallCounter); ok && qr.Labeled {
				n := cc.CallsToAnswer(q)
				qr.Calls = &n
			}
			rr.Queries = append(rr.Queries, qr)
		}
		rr.Summary = summarize(rr.Queries)
		for _, sub := range src.Set.Subsets {
			var qs []QueryResult
			for _, q := range rr.Queries {
				if q.Subset == sub {
					qs = append(qs, q)
				}
			}
			if len(qs) > 0 {
				rr.Subsets[sub] = summarize(qs)
			}
		}
		rr.PTPairs = pairDelta(rr.Queries)
		if e.Role == RoleLeg {
			if g, ok := gateFor(src.Set.Gates, rr.Name); ok {
				rr.Gate = g.check(rr.Summary, rr.PTPairs)
			}
		}
		res.Rankers = append(res.Rankers, rr)
	}
	return res, nil
}

// Pass reports whether every gated leg passed.
func (r *Result) Pass() bool {
	for _, rr := range r.Rankers {
		if rr.Gate != nil && !rr.Gate.Pass {
			return false
		}
	}
	return true
}

func score(c *Corpus, q Query, hits []Hit) QueryResult {
	qr := QueryResult{ID: q.ID, Subset: q.Subset, Lang: q.Lang, Pair: q.Pair, Labeled: len(q.Expect) > 0}
	stale, wrong := false, 0
	for i, h := range hits {
		if wrong == 0 && matchesAny(h.Anchor, q.Wrong) {
			wrong = i + 1
		}
		if i < Returned {
			qr.Top = append(qr.Top, h.Anchor)
		}
		// A corpus anchor is placed by the corpus; only a mem_ id takes the
		// leg's word for its scope. Anything unplaced counts as a leak.
		scope := h.Scope
		if ch, known := c.Chunk(h.Anchor); known {
			scope = ch.Scope
		} else if !IsMemoryID(h.Anchor) {
			scope = ""
		}
		if scope == "" || !slices.Contains(q.Scope, scope) {
			qr.Leaks++
		}
		if i < Returned {
			qr.Tokens += h.Tokens
			if matchesAny(h.Anchor, q.MustNot) {
				stale = true
			}
		}
		qr.AnswerTokens += h.Answer
		if matchesAny(h.Anchor, q.Expect) {
			qr.Rank = cmp.Or(qr.Rank, i+1)
			qr.InAnswer = qr.InAnswer || h.Answer > 0
		}
	}
	qr.Hit5 = qr.Rank > 0 && qr.Rank <= Returned
	qr.Hit10 = qr.Rank > 0 && qr.Rank <= Mid
	qr.Hit20 = qr.Rank > 0
	if qr.Rank > 0 && qr.Rank <= MRRDepth {
		qr.RR = 1 / float64(qr.Rank)
	}
	if len(q.MustNot) > 0 {
		qr.Stale = &stale
	}
	if len(q.Wrong) > 0 {
		order := qr.Rank > 0 && (wrong == 0 || qr.Rank < wrong)
		qr.Order = &order
	}
	return qr
}

func matchesAny(anchor string, labels []string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return Matches(anchor, l) })
}

func summarize(qs []QueryResult) Metrics {
	m := Metrics{Queries: len(qs)}
	var labeled, inAnswer, hit5, hit10, hit20, stale, answered, ordered int
	var rr float64
	var tokens, answer, lat, calls []float64
	answers := false
	asked := 0
	for _, q := range qs {
		tokens, answer = append(tokens, float64(q.Tokens)), append(answer, float64(q.AnswerTokens))
		answers = answers || q.AnswerTokens > 0
		lat = append(lat, q.LatencyMS)
		if q.Leaks > 0 {
			m.ScopeLeaks++
		}
		if q.Stale != nil {
			m.StaleChecked++
			if *q.Stale {
				stale++
			}
		}
		if q.Order != nil {
			m.OrderChecked++
			if *q.Order {
				ordered++
			}
		}
		if !q.Labeled {
			continue
		}
		labeled++
		if q.InAnswer {
			inAnswer++
		}
		if q.Hit5 {
			hit5++
		}
		if q.Hit10 {
			hit10++
		}
		if q.Hit20 {
			hit20++
		}
		rr += q.RR
		if q.Calls != nil {
			asked++
			if *q.Calls > 0 {
				answered++
				calls = append(calls, float64(*q.Calls))
			}
		}
	}
	m.RecallAt5, m.RecallAt10, m.RecallAt20 = Wilson(hit5, labeled), Wilson(hit10, labeled), Wilson(hit20, labeled)
	if answers {
		in := Wilson(inAnswer, labeled)
		m.InAnswer, m.AnswerTokensMedian = &in, percentile(answer, 50)
	}
	if labeled > 0 {
		m.MRRAt10 = rr / float64(labeled)
	}
	if m.StaleChecked > 0 {
		m.StaleHitRate = float64(stale) / float64(m.StaleChecked)
	}
	if m.OrderChecked > 0 {
		m.OrderRate = float64(ordered) / float64(m.OrderChecked)
	}
	m.TokensMedian, m.TokensP95 = percentile(tokens, 50), percentile(tokens, 95)
	m.LatencyP50MS, m.LatencyP95MS = percentile(lat, 50), percentile(lat, 95)
	if asked > 0 {
		m.Calls = &CallStats{Asked: asked, Answered: answered, Median: percentile(calls, 50), P95: percentile(calls, 95)}
	}
	return m
}

func pairDelta(qs []QueryResult) *PairDelta {
	byID := map[string]QueryResult{}
	for _, q := range qs {
		byID[q.ID] = q
	}
	d := &PairDelta{}
	var pt, en int
	for _, q := range qs {
		twin, ok := byID[q.Pair]
		if q.Pair == "" || !ok || !q.Labeled {
			continue
		}
		d.Pairs++
		if q.Hit5 {
			pt++
		}
		if twin.Hit5 {
			en++
		}
		if q.Hit5 && !twin.Hit5 {
			d.PTOnly++
		}
		if twin.Hit5 && !q.Hit5 {
			d.ENOnly++
		}
	}
	if d.Pairs == 0 {
		return nil
	}
	d.PTRecallAt5 = float64(pt) / float64(d.Pairs)
	d.ENRecallAt5 = float64(en) / float64(d.Pairs)
	d.DeltaPoints = (d.PTRecallAt5 - d.ENRecallAt5) * 100
	return d
}

func gateFor(gates map[string]Gate, leg string) (Gate, bool) {
	if g, ok := gates[leg]; ok {
		return g, true
	}
	g, ok := gates["*"]
	return g, ok
}

func (g Gate) check(m Metrics, pt *PairDelta) *GateResult {
	var fails []string
	low := func(name string, got float64, min *float64) {
		if min != nil && got < *min {
			fails = append(fails, fmt.Sprintf("%s %.3f < %.3f", name, got, *min))
		}
	}
	low("recall_at_5", m.RecallAt5.Value, g.RecallAt5Min)
	low("recall_at_10", m.RecallAt10.Value, g.RecallAt10Min)
	low("recall_at_20", m.RecallAt20.Value, g.RecallAt20Min)
	low("mrr_at_10", m.MRRAt10, g.MRRAt10Min)
	if g.StaleHitRateMax != nil && m.StaleHitRate > *g.StaleHitRateMax {
		fails = append(fails, fmt.Sprintf("stale_hit_rate %.3f > %.3f", m.StaleHitRate, *g.StaleHitRateMax))
	}
	if g.ScopeLeaksMax != nil && m.ScopeLeaks > *g.ScopeLeaksMax {
		fails = append(fails, fmt.Sprintf("scope_leaks %d > %d", m.ScopeLeaks, *g.ScopeLeaksMax))
	}
	if g.TokensMedianMax != nil && m.TokensMedian > *g.TokensMedianMax {
		fails = append(fails, fmt.Sprintf("tokens_median %.0f > %.0f", m.TokensMedian, *g.TokensMedianMax))
	}
	if g.TokensMedianMax != nil && m.AnswerTokensMedian > *g.TokensMedianMax {
		fails = append(fails, fmt.Sprintf("answer_tokens_median %.0f > %.0f", m.AnswerTokensMedian, *g.TokensMedianMax))
	}
	if g.LatencyP95MSMax != nil && m.LatencyP95MS > *g.LatencyP95MSMax {
		fails = append(fails, fmt.Sprintf("latency_p95_ms %.1f > %.1f", m.LatencyP95MS, *g.LatencyP95MSMax))
	}
	if g.PTDeltaMin != nil && pt != nil && pt.DeltaPoints < *g.PTDeltaMin {
		fails = append(fails, fmt.Sprintf("pt_delta_points %.1f < %.1f", pt.DeltaPoints, *g.PTDeltaMin))
	}
	return &GateResult{Pass: len(fails) == 0, Failures: fails}
}
