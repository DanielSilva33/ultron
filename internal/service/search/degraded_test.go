package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type failingVector struct{ err error }

func (f failingVector) Query(context.Context, domain.LexicalQuery) ([]domain.LexicalHit, error) {
	return nil, f.err
}

func TestDegradedNamesThePassThatReadsTheIndex(t *testing.T) {
	busy := fmt.Errorf("%w: %w", domain.ErrIndexing, context.DeadlineExceeded)
	silent := rerankFunc(func(context.Context, string, []string) ([]float64, error) { return nil, context.DeadlineExceeded })
	for _, c := range []struct {
		name   string
		err    error
		rerank Reranker
		want   string
	}{
		{"behind the pass", busy, nil, api.DegradedIndexing},
		{"embedder down", context.DeadlineExceeded, nil, api.DegradedNoVector},
		{"behind the pass, no reranker", busy, silent, api.DegradedIndexing + "," + api.DegradedNoRerank},
	} {
		s := Service{Docs: leverDocs{hits: []domain.LexicalHit{section(1, "a/log.md", "log", "Session log")}}, Store: rerankStore{},
			Vector: failingVector{c.err}, Rerank: c.rerank}
		res, err := s.Search(context.Background(), api.SearchRequest{Text: "log", Project: "demo"})
		if err != nil || res.Degraded != c.want || len(res.Results) != 1 {
			t.Errorf("%s: %q, %d results, %v: want %q and the hit by words", c.name, res.Degraded, len(res.Results), err, c.want)
		}
	}
}
