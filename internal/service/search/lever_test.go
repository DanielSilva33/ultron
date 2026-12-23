package search

import (
	"context"
	"slices"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// leverDocs is a lexical leg that returns fixed sections.
type leverDocs struct{ hits []domain.LexicalHit }

func (d leverDocs) Query(_ context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	return d.hits[:min(len(d.hits), q.Limit)], nil
}
func (d leverDocs) Allowed() domain.DocRoots { return listed(d.hits, domain.DocRoots{}) }

type leverStore struct{ Store }

func (leverStore) SearchMemory(context.Context, domain.MemoryQuery) ([]domain.SearchHit, error) {
	return nil, nil
}
func (leverStore) DocSnippets(context.Context, []int64, int) (map[int64]domain.DocSnippet, error) {
	return nil, nil
}

// The heading path a leg returns reaches the fusion: the section named by
// the query's item id is lifted on its heading text. The slug alone
// (demo-130demo-131-limiter) holds neither id.
func TestRankLiftsTheSectionOnTheHeadingTheLegReturns(t *testing.T) {
	sec := func(id int64, slug, title string) domain.LexicalHit {
		return domain.LexicalHit{ChunkID: id, Status: domain.DocActive, Path: "a/plan.md", Heading: true, Slug: slug, Title: title, Scope: "global"}
	}
	s := Service{Docs: leverDocs{hits: []domain.LexicalHit{sec(1, "session-log", "Session log"),
		sec(2, "demo-130demo-131-limiter", "Plan > DEMO-130/DEMO-131: Limiter")}}, Store: leverStore{}}
	hits, err := s.Rank(context.Background(), Query{Text: "what did DEMO-131 decide", Scopes: []string{"global"}, K: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ID != "a/plan.md#demo-130demo-131-limiter" {
		t.Fatalf("hits %+v, want the DEMO-131 section first", hits)
	}
}

// The pool is what a reranker would get: each leg's top depth, one entry
// per section, every leg's rank 1 before any rank 2.
func TestLegsPoolIsTheDedupedUnionInRankOrder(t *testing.T) {
	hit := func(id string) domain.SearchHit { return domain.SearchHit{ID: id} }
	l := Legs{Lexical: []domain.SearchHit{hit("a"), hit("b"), hit("c"), hit("deep-lex")},
		Vector: []domain.SearchHit{hit("b"), hit("d"), hit("a")}, Memory: []domain.SearchHit{hit("mem_1")}}
	var got []string
	for _, h := range l.Pool(3) {
		got = append(got, h.ID)
	}
	if want := []string{"a", "b", "mem_1", "d", "c"}; !slices.Equal(got, want) {
		t.Fatalf("pool %v, want %v", got, want)
	}
	if n := len(l.Pool(50)); n != 6 {
		t.Fatalf("pool at 50 holds %d, want all 6 sections once", n)
	}
}
