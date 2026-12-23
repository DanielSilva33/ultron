package search

import (
	"context"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

type panicky struct{}

func (panicky) Query(context.Context, domain.LexicalQuery) ([]domain.LexicalHit, error) {
	panic("a text of the owner")
}

// A goroutine of a search is out of the reach of the middleware's recover: a
// panic there would end the brain. It is that part's error instead, and says
// nothing of the value.
func TestAPanicBesideTheSearchIsAnError(t *testing.T) {
	_, err := beside(context.Background(), 0, func(context.Context) (int, error) { panic("a text of the owner") })()
	if err == nil || err.Error() != "panic: string" {
		t.Errorf("beside: %v", err)
	}
	s := Service{Docs: leverDocs{hits: []domain.LexicalHit{section(1, "a/log.md", "log", "Session log")}}, Store: rerankStore{}, Vector: panicky{}}
	hits, _, degraded, err := s.rank(context.Background(), Query{Text: "log", Scopes: []string{"project:demo"}, K: 5}, s.Docs.Allowed())
	if err != nil || degraded == "" || len(hits) != 1 {
		t.Errorf("the vector leg: %v, %q, %d hits", err, degraded, len(hits))
	}
	s.Vector, s.Rerank = nil, rerankFunc(func(context.Context, string, []string) ([]float64, error) { panic("a text of the owner") })
	if hits, _, degraded, err = s.rank(context.Background(), Query{Text: "log", Scopes: []string{"project:demo"}, K: 5}, s.Docs.Allowed()); err != nil || !strings.Contains(degraded, "rerank") || len(hits) != 1 {
		t.Errorf("the reranker: %v, %q, %d hits", err, degraded, len(hits))
	}
}
