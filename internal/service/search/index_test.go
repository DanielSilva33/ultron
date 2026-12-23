package search

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// manyMemories finds n memories, best first, each with a long body.
type manyMemories struct {
	memoryLeg
	n int
}

func (l manyMemories) SearchMemory(context.Context, domain.MemoryQuery) ([]domain.SearchHit, error) {
	var out []domain.SearchHit
	for i := range l.n {
		out = append(out, domain.SearchHit{ID: fmt.Sprintf("mem_%02d", i+1), Kind: "fact", Scope: "global", Title: "Port", Tier: "curated", Status: "active",
			Body: strings.Repeat("the port is 5441 ", 20)})
	}
	return out, nil
}

// The full lines are followed by the next results as an id and a title: in
// what is left of the budget and at most 150 tokens more, ten rows in all.
func TestAnIndexFollowsTheFirstFive(t *testing.T) {
	ask := func(n int, req api.SearchRequest) (full, brief []string, res api.SearchResponse) {
		t.Helper()
		req.Text = "port"
		res, err := Service{Docs: fakeDocs{}, Store: manyMemories{n: n}}.Search(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		sum := 0
		for _, r := range res.Results {
			if sum += mdchunk.EstimateTokens(r.Line()); !r.Brief {
				if full = append(full, r.ID); len(brief) > 0 || r.Snippet == "" {
					t.Errorf("a full line after a title, or one without its snippet: %+v", res.Results)
				}
				continue
			}
			if brief = append(brief, r.ID); r.Snippet != "" || r.Line() != r.ID+" · Port" {
				t.Errorf("brief %q, snippet %q", r.Line(), r.Snippet)
			}
		}
		if len(brief) > 0 {
			sum += mdchunk.EstimateTokens(api.SearchIndexHead)
		}
		if sum != res.Tokens || res.More != n-len(res.Results) {
			t.Errorf("tokens %d, the lines add up to %d; more %d of %d", res.Tokens, sum, res.More, n)
		}
		return full, brief, res
	}
	ids := func(from, to int) (out []string) {
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf("mem_%02d", i))
		}
		return out
	}
	for name, c := range map[string]struct {
		n    int
		req  api.SearchRequest
		full []string
		last int // of the index; 0 = no index
	}{
		"the default":                {14, api.SearchRequest{}, ids(1, 5), 10},
		"a list that ends":           {7, api.SearchRequest{}, ids(1, 5), 7},
		"nothing after the five":     {5, api.SearchRequest{}, ids(1, 5), 0},
		"fewer full lines":           {14, api.SearchRequest{K: 2}, ids(1, 2), 7},
		"more lines, fewer titles":   {14, api.SearchRequest{K: 6}, ids(1, 6), 10},
		"what the budget left out":   {14, api.SearchRequest{MaxTokens: 200}, ids(1, 3), 8},
		"more lines, a tight budget": {14, api.SearchRequest{K: 6, MaxTokens: 200}, ids(1, 3), 8},
	} {
		full, brief, _ := ask(c.n, c.req)
		var want []string
		if c.last > 0 {
			want = ids(len(c.full)+1, c.last)
		}
		if !slices.Equal(full, c.full) || !slices.Equal(brief, want) {
			t.Errorf("%s: full %v, index %v; want %v and %v", name, full, brief, c.full, want)
		}
	}
}

// Long ids: the index stops at 150 tokens past the budget, whatever is left.
func TestTheIndexStaysWithinItsTokens(t *testing.T) {
	var hits []domain.SearchHit
	for i := range 10 {
		hits = append(hits, domain.SearchHit{ID: fmt.Sprintf("mem_%d%s", i, strings.Repeat("x", 200)), Kind: "fact", Title: strings.Repeat("t", 60), Body: "b", Tier: "curated", Status: "active"})
	}
	full := mdchunk.EstimateTokens(Result(hits[0], "b").Line())
	for _, budget := range []int{5 * full, 5*full + 100, full - 1} {
		lines, tokens := Answer(hits, "b", 5, budget)
		shown := len(lines)
		if shown == 0 || !lines[shown-1].Brief || shown == len(hits) {
			t.Fatalf("budget %d: %d lines", budget, shown)
		}
		next := lines[shown-1]
		next.ID = hits[shown].ID
		if tokens > budget+api.SearchIndexTokens || tokens+mdchunk.EstimateTokens(next.Line()) <= budget+api.SearchIndexTokens {
			t.Errorf("budget %d: %d tokens in %d lines, want as many as fit in %d", budget, tokens, shown, budget+api.SearchIndexTokens)
		}
	}
}

// ULTRON-47: a memory moved up never takes the full line of a document that
// fits; what fits no more is listed by its title.
func TestAMemoryMovedUpIsPassedOverWhenItDoesNotFit(t *testing.T) {
	hit := func(id string, body int) domain.SearchHit {
		return domain.SearchHit{ID: id, Kind: "fact", Title: "t", Body: strings.Repeat("b", body), Tier: "curated", Status: "active"}
	}
	memory := hit("mem", 150)
	memory.Placed = true
	hits := []domain.SearchHit{hit("one", 150), memory, hit("two", 10), hit("three", 150)}
	size := func(h domain.SearchHit) int { return mdchunk.EstimateTokens(Result(h, "b").Line()) }
	one, mem, two := size(hits[0]), size(hits[1]), size(hits[2])
	for budget, want := range map[int]string{
		one + two:           "one two | mem three",
		one + mem - 1:       "one two | mem three",
		one + mem:           "one mem | two three",
		one + mem + two:     "one mem two | three",
		one + mem + two + 1: "one mem two | three",
	} {
		lines, tokens := Answer(hits, "b", 5, budget)
		var got []string
		for _, l := range lines {
			if l.Brief && !slices.Contains(got, "|") {
				got = append(got, "|")
			}
			got = append(got, l.ID)
		}
		if strings.Join(got, " ") != want || tokens > budget+api.SearchIndexTokens {
			t.Errorf("budget %d: %q in %d tokens, want %q", budget, got, tokens, want)
		}
	}
	if hits[1].ID != "mem" {
		t.Error("the list given was changed")
	}
}

// A title alone still says that its result is not a plain current one.
func TestABriefLineKeepsItsWarning(t *testing.T) {
	for want, r := range map[string]api.SearchResult{
		"a.md#x · Deploy > Rotate":                            {Status: "active"},
		"a.md#x · Deploy > Rotate · [superseded]":             {Status: "superseded"},
		"a.md#x · Deploy > Rotate · [active,suspicious]":      {Status: "active,suspicious"},
		"a.md#x · Deploy > Rotate · [harvested]":              {Status: "active", Source: domain.SourceHarvested},
		"a.md#x · Deploy > Rotate · [harvested · superseded]": {Status: "superseded", Source: domain.SourceHarvested},
	} {
		r.ID, r.Title, r.Kind, r.Tier, r.Date, r.Brief = "a.md#x", "Deploy > Rotate", "doc", "curated", "2026-01-19", true
		if got := r.Line(); got != want {
			t.Errorf("line %q, want %q", got, want)
		}
	}
}

// Asking for more lines never shows fewer results than the default does.
func TestALargerKNeverShowsFewerResults(t *testing.T) {
	for k, want := range map[int][2]int{2: {2, 5}, 5: {5, 5}, 6: {6, 4}, 9: {9, 1}, 10: {10, 0}, 11: {11, 0}} {
		res, err := Service{Docs: fakeDocs{}, Store: manyMemories{n: 20}}.Search(context.Background(), api.SearchRequest{Text: "port", K: k, MaxTokens: api.SearchMaxTokens})
		if err != nil {
			t.Fatal(err)
		}
		brief := 0
		for _, r := range res.Results {
			if r.Brief {
				brief++
			}
		}
		if got := [2]int{len(res.Results) - brief, brief}; got != want || res.More != 20-len(res.Results) {
			t.Errorf("k %d: %v lines and titles, %d more, want %v", k, got, res.More, want)
		}
	}
}
