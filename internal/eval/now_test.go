package eval

import (
	"bytes"
	"testing"
)

func TestNowRowKeepsTheRankedNumberApart(t *testing.T) {
	r := RankerResult{Queries: []QueryResult{
		{ID: "a", Subset: SubsetNow, Labeled: true, Hit5: true}, {ID: "b", Subset: SubsetNow, Labeled: true},
		{ID: "c", Subset: SubsetNow, Labeled: true}, {ID: "d", Subset: SubsetNow}, {ID: "e", Subset: "pt", Labeled: true}}}
	var out bytes.Buffer
	NowRow(&out, "live", r.NowHits(), map[string]bool{"a": true, "b": true, "e": true})
	want := "now: config live: R@5 ranked alone 0.33 (1/3), with the block 0.67 (2/3); only the block: b; neither: c\n"
	if out.String() != want {
		t.Errorf("got  %swant %s", out.String(), want)
	}
	out.Reset()
	if NowRow(&out, "live", RankerResult{}.NowHits(), nil); out.Len() > 0 {
		t.Errorf("a set without now questions printed %q", out.String())
	}
}
