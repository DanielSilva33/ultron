package searchleg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// Grid is the axes of a sweep. An empty axis stays at the live value. By
// default each axis moves alone around the live config (one row per
// value); Cross runs the full product instead.
type Grid struct {
	K        []int     `json:"k"`
	Depth    []int     `json:"depth"`
	PerDoc   []int     `json:"per_doc"`
	WLexical []float64 `json:"w_lexical"`
	WVector  []float64 `json:"w_vector"`
	WMemory  []float64 `json:"w_memory"`
	Header   []string  `json:"header"`
	Memory   []bool    `json:"memory"`
	BM25     []bool    `json:"bm25"`
	// Recall levers, absent from DefaultGrid.
	IDHeading []bool    `json:"id_heading"` // true is live
	DocPrior  []float64 `json:"doc_prior"`  // strength of the proposed doc prior: 0.5 live, 1 the full prior
	Prior     []float64 `json:"prior"`      // 0 off, 1 the live priors
	// RootPrior is the strength of the root class prior: 0 live (off), 1 the
	// full factors of domain.RootPrior. The classes come from the set's roots.
	RootPrior []float64 `json:"root_prior"`
	// DropClass is a control, not a lever: a root class left out of both doc
	// legs ("none" is live).
	DropClass []string `json:"drop_class"`
	// Second stage, absent from DefaultGrid. Without cross,
	// rerank_n and rerank_runes move under the grid's first model.
	Reranker    []string `json:"reranker"`     // "none" (live) or the run's model id
	RerankN     []int    `json:"rerank_n"`     // candidates handed over; 50 is the stage's default
	RerankRunes []int    `json:"rerank_runes"` // passage cap, heading included; the default is the whole passage
	Cross       bool     `json:"cross"`
}

// MaxConfigs bounds a grid: past it the intervals of a ~100 query set
// cannot tell the rows apart anyway.
const MaxConfigs = 400

// DefaultGrid is one tuning round: the live config and 16 single moves.
var DefaultGrid = Grid{
	K:       []int{20, 60, 100},
	Depth:   []int{20, 50, 100},
	PerDoc:  []int{1, 2, 3},
	WVector: []float64{0.5, 1, 2, 3},
	WMemory: []float64{0.5, 1, 2},
	Header:  Headers,
	Memory:  []bool{true, false},
	BM25:    []bool{false, true},
}

// ParseGrid reads a grid file; an unknown axis is an error, not a no-op.
func ParseGrid(b []byte) (Grid, error) {
	var g Grid
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return Grid{}, fmt.Errorf("sweep grid: %w", err)
	}
	return g, nil
}

var classRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// MaxRerankN bounds the rerank_n axis: two legs of 50 and the memory leg.
const MaxRerankN = 200

// The rerank_runes axis: under 50 a passage is little more than its
// heading, over 2000 no passage is that long.
const (
	MinRerankRunes = 50
	MaxRerankRunes = 2000
)

// model is the first model on the reranker axis, "" when it has none.
func (g Grid) model() string {
	for _, m := range g.Reranker {
		if m != NoReranker {
			return m
		}
	}
	return ""
}

// LiveName is the sweep row of the live config: every axis at rest.
const LiveName = "live"

// point is one config as values; live is where every axis rests.
type point struct {
	k, depth, perDoc int
	w                [3]float64 // doc lexical, doc vector, memory
	header           string
	memory, bm25     bool
	idHeading        bool
	docPrior         float64
	prior            float64
	rootPrior        float64
	dropClass        string // "" is none
	reranker         string // "" is none
	rerankN          int
	rerankRunes      int // 0 is no cap
}

var live = point{k: domain.RRFK, depth: domain.LegDepth, perDoc: domain.MaxPerDoc, w: [3]float64{1, 1, 1},
	header: domain.HeaderFull, memory: true, idHeading: true, docPrior: domain.DocPriorStrength, prior: 1, rerankN: search.RerankPool}

func (p point) name() string {
	var parts []string
	add := func(changed bool, format string, a ...any) {
		if changed {
			parts = append(parts, fmt.Sprintf(format, a...))
		}
	}
	add(p.k != live.k, "k=%d", p.k)
	add(p.depth != live.depth, "depth=%d", p.depth)
	add(p.perDoc != live.perDoc, "perdoc=%d", p.perDoc)
	add(p.w != live.w, "w=%g/%g/%g", p.w[0], p.w[1], p.w[2])
	add(p.header != live.header, "hdr=%s", p.header)
	add(!p.memory, "mem=off")
	add(p.bm25, "bm25=on")
	add(!p.idHeading, "idhead=off")
	add(p.docPrior != live.docPrior, "docprior=%g", p.docPrior)
	add(p.prior != live.prior, "prior=%g", p.prior)
	add(p.rootPrior != live.rootPrior, "rootprior=%g", p.rootPrior)
	add(p.dropClass != "", "drop=%s", p.dropClass)
	add(p.reranker != "", "rerank=%s", p.reranker)
	add(p.rerankN != live.rerankN, "n=%d", p.rerankN)
	add(p.rerankRunes != live.rerankRunes, "runes=%d", p.rerankRunes)
	if len(parts) == 0 {
		return LiveName
	}
	return strings.Join(parts, ",")
}

func (p point) config() Config {
	return Config{Name: p.name(), Vector: true, Header: p.header, Reranker: p.reranker, Tune: search.Tuning{
		RerankN: p.rerankN, RerankRunes: p.rerankRunes,
		Fuse: domain.FuseConfig{K: p.k, Depth: p.depth, PerDoc: p.perDoc, Weights: p.w[:],
			NoIDHeading: !p.idHeading, DocPriorStrength: p.docPrior,
			NoPriors: p.prior == 0, PriorStrength: p.prior, RootStrength: p.rootPrior},
		NoMemory: !p.memory, BM25: p.bm25, DropClass: p.dropClass}}
}

// axis is one dimension: how many values it has and how to set the i-th.
type axis struct {
	n   int
	set func(p *point, i int)
}

func (g Grid) axes() []axis {
	return []axis{
		{len(g.K), func(p *point, i int) { p.k = g.K[i] }},
		{len(g.Depth), func(p *point, i int) { p.depth = g.Depth[i] }},
		{len(g.PerDoc), func(p *point, i int) { p.perDoc = g.PerDoc[i] }},
		{len(g.WLexical), func(p *point, i int) { p.w[0] = g.WLexical[i] }},
		{len(g.WVector), func(p *point, i int) { p.w[1] = g.WVector[i] }},
		{len(g.WMemory), func(p *point, i int) { p.w[2] = g.WMemory[i] }},
		{len(g.Header), func(p *point, i int) { p.header = g.Header[i] }},
		{len(g.Memory), func(p *point, i int) { p.memory = g.Memory[i] }},
		{len(g.BM25), func(p *point, i int) { p.bm25 = g.BM25[i] }},
		{len(g.IDHeading), func(p *point, i int) { p.idHeading = g.IDHeading[i] }},
		{len(g.DocPrior), func(p *point, i int) { p.docPrior = g.DocPrior[i] }},
		{len(g.Prior), func(p *point, i int) { p.prior = g.Prior[i] }},
		{len(g.RootPrior), func(p *point, i int) { p.rootPrior = g.RootPrior[i] }},
		{len(g.DropClass), func(p *point, i int) {
			if p.dropClass = g.DropClass[i]; p.dropClass == NoReranker {
				p.dropClass = ""
			}
		}},
		{len(g.Reranker), func(p *point, i int) {
			if p.reranker = g.Reranker[i]; p.reranker == NoReranker {
				p.reranker = ""
			}
		}},
		{len(g.RerankN), func(p *point, i int) {
			if p.rerankN = g.RerankN[i]; !g.Cross {
				p.reranker = g.model()
			}
		}},
		{len(g.RerankRunes), func(p *point, i int) {
			if p.rerankRunes = g.RerankRunes[i]; !g.Cross {
				p.reranker = g.model()
			}
		}},
	}
}

func (g Grid) valid() error {
	ints := func(name string, vs []int, hi int) error {
		for _, v := range vs {
			if v < 1 || v > hi {
				return fmt.Errorf("sweep grid: %s %d: want 1-%d", name, v, hi)
			}
		}
		return nil
	}
	// A weight of 0 reads as 1 in FuseConfig: drop a leg with memory=false
	// or the reference rows, never with a zero.
	weights := func(name string, vs []float64) error {
		for _, v := range vs {
			if !(v > 0 && v <= 100) {
				return fmt.Errorf("sweep grid: %s %g: want > 0 and <= 100", name, v)
			}
		}
		return nil
	}
	for _, h := range g.Header {
		if !slices.Contains(Headers, h) {
			return fmt.Errorf("sweep grid: header %q: want one of %s", h, strings.Join(Headers, ", "))
		}
	}
	// 0 would read as the live strength in FuseConfig; prior 0 is the off switch.
	for _, v := range g.DocPrior {
		if !(v > 0 && v <= 1) {
			return fmt.Errorf("sweep grid: doc_prior %g: want > 0 to 1 (%g is live, 1 the full prior)", v, domain.DocPriorStrength)
		}
	}
	for _, v := range g.Prior {
		if !(v >= 0 && v <= 1) {
			return fmt.Errorf("sweep grid: prior %g: want 0 (off) to 1 (live)", v)
		}
	}
	for _, v := range g.RootPrior {
		if !(v >= 0 && v <= 4) {
			return fmt.Errorf("sweep grid: root_prior %g: want 0 (off, live) to 4 (1 is the full class prior)", v)
		}
	}
	for _, c := range g.DropClass {
		if !classRe.MatchString(c) {
			return fmt.Errorf("sweep grid: drop_class %q: want %s or a root class", c, NoReranker)
		}
	}
	for _, m := range g.Reranker {
		if m != NoReranker && !modelRe.MatchString(m) {
			return fmt.Errorf("sweep grid: reranker %q: want %s or a model id", m, NoReranker)
		}
	}
	if len(g.RerankN)+len(g.RerankRunes) > 0 && g.model() == "" {
		return fmt.Errorf("sweep grid: rerank_n and rerank_runes need a model on the reranker axis")
	}
	for _, v := range g.RerankRunes {
		if v < MinRerankRunes || v > MaxRerankRunes {
			return fmt.Errorf("sweep grid: rerank_runes %d: want %d-%d", v, MinRerankRunes, MaxRerankRunes)
		}
	}
	for _, err := range []error{ints("k", g.K, 1000), ints("rerank_n", g.RerankN, MaxRerankN), ints("depth", g.Depth, docs.MaxLimit), ints("per_doc", g.PerDoc, 20),
		weights("w_lexical", g.WLexical), weights("w_vector", g.WVector), weights("w_memory", g.WMemory)} {
		if err != nil {
			return err
		}
	}
	return nil
}

// Configs expands the grid. Three rows always lead: the answer without the
// vector leg, the vector leg alone, and the live config.
func (g Grid) Configs() ([]Config, error) {
	if err := g.valid(); err != nil {
		return nil, err
	}
	points := []point{live}
	if g.Cross {
		for _, a := range g.axes() {
			if a.n == 0 {
				continue
			}
			if len(points)*a.n > MaxConfigs {
				return nil, fmt.Errorf("sweep grid: over %d configs", MaxConfigs)
			}
			next := make([]point, 0, len(points)*a.n)
			for _, p := range points {
				for i := range a.n {
					q := p
					a.set(&q, i)
					next = append(next, q)
				}
			}
			points = next
		}
		points = append([]point{live}, points...)
	} else {
		for _, a := range g.axes() {
			for i := range a.n {
				p := live
				a.set(&p, i)
				points = append(points, p)
			}
		}
	}
	out := []Config{
		{Name: "degraded"},
		{Name: "vector-only", Vector: true, Tune: search.Tuning{NoLexical: true, NoMemory: true}},
	}
	seen := map[point]bool{}
	for _, p := range points {
		if p.reranker == "" {
			p.rerankN, p.rerankRunes = live.rerankN, live.rerankRunes // without a model it is the live row
		}
		if p.prior == 0 {
			p.rootPrior = live.rootPrior // no priors at all: the class prior does nothing
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p.config())
	}
	if len(out) > MaxConfigs {
		return nil, fmt.Errorf("sweep grid: over %d configs", MaxConfigs)
	}
	return out, nil
}
