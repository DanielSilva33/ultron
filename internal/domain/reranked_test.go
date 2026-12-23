package domain

import (
	"slices"
	"testing"
)

// Only a whole id or path outranks the model. A bare file name matches
// every file of that name, so it does not.
func TestRerankedKeepsOnlyAnExactNameAheadOfTheScores(t *testing.T) {
	raw := []SearchHit{
		titled("a/README.md#install", "a/README.md", "Install"),
		titled("b/README.md#usage", "b/README.md", "Usage"),
		{ID: "mem_01jx", Kind: "decision", Title: "Pin it"},
		titled("a/limits.md#rate", "a/limits.md", "Rate limits"),
		titled("a/log.md#mon", "a/log.md", "Monday"),
	}
	scores := []float64{1, 2, 3, 5} // the fifth is past the pool
	for query, want := range map[string][]string{
		"limits in README.md":       {"a/limits.md#rate", "mem_01jx", "b/README.md#usage", "a/README.md#install", "a/log.md#mon"},
		"limits in a/README.md":     {"a/README.md#install", "a/limits.md#rate", "mem_01jx", "b/README.md#usage", "a/log.md#mon"},
		"limits, see b/readme.md":   {"b/README.md#usage", "a/limits.md#rate", "mem_01jx", "a/README.md#install", "a/log.md#mon"},
		"what does mem_01jx say":    {"mem_01jx", "a/limits.md#rate", "b/README.md#usage", "a/README.md#install", "a/log.md#mon"},
		"open b/README.md#usage it": {"b/README.md#usage", "a/limits.md#rate", "mem_01jx", "a/README.md#install", "a/log.md#mon"},
	} {
		if got := ids(Reranked(raw, scores, query)); !slices.Equal(got, want) {
			t.Errorf("%q\n got %v\nwant %v", query, got, want)
		}
	}
}
