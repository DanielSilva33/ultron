package eval

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// NowHits is the top-5 outcome of each labeled question of the now subset,
// by the ranked list alone.
func (r RankerResult) NowHits() map[string]bool {
	out := map[string]bool{}
	for _, q := range r.Queries {
		if q.Subset == SubsetNow && q.Labeled {
			out[q.ID] = q.Hit5
		}
	}
	return out
}

// NowRow prints the now subset twice: by the ranked list, and with the block
// that opens a search. The ranked number comes first and the ids only the
// block answers are named, so the block never hides what the ranking misses.
// A set without such questions prints nothing.
func NowRow(w io.Writer, config string, ranked, block map[string]bool) {
	if len(ranked) == 0 {
		return
	}
	var alone, both int
	var only, neither []string
	for _, id := range slices.Sorted(maps.Keys(ranked)) {
		switch {
		case ranked[id]:
			alone++
			both++
		case block[id]:
			both++
			only = append(only, id)
		default:
			neither = append(neither, id)
		}
	}
	ids := func(s []string) string {
		if len(s) == 0 {
			return "-"
		}
		return strings.Join(s, " ")
	}
	n := len(ranked)
	fmt.Fprintf(w, "now: config %s: R@5 ranked alone %.2f (%d/%d), with the block %.2f (%d/%d); only the block: %s; neither: %s\n",
		config, float64(alone)/float64(n), alone, n, float64(both)/float64(n), both, n, ids(only), ids(neither))
}
