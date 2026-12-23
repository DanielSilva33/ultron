package report

import (
	"context"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type onePick struct{ Store }

func (onePick) ProbePicks(context.Context, string, time.Time, time.Time, domain.DocRoots, int) ([]domain.ProbePick, error) {
	return []domain.ProbePick{{ID: "mem_2", Title: "Port", Scope: "global"}}, nil
}

type twoLines struct{ brief bool }

func (s twoLines) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{Results: []api.SearchResult{{ID: "mem_1"}, {ID: "mem_2", Brief: s.brief}}}, nil
}

// The probe asks for the first five: a title behind them is not found.
func TestTheProbeDoesNotCountATitle(t *testing.T) {
	for brief, want := range map[bool]int{false: 1, true: 0} {
		svc := Service{Store: onePick{}, Search: twoLines{brief}, Roots: func() domain.DocRoots { return nil }}
		if p, err := svc.Probe(context.Background(), "demo-app", time.Now()); err != nil || p.Found != want || len(p.Pieces) != 1 {
			t.Errorf("brief %v: %+v %v, want %d found", brief, p, err, want)
		}
	}
}

type fivePicks struct{ Store }

func (fivePicks) ProbePicks(context.Context, string, time.Time, time.Time, domain.DocRoots, int) ([]domain.ProbePick, error) {
	return make([]domain.ProbePick, 5), nil
}

// degradedInTurn answers each search with the next word.
type degradedInTurn struct{ words []string }

func (d *degradedInTurn) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	w := d.words[0]
	d.words = d.words[1:]
	return api.SearchResponse{Degraded: w}, nil
}

func TestTheProbeSaysNoVectorBeforeALesserWord(t *testing.T) {
	const both = api.DegradedNoVector + "," + api.DegradedNoRerank
	for _, c := range []struct {
		words [5]string
		want  string
	}{
		{[5]string{}, ""},
		{[5]string{"", api.DegradedIndexing, ""}, api.DegradedIndexing},
		{[5]string{"", api.DegradedIndexing, api.DegradedNoVector, api.DegradedIndexing}, api.DegradedNoVector},
		{[5]string{both, api.DegradedNoVector, api.DegradedIndexing}, both},
	} {
		svc := Service{Store: fivePicks{}, Search: &degradedInTurn{c.words[:]}, Roots: func() domain.DocRoots { return nil }}
		if p, err := svc.Probe(context.Background(), "demo-app", time.Now()); err != nil || p.Degraded != c.want {
			t.Errorf("%q: %q %v, want %q", c.words, p.Degraded, err, c.want)
		}
	}
}
