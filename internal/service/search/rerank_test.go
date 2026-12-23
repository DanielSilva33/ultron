package search

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type rerankFunc func(ctx context.Context, query string, passages []string) ([]float64, error)

func (f rerankFunc) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	return f(ctx, query, passages)
}

// rerankStore gives every chunk a body naming it, so a passage is traceable.
type rerankStore struct{ leverStore }

func (rerankStore) DocSnippets(_ context.Context, ids []int64, _ int) (map[int64]domain.DocSnippet, error) {
	out := map[int64]domain.DocSnippet{}
	for _, id := range ids {
		out[id] = domain.DocSnippet{Body: "body-" + string(rune('a'+id))}
	}
	return out, nil
}

func section(id int64, file, slug, title string) domain.LexicalHit {
	return domain.LexicalHit{ChunkID: id, Status: domain.DocActive, Path: file, Heading: true, Slug: slug, Title: title, Scope: "global"}
}

// Four sections of four files, first-stage order one..four.
func rerankService(r Reranker) Service {
	return Service{Docs: leverDocs{hits: []domain.LexicalHit{section(1, "a/one.md", "one", "One"), section(2, "a/two.md", "two", "Two"),
		section(3, "a/three.md", "three", "Three"), section(4, "a/four.md", "four", "Four")}}, Store: rerankStore{}, Rerank: r}
}

var firstStage = []string{"a/one.md#one", "a/two.md#two", "a/three.md#three", "a/four.md#four"}

// reversed scores the last passage best.
func reversed(_ context.Context, _ string, passages []string) ([]float64, error) {
	scores := make([]float64, len(passages))
	for i := range scores {
		scores[i] = float64(i)
	}
	return scores, nil
}

func rankIDs(t *testing.T, s Service, query string) ([]string, string) {
	t.Helper()
	res, err := s.Search(context.Background(), api.SearchRequest{Text: query, K: 10})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Results {
		got = append(got, r.ID)
	}
	return got, res.Degraded
}

// The anchor of the three tests below: a reranker that answers decides
// the order, from the heading and the text of each candidate.
func TestRerankOrdersTheFirstStageCandidates(t *testing.T) {
	var seen []string
	s := rerankService(rerankFunc(func(ctx context.Context, q string, passages []string) ([]float64, error) {
		seen = passages
		return reversed(ctx, q, passages)
	}))
	got, degraded := rankIDs(t, s, "plain words")
	want := slices.Clone(firstStage)
	slices.Reverse(want)
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want the reranker's %v", got, want)
	}
	if strings.Contains(degraded, api.DegradedNoRerank) {
		t.Fatalf("degraded %q after a reranker answered", degraded)
	}
	if len(seen) != 4 || seen[0] != "One\nbody-b" {
		t.Fatalf("passages %q, want heading and body per candidate", seen)
	}
	// The pool cap: only the first N are read and reordered.
	s.Tune.RerankN = 2
	if got, _ := rankIDs(t, s, "plain words"); !slices.Equal(got, []string{firstStage[1], firstStage[0], firstStage[2], firstStage[3]}) {
		t.Fatalf("with N=2: %v", got)
	}
}

func TestRerankRunesCapsAPassageWithItsHeading(t *testing.T) {
	var seen []string
	s := rerankService(rerankFunc(func(ctx context.Context, q string, passages []string) ([]float64, error) {
		seen = passages
		return reversed(ctx, q, passages)
	}))
	s.Docs = leverDocs{hits: []domain.LexicalHit{section(1, "a/one.md", "one", "Olá é"), section(2, "a/two.md", "two", "Two")}}
	s.Tune.RerankRunes = 8
	rankIDs(t, s, "plain words")
	if !slices.Equal(seen, []string{"Olá é\nbo", "Two\nbody"}) {
		t.Fatalf("passages %q, want 8 runes each", seen)
	}
}

type longMemory struct{ rerankStore }

func (longMemory) SearchMemory(context.Context, domain.MemoryQuery) ([]domain.SearchHit, error) {
	return []domain.SearchHit{{ID: "mem_1", Kind: "decision", Scope: "global", Title: "Pin it", Body: strings.Repeat("é", 5000), Status: "active"}}, nil
}

// A doc body comes cut from the store and a memory's comes whole: uncut,
// one long memory overflows the model's window for the whole pool.
func TestRerankReadsAMemoryBodyCutLikeADocs(t *testing.T) {
	var seen []string
	s := rerankService(rerankFunc(func(ctx context.Context, q string, passages []string) ([]float64, error) {
		seen = passages
		return reversed(ctx, q, passages)
	}))
	s.Store = longMemory{}
	got, _ := rankIDs(t, s, "plain words")
	if want := "Pin it\n" + strings.Repeat("é", snippetSource); !slices.Contains(seen, want) {
		for _, p := range seen {
			t.Logf("passage of %d runes", len([]rune(p)))
		}
		t.Fatalf("no memory passage of heading plus %d runes", snippetSource)
	}
	if !slices.Contains(got, "mem_1") {
		t.Fatalf("the memory left the answer: %v", got)
	}
}

func TestRerankDownServesTheFirstStageOrder(t *testing.T) {
	for name, r := range map[string]rerankFunc{
		"error": func(context.Context, string, []string) ([]float64, error) {
			return nil, errors.New("connection refused")
		},
		"short reply": func(context.Context, string, []string) ([]float64, error) { return []float64{9}, nil },
		"NaN":         func(context.Context, string, []string) ([]float64, error) { return []float64{math.NaN(), 1, 2, 3}, nil },
		"+Inf": func(context.Context, string, []string) ([]float64, error) {
			return []float64{1, math.Inf(1), 2, 3}, nil
		},
		"-Inf": func(context.Context, string, []string) ([]float64, error) {
			return []float64{math.Inf(-1), 1, 2, 3}, nil
		},
	} {
		got, degraded := rankIDs(t, rerankService(r), "plain words")
		if !slices.Equal(got, firstStage) {
			t.Errorf("%s: order %v, want the first stage's", name, got)
		}
		if degraded != api.DegradedNoVector+","+api.DegradedNoRerank {
			t.Errorf("%s: degraded %q", name, degraded)
		}
	}
	// An eval never scores the fallback as the reranked config.
	s := rerankService(rerankFunc(func(context.Context, string, []string) ([]float64, error) { return nil, errors.New("down") }))
	s.Tune.Strict = true
	if _, err := s.Rank(context.Background(), Query{Text: "plain words", Scopes: []string{"global"}, K: 5}); err == nil {
		t.Error("strict: a failed reranker was scored")
	}
}

// The reranker here ignores its context and answers late with a valid,
// different order: only the budget keeps the first stage's.
func TestRerankSlowServesTheFirstStageOrderWithinTheBudget(t *testing.T) {
	s := rerankService(rerankFunc(func(ctx context.Context, q string, passages []string) ([]float64, error) {
		time.Sleep(400 * time.Millisecond)
		return reversed(ctx, q, passages)
	}))
	s.Tune.RerankWait = 20 * time.Millisecond
	t0 := time.Now()
	got, degraded := rankIDs(t, s, "plain words")
	if took := time.Since(t0); took > 300*time.Millisecond {
		t.Errorf("answered in %v, want about the 20ms budget", took)
	}
	if !slices.Equal(got, firstStage) {
		t.Errorf("order %v, want the first stage's", got)
	}
	if !strings.Contains(degraded, api.DegradedNoRerank) {
		t.Errorf("degraded %q, want no-rerank", degraded)
	}
}

func TestRerankOffIsTheFirstStageAndSaysNothing(t *testing.T) {
	got, degraded := rankIDs(t, rerankService(nil), "plain words")
	if !slices.Equal(got, firstStage) {
		t.Errorf("order %v, want the first stage's", got)
	}
	if degraded != api.DegradedNoVector {
		t.Errorf("degraded %q: a stage that is not configured is not degraded", degraded)
	}
}

type fixedVector struct{ hits []domain.LexicalHit }

func (v fixedVector) Query(context.Context, domain.LexicalQuery) ([]domain.LexicalHit, error) {
	return v.hits, nil
}

// unreadableDocs refuses one root, as the allowlist does after a removal.
type unreadableDocs struct{ leverDocs }

func (d unreadableDocs) Allowed() domain.DocRoots {
	m := d.leverDocs.Allowed()
	delete(m, "gone")
	return m
}

// The reranker's favourite rows are the ones the rules exclude: a section
// of a removed root, and a third section of one file. Neither returns,
// and the section the query names by id stays first.
func TestRerankNeverLiftsAFilteredRowAndKeepsTheExactIDFirst(t *testing.T) {
	lex := []domain.LexicalHit{section(1, "a/log.md", "log", "Session log"), section(2, "a/plan.md", "demo-130", "Plan > DEMO-130: limits"),
		section(3, "a/log.md", "tue", "Tuesday"), section(4, "a/log.md", "wed", "Wednesday"), section(5, "a/other.md", "other", "Other")}
	var seen []string
	s := Service{Docs: unreadableDocs{leverDocs{hits: lex}}, Store: rerankStore{},
		Vector: fixedVector{hits: []domain.LexicalHit{section(6, "gone/secret.md", "s", "Gone")}},
		Rerank: rerankFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
			seen = passages
			scores := make([]float64, len(passages))
			for i, p := range passages {
				switch {
				case strings.HasPrefix(p, "Gone"), strings.HasPrefix(p, "Wednesday"):
					scores[i] = 100
				case strings.HasPrefix(p, "Tuesday"):
					scores[i] = 90
				case strings.HasPrefix(p, "Session log"):
					scores[i] = 80
				case strings.HasPrefix(p, "Other"):
					scores[i] = 70
				}
			}
			return scores, nil
		})}
	got, degraded := rankIDs(t, s, "what did DEMO-130 limit")
	if degraded != "" {
		t.Fatalf("degraded %q", degraded)
	}
	want := []string{"a/plan.md#demo-130", "a/log.md#wed", "a/log.md#tue", "a/other.md#other"}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v\nwant %v (id first, reranked, two per file)", got, want)
	}
	if len(seen) != 5 || slices.ContainsFunc(seen, func(p string) bool { return strings.HasPrefix(p, "Gone") }) {
		t.Fatalf("the reranker read %d passages, an unreadable one among them: %q", len(seen), seen)
	}
}
