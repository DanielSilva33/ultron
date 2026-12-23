package searchleg

import (
	"context"
	"slices"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
)

// The leg marks what a search prints by default: the first hits in order, the
// titles behind the five among them, in fewer than 600 tokens for the median
// question of the fixture.
func TestTheLegMarksWhatASearchPrints(t *testing.T) {
	src, ix := fixtureIndex(t)
	ctx := context.Background()
	leg, err := ix.Ranker(ctx, Config{Name: "live", Vector: true})
	if err != nil {
		t.Fatal(err)
	}
	var tokens []int
	titles := 0
	for _, q := range src.Set.Queries {
		hits, err := leg.Rank(ctx, q.Request(), 20)
		if err != nil {
			t.Fatal(err)
		}
		sum, shown := 0, 0
		for i, h := range hits {
			if sum += h.Answer; h.Answer == 0 {
				continue
			}
			if shown++; shown != i+1 {
				t.Errorf("%s: hit %d is shown and one before it is not", q.ID, i+1)
			}
		}
		if want := min(len(hits), api.SearchDefaultK+api.SearchIndexLines); shown > want || sum > api.SearchDefaultTokens+api.SearchIndexTokens {
			t.Errorf("%s: %d shown of %d, %d tokens", q.ID, shown, want, sum)
		}
		if shown > api.SearchDefaultK {
			titles++
		}
		tokens = append(tokens, sum)
	}
	slices.Sort(tokens)
	if m := tokens[len(tokens)/2]; m == 0 || m >= 600 || titles < len(tokens)/2 {
		t.Errorf("median %d tokens, titles in %d of %d answers", m, titles, len(tokens))
	}
}
