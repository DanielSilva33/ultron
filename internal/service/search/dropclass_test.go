package search

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

type recLeg struct {
	roots domain.DocRoots
	mu    *sync.Mutex
	got   *[]domain.LexicalQuery
	hits  []domain.LexicalHit
}

func (l recLeg) Query(_ context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.got = append(*l.got, q)
	return slices.Clone(l.hits), nil
}
func (l recLeg) Allowed() domain.DocRoots { return l.roots }

// The control leaves a class out of both doc legs before their cut.
func TestDropClassReachesTheLegs(t *testing.T) {
	roots := domain.DocRoots{"mem": {Scope: "global", Class: domain.RootMemory}, "work": {Scope: "global", Class: domain.RootDocs}}
	hits := []domain.LexicalHit{{Path: "mem/a.md", Scope: "global", Score: 0.4}, {Path: "work/b.md", Scope: "global", Score: 0.3}}
	run := func(tune Tuning) (Legs, []domain.LexicalQuery) {
		var got []domain.LexicalQuery
		leg := recLeg{roots, &sync.Mutex{}, &got, hits}
		l, err := Service{Docs: leg, Vector: leg, Store: fakeStore{}, Tune: tune}.Legs(context.Background(),
			Query{Text: "queue", Scopes: []string{"global"}, K: 5}, 50)
		if err != nil {
			t.Fatal(err)
		}
		return l, got
	}
	l, got := run(Tuning{NoMemory: true})
	if len(got) != 2 || !maps.Equal(got[0].Roots, roots) || len(l.Vector) != 2 {
		t.Fatalf("live: queries %+v, vector %d", got, len(l.Vector))
	}
	l, got = run(Tuning{NoMemory: true, DropClass: domain.RootMemory})
	for _, q := range got {
		if _, ok := q.Roots["mem"]; ok || len(q.Roots) != 1 {
			t.Errorf("drop memory: roots %v", slices.Collect(maps.Keys(q.Roots)))
		}
	}
	// The fake ignores the root list; the service's own filter still drops the class.
	if len(l.Vector) != 1 || l.Vector[0].Doc != "work/b.md" || len(roots) != 2 {
		t.Errorf("drop memory: vector %+v, roots left %d", l.Vector, len(roots))
	}
}
