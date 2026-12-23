package eval

import (
	"strings"
	"testing"
)

func TestSubsetRowCountsPerSubsetAndNamesTheLost(t *testing.T) {
	q := func(id, subset string, hit bool) QueryResult {
		return QueryResult{ID: id, Subset: subset, Labeled: true, Hit5: hit}
	}
	base := RankerResult{Name: "live", Queries: []QueryResult{q("q1", "pt", false), q("q2", "pt", true), q("q3", "identifier", true), q("q4", "now", false)}}
	other := RankerResult{Name: "docprior=0.5", Queries: []QueryResult{q("q1", "pt", true), q("q2", "pt", false), q("q3", "identifier", true), q("q4", "now", true),
		{ID: "q5", Subset: "now", Hit5: true}}}
	var b strings.Builder
	SubsetRow(&b, []string{"now", "pt", "identifier", "empty"}, base, other)
	want := "docprior=0.5                       now 1/1 (+1 -0) pt 1/2 (+1 -1) identifier 1/1 (+0 -0)  lost: q2[pt]\n"
	if b.String() != want {
		t.Errorf("got  %q\nwant %q", b.String(), want)
	}
}
