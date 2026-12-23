package eval

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Request is what a leg is told about a query: never the answer key.
type Request struct {
	Text   string
	Lang   string
	Caller string
	Scope  []string
}

// Hit is one result. Tokens is what the leg returns for it, which is what
// an agent pays for. Scope is the scope of a mem_ hit, which the corpus
// cannot place; an empty one counts as a leak. Corpus anchors are always
// placed by the corpus. Answer is the tokens of the line a search prints for
// it, full or by title; 0: the answer does not show it.
type Hit struct {
	Anchor string
	Tokens int
	Scope  string
	Answer int
}

// Ranker is one retrieval leg. Rank returns up to k hits (anchors or mem_
// ids), best first, from what the request's scope may see.
type Ranker interface {
	Name() string
	Rank(ctx context.Context, r Request, k int) ([]Hit, error)
}

// CallCounter is a leg that models an agent's tool calls (the grep baseline).
type CallCounter interface {
	CallsToAnswer(q Query) int
}

// Grep is the baseline: what an agent gets from case-insensitive literal
// grep over the files its scope may read. Each query term is one grep call;
// chunks rank by distinct terms matched, then by total occurrences.
type Grep struct{ c *Corpus }

func NewGrep(c *Corpus) *Grep { return &Grep{c: c} }

func (*Grep) Name() string { return "grep" }

// grepWindow is how many result files an agent reads off one grep call.
const grepWindow = 20

func (g *Grep) Rank(_ context.Context, r Request, k int) ([]Hit, error) {
	terms := Terms(r.Text)
	type scored struct {
		i, terms, occ int
	}
	var hits []scored
	for i, ch := range g.c.Chunks {
		if !slices.Contains(r.Scope, ch.Scope) {
			continue
		}
		s := scored{i: i}
		for _, t := range terms {
			if n := strings.Count(ch.hay, t); n > 0 {
				s.terms++
				s.occ += n
			}
		}
		if s.terms > 0 {
			hits = append(hits, s)
		}
	}
	slices.SortFunc(hits, func(a, b scored) int {
		return cmp.Or(b.terms-a.terms, b.occ-a.occ, strings.Compare(g.c.Chunks[a.i].Anchor, g.c.Chunks[b.i].Anchor))
	})
	out := make([]Hit, 0, min(k, len(hits)))
	for _, h := range hits[:min(k, len(hits))] {
		ch := g.c.Chunks[h.i]
		out = append(out, Hit{Anchor: ch.Anchor, Tokens: ch.Tokens, Scope: ch.Scope})
	}
	return out, nil
}

// CallsToAnswer is the 1-based index of the first grep call, one term per
// call in Terms order, whose file list (sorted, first 20) holds a document
// an expected label points into; 0 when no call does.
func (g *Grep) CallsToAnswer(q Query) int {
	if len(q.Expect) == 0 {
		return 0
	}
	for n, t := range Terms(q.Query) {
		var files []string
		for _, ch := range g.c.Chunks {
			if slices.Contains(q.Scope, ch.Scope) && strings.Contains(ch.hay, t) {
				files = append(files, ch.Doc)
			}
		}
		slices.Sort(files)
		files = slices.Compact(files)
		for _, f := range files[:min(grepWindow, len(files))] {
			for _, l := range q.Expect {
				if Matches(f, l) || strings.HasPrefix(l, f+"#") {
					return n + 1
				}
			}
		}
	}
	return 0
}

// Terms are the words an agent would grep for, most specific first:
// identifiers (digits or -_./ inside) before words, longer words first.
// Stopwords and words under three letters are dropped.
func Terms(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_./", r))
	})
	var ids, words []string
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.Trim(f, "-_./")
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		switch {
		case strings.ContainsFunc(f, func(r rune) bool { return unicode.IsDigit(r) || strings.ContainsRune("-_./", r) }):
			ids = append(ids, f)
		case utf8.RuneCountInString(f) >= 3 && !stopwords[f]:
			words = append(words, f)
		}
	}
	slices.SortStableFunc(words, func(a, b string) int {
		return utf8.RuneCountInString(b) - utf8.RuneCountInString(a)
	})
	return append(ids, words...)
}

var stopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		the and for are but not you all any can her was one our out has had how
		its may new now see two who did get use when what where which while with
		why will would should could shall into from that this these those than then
		there their they them have does done about after before over under again
		also just only very much more most some such each other both being been
		here your yours ours
		que com uma por para como mais mas dos das nos nas num numa pelo pela
		ele ela eles elas isso isto esse essa este esta qual quais quando onde
		porque sem sob sobre entre até ser ter tem são está foi vai pode posso
		usar fazer fica tipo seu sua seus suas meu minha nosso nossa
	`) {
		m[w] = true
	}
	return m
}()
