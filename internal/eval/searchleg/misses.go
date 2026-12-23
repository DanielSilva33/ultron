package searchleg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// MissDepth is how deep each leg is read on its own, past its cut: whole,
// or to this many sections. Only this analysis reads that deep; the fusion
// still takes the config's depth of it.
const MissDepth = docs.DeepLimit

// RoomCuts are the own-cut sizes the room line is counted for.
var RoomCuts = []int{10, 20, 50}

// Reason codes: why a labeled query's answer is not in the top 5. One per
// miss, the first that holds, in this order.
const (
	NotIndexed  = "not-indexed"  // no chunk (or memory) of the index is under any expected label
	OutOfScope  = "out-of-scope" // the answer sits in a scope the query does not read: a set defect
	Superseded  = "superseded"   // every answer section is superseded or quarantined, which a default search leaves out
	Capped      = "capped"       // in the top 20 until the per-file cap dropped it
	Prior       = "prior"        // the priors alone moved it out (of the top 20, or from the top 5 to 6-20)
	DeepMemory  = "deep-memory"  // a memory answer the memory leg does not return within the depth
	Split       = "split"        // a piece boundary splits the query's words across the answer section
	DeepLexical = "deep-lexical" // only the vector leg holds it within the depth
	DeepVector  = "deep-vector"  // only the lexical leg holds it within the depth
	Unmatched   = "unmatched"    // no leg ranks it at any depth, each read whole: room cannot bring it in
	DeepBoth    = "deep-both"    // neither leg holds it within the depth: never a candidate
	Outranked   = "outranked"    // a candidate the ranking left below the top 5 (6-20, or lower with every leg holding it)
)

// Codes is the report order.
var Codes = []string{NotIndexed, OutOfScope, Superseded, Capped, Prior, DeepMemory, Split, DeepLexical, DeepVector, Unmatched, DeepBoth, Outranked}

// facts is what one miss is classified from. A rank is 1-based, 0 absent.
type facts struct {
	indexed, inScope, superseded bool
	memory                       bool // every expected label is a memory id
	split                        bool
	noVector                     bool // the config ran without a vector leg
	depth                        int  // the fusion's leg depth
	lex, vec, mem                int  // rank in each leg alone, read to MissDepth
	pre, prior, post             int  // fused: no priors and no cap; priors, no cap; live
	pool                         int  // position in the union pool, 0 absent
	lexAll, vecAll               bool // the leg was read whole: a rank of 0 is no match, not a deeper one
	lexOwn, vecOwn               int  // rank among the hits of the answer's own root class
}

func top(rank, n int) bool { return rank > 0 && rank <= n }

func classify(f facts) string {
	switch {
	case !f.indexed:
		return NotIndexed
	case !f.inScope:
		return OutOfScope
	case f.superseded:
		return Superseded
	case top(f.post, eval.Deep):
		// The cap only removes hits, so a survivor it cannot have lowered.
		if top(f.pre, eval.Returned) {
			return Prior
		}
		return Outranked
	case top(f.prior, eval.Deep):
		return Capped
	case top(f.pre, eval.Deep):
		return Prior
	case f.memory:
		if top(f.mem, f.depth) {
			return Outranked
		}
		return DeepMemory
	case f.split:
		return Split
	}
	lex, vec := top(f.lex, f.depth), top(f.vec, f.depth)
	switch {
	case f.noVector && lex, lex && vec:
		return Outranked
	case f.lex == 0 && f.lexAll && (f.noVector || f.vec == 0 && f.vecAll):
		return Unmatched
	case f.noVector, vec:
		return DeepLexical
	case lex:
		return DeepVector
	}
	return DeepBoth
}

// Miss is one row: ids, ranks and a code, never query or document text.
type Miss struct {
	ID     string
	Class  string // EN or PT, identifier or prose
	Pieces int    // pieces of the largest answer section; 0 when none is indexed
	// NoVector: a piece of an answer section has no vector (the scanner
	// flags it, or the embedder refused it).
	NoVector bool
	Code     string
	// Answer is the class and root of the first expected section, as
	// class/root. AboveLex and AboveVec count what the leg ranks above the
	// answer, by class/root, the three largest; Top is the same over the
	// live top 5. Root names only, never a path.
	Answer, AnswerClass     string
	AboveLex, AboveVec, Top string
	facts
}

// place names a hit's class and root; a memory row has neither.
func place(h domain.SearchHit, roots domain.DocRoots) (class, name string) {
	if h.Doc == "" {
		return "memory-row", "-"
	}
	name, _, _ = strings.Cut(h.Doc, "/")
	return cmp.Or(roots[name].Class, domain.RootDocs), name
}

// standing is the answer's rank among the hits of its own class, and what
// stands above it. rank is 1-based; 0 (absent) counts nothing.
func standing(hits []domain.SearchHit, rank int, roots domain.DocRoots) (own int, above string) {
	if rank < 1 || rank > len(hits) {
		return 0, "-"
	}
	class, _ := place(hits[rank-1], roots)
	own = 1
	for _, h := range hits[:rank-1] {
		if c, _ := place(h, roots); c == class {
			own++
		}
	}
	return own, tally(hits[:rank-1], roots)
}

// tally counts hits by class/root, the three largest first.
func tally(hits []domain.SearchHit, roots domain.DocRoots) string {
	n := map[string]int{}
	for _, h := range hits {
		c, name := place(h, roots)
		n[c+"/"+name]++
	}
	keys := make([]string, 0, len(n))
	for k := range n {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return cmp.Or(cmp.Compare(n[b], n[a]), cmp.Compare(a, b)) })
	for i, k := range keys {
		keys[i] = fmt.Sprintf("%s %d", k, n[k])
	}
	if len(keys) == 0 {
		return "-"
	}
	return strings.Join(keys[:min(len(keys), 3)], ", ")
}

// Room counts the misses outside a leg's cut that an own cut of n for the
// memory class would bring into that leg: the most room per corpus can do.
func (r *MissReport) Room(n int) int {
	out := 0
	for _, m := range r.Rows {
		lex := !top(m.lex, r.Depth) && top(m.lexOwn, n)
		vec := !r.NoVector && !top(m.vec, r.Depth) && top(m.vecOwn, n)
		if m.AnswerClass == domain.RootMemory && (lex || vec) && slices.Contains([]string{DeepLexical, DeepVector, DeepBoth}, m.Code) {
			out++
		}
	}
	return out
}

// MissReport is the miss analysis of one config over a set.
type MissReport struct {
	Set, Config string
	Depth       int // the fusion's leg depth
	NoVector    bool
	Labeled     int
	Hit5, Hit20 int
	Rows        []Miss
	// The union pool: each leg's top Depth, deduped by section. InPool
	// counts the labeled queries whose answer it holds: the recall a
	// reranker over the pool could reach, and no more.
	InPool           int
	PoolP50, PoolMax int
}

// Class names a query without its text: the set's language, and whether
// the identifier tokenizer finds a name in it (an item id, a path, a
// dotted, snake or camel name).
func Class(q eval.Query) string {
	kind := "prose"
	if len(ident.Tokens(q.Query)) > 0 {
		kind = "identifier"
	}
	return strings.ToUpper(q.Lang) + " " + kind
}

func rankOf(hits []domain.SearchHit, labels []string) int {
	for i, h := range hits {
		if slices.ContainsFunc(labels, func(l string) bool { return eval.Matches(h.ID, l) }) {
			return i + 1
		}
	}
	return 0
}

// Misses explains every labeled query of the set whose answer cfg does not
// return in the top 5. It reads each leg to MissDepth once and replays the
// fusion three times over those legs.
func (ix *Index) Misses(ctx context.Context, set *eval.Set, cfg Config) (*MissReport, error) {
	if cfg.Tune.BM25 {
		return nil, errors.New("misses: the BM25 rescore depends on the leg depth; analyse a config without it")
	}
	l, err := ix.ranker(ctx, cfg, MissDepth)
	if err != nil {
		return nil, err
	}
	roots := l.svc.Docs.Allowed()
	space := ""
	if cfg.Vector {
		header := cmp.Or(cfg.Header, domain.HeaderFull)
		space = domain.EmbedSpace{Model: ix.emb.Model, Header: header}.Key()
	}
	live := cfg.Tune.Fuse
	noCap, bare := live, live
	noCap.PerDoc = -1
	bare.PerDoc, bare.NoPriors = -1, true
	rep := &MissReport{Set: set.Name, Config: cfg.Name, Depth: cmp.Or(live.Depth, domain.LegDepth),
		NoVector: !cfg.Vector || cfg.Tune.NoVector}
	var poolSizes []int
	reader, mem := postgres.Reader{Pool: ix.Pool()}, postgres.Memory{Pool: ix.Pool()}
	now := time.Now()
	for _, q := range set.Queries {
		if len(q.Expect) == 0 {
			continue
		}
		rep.Labeled++
		legs, err := l.svc.Legs(ctx, search.Query{Text: q.Query, Scopes: q.Scope, K: api.SearchMaxK}, MissDepth)
		if err != nil {
			return nil, fmt.Errorf("misses: query %s: %w", q.ID, err)
		}
		text := QueryText(q.Query)
		f := facts{depth: rep.Depth, noVector: rep.NoVector, memory: true,
			lex: rankOf(legs.Lexical, q.Expect), vec: rankOf(legs.Vector, q.Expect), mem: rankOf(legs.Memory, q.Expect),
			pre:   rankOf(domain.FuseWith(bare, legs.Ranked(), text, now), q.Expect),
			prior: rankOf(domain.FuseWith(noCap, legs.Ranked(), text, now), q.Expect),
			post:  rankOf(domain.FuseWith(live, legs.Ranked(), text, now), q.Expect)}
		f.lexAll, f.vecAll = len(legs.Lexical) < MissDepth, len(legs.Vector) < MissDepth
		var aboveLex, aboveVec string
		f.lexOwn, aboveLex = standing(legs.Lexical, f.lex, roots)
		f.vecOwn, aboveVec = standing(legs.Vector, f.vec, roots)
		fused := domain.FuseWith(live, legs.Ranked(), text, now)
		pool := legs.Pool(rep.Depth)
		poolSizes = append(poolSizes, len(pool))
		if f.pool = rankOf(pool, q.Expect); f.pool > 0 {
			rep.InPool++
		}
		if top(f.post, eval.Deep) {
			rep.Hit20++
		}
		if top(f.post, eval.Returned) {
			rep.Hit5++
			continue
		}
		m := Miss{ID: q.ID, Class: Class(q), AboveLex: aboveLex, AboveVec: aboveVec, Answer: "-",
			Top: tally(fused[:min(len(fused), eval.Returned)], roots)}
		for _, label := range q.Expect {
			if !eval.IsMemoryID(label) {
				var name string
				m.AnswerClass, name = place(domain.SearchHit{Doc: label}, roots)
				m.Answer = m.AnswerClass + "/" + name
				break
			}
		}
		live := 0 // answer sections a default search may return
		for _, label := range q.Expect {
			if eval.IsMemoryID(label) {
				got, ok, err := mem.Get(ctx, label)
				if err != nil {
					return nil, fmt.Errorf("misses: query %s: %w", q.ID, err)
				}
				if ok {
					f.indexed = true
					if slices.Contains(q.Scope, got.Scope) {
						f.inScope = true
						if got.Status == domain.MemoryActive {
							live++
						}
					}
				}
				continue
			}
			f.memory = false
			aq := domain.AnswerQuery{Text: text, Idents: ident.Tokens(text), Space: space}
			path, slug, section := strings.Cut(label, "#")
			aq.Path, aq.WholeDoc = path, !section
			if section {
				aq.Slug = &slug
			}
			secs, err := reader.AnswerSections(ctx, aq)
			if err != nil {
				return nil, fmt.Errorf("misses: query %s: %w", q.ID, err)
			}
			for _, s := range secs {
				f.indexed = true
				if !slices.Contains(q.Scope, s.Scope) {
					continue
				}
				f.inScope = true
				if s.Status == domain.DocSuperseded || s.Status == domain.DocQuarantined {
					continue
				}
				live++
				m.Pieces = max(m.Pieces, s.Pieces)
				if space != "" && s.Embedded < s.Pieces {
					m.NoVector = true
				}
				if s.Pieces > 1 && s.Terms > s.BestTerms {
					f.split = true
				}
			}
		}
		f.superseded = f.inScope && live == 0
		m.facts, m.Code = f, classify(f)
		rep.Rows = append(rep.Rows, m)
	}
	if slices.Sort(poolSizes); len(poolSizes) > 0 {
		rep.PoolP50, rep.PoolMax = poolSizes[len(poolSizes)/2], poolSizes[len(poolSizes)-1]
	}
	return rep, nil
}

// CodeCount is one summary line. Out20 of the code's Count misses are also
// outside the top 20, so fixing the code lifts R@20 by that many at most
// and R@5 by Count at most.
type CodeCount struct {
	Code         string
	Count, Out20 int
	R5, R20      float64 // the ceilings if every miss of the code were returned in the top 5
}

// Summary counts the rows per code, in Codes order, codes without a row
// left out.
func (r *MissReport) Summary() []CodeCount {
	var out []CodeCount
	for _, code := range Codes {
		c := CodeCount{Code: code}
		for _, m := range r.Rows {
			if m.Code != code {
				continue
			}
			c.Count++
			if !top(m.post, eval.Deep) {
				c.Out20++
			}
		}
		if c.Count == 0 {
			continue
		}
		c.R5 = float64(r.Hit5+c.Count) / float64(r.Labeled)
		c.R20 = float64(r.Hit20+c.Out20) / float64(r.Labeled)
		out = append(out, c)
	}
	return out
}

func rankCell(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprint(n)
}

// Print writes the rows and the summary: ids, classes, ranks, codes and
// counts only.
func (r *MissReport) Print(w io.Writer) {
	ratio := func(n int) float64 {
		if r.Labeled == 0 {
			return 0
		}
		return float64(n) / float64(r.Labeled)
	}
	fmt.Fprintf(w, "pool: config %s: the union of the legs at %d, one entry per section, holds the answer of %d of %d labeled (%.2f); size p50 %d, max %d\n",
		r.Config, r.Depth, r.InPool, r.Labeled, ratio(r.InPool), r.PoolP50, r.PoolMax)
	fmt.Fprintf(w, "misses: set %s, config %s: %d labeled, R@5 %.2f (%d), R@20 %.2f (%d), %d misses\n",
		r.Set, r.Config, r.Labeled, ratio(r.Hit5), r.Hit5, ratio(r.Hit20), r.Hit20, len(r.Rows))
	fmt.Fprintf(w, "ranks: LEX VEC MEM = the answer in each leg alone, read to %d (the fusion takes %d); PRE = fused without priors and per-file cap, PRIOR = with priors, POST = live; POOL = position in the union pool; - = absent\n",
		MissDepth, r.Depth)
	if r.NoVector {
		fmt.Fprintln(w, "no vector leg in this run: a miss is deep-lexical or outranked, never deep-vector or deep-both")
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "QUERY\tCLASS\tLEX\tVEC\tMEM\tPRE\tPRIOR\tPOST\tPIECES\tCODE\tPOOL")
	for _, m := range r.Rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.Class, rankCell(m.lex), rankCell(m.vec), rankCell(m.mem),
			rankCell(m.pre), rankCell(m.prior), rankCell(m.post), rankCell(m.Pieces), m.Code, rankCell(m.pool))
	}
	tw.Flush()
	fmt.Fprintf(w, "standing: ANSWER = class/root of the expected section; LEX VEC = its rank in the leg read to %d (>%d: deeper than read) and, in brackets, among the hits of its own class; ABOVE = what the leg ranks above it, TOP5 = what the live top 5 holds, by class/root\n",
		MissDepth, MissDepth)
	deep := func(rank, own int, all bool) string {
		switch {
		case rank > 0:
			return fmt.Sprintf("%d (%d)", rank, own)
		case all:
			return "-"
		}
		return fmt.Sprintf(">%d", MissDepth)
	}
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "QUERY\tANSWER\tLEX\tVEC\tABOVE-LEX\tABOVE-VEC\tTOP5")
	for _, m := range r.Rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.Answer, deep(m.lex, m.lexOwn, m.lexAll), deep(m.vec, m.vecOwn, m.vecAll),
			m.AboveLex, m.AboveVec, m.Top)
	}
	tw.Flush()
	room := make([]string, len(RoomCuts))
	for i, n := range RoomCuts {
		room[i] = fmt.Sprintf("%d at %d", r.Room(n), n)
	}
	fmt.Fprintf(w, "room: misses outside a leg's cut that an own cut for the %s class would bring into that leg: %s\n", domain.RootMemory, strings.Join(room, ", "))
	multi, bare := 0, 0
	classes := map[string]int{}
	for _, m := range r.Rows {
		classes[m.Class]++
		if m.Pieces > 1 {
			multi++
		}
		if m.NoVector {
			bare++
		}
	}
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CODE\tMISSES\tOUTSIDE-20\tR@5-IF-FIXED\tR@20-IF-FIXED")
	for _, c := range r.Summary() {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%.2f\t%.2f\n", c.Code, c.Count, c.Out20, c.R5, c.R20)
	}
	tw.Flush()
	names := make([]string, 0, len(classes))
	for c := range classes {
		names = append(names, c)
	}
	slices.Sort(names)
	for i, c := range names {
		names[i] = fmt.Sprintf("%s %d", c, classes[c])
	}
	fmt.Fprintf(w, "misses by class: %s; answer section of more than one piece: %d; with a piece that has no vector: %d\n",
		strings.Join(names, ", "), multi, bare)
}
