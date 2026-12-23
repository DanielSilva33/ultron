package eval

import (
	"bytes"
	"strings"
	"testing"
)

const (
	rightNote = "demo-app/decisions/DA-12-sessions-postgres.md"
	olderNote = "demo-app/decisions/DA-07-sessions-mysql.md"
)

func TestScoreRightAboveWrong(t *testing.T) {
	_, c := fixture(t)
	q := Query{ID: "q", Scope: []string{"project:demo-app"}, Expect: []string{rightNote}, Wrong: []string{olderNote}}
	right, wrong, other := Hit{Anchor: rightNote + "#decision"}, Hit{Anchor: olderNote + "#decision"}, Hit{Anchor: "shared/lessons/git.md#keep-the-author-line-clean"}
	for name, c2 := range map[string]struct {
		hits []Hit
		want bool
	}{
		"right first":         {[]Hit{right, wrong}, true},
		"wrong first":         {[]Hit{wrong, right}, false}, // both in the top 5: R@5 cannot see it
		"right alone":         {[]Hit{other, right}, true},
		"wrong alone":         {[]Hit{wrong, other}, false},
		"neither is returned": {[]Hit{other}, false},
	} {
		qr := score(c, q, c2.hits)
		if qr.Order == nil || *qr.Order != c2.want {
			t.Errorf("%s: order %v, want %v", name, qr.Order, c2.want)
		}
	}
	q.Wrong = nil
	if qr := score(c, q, []Hit{right}); qr.Order != nil {
		t.Errorf("a query without wrong is scored: %v", *qr.Order)
	}
}

func TestOrderRateCountsOnlyQueriesThatNameAWrongAnswer(t *testing.T) {
	yes, no := true, false
	m := summarize([]QueryResult{{Labeled: true, Order: &yes}, {Labeled: true, Order: &no}, {Labeled: true, Order: &yes}, {Labeled: true}})
	if m.OrderChecked != 3 || m.OrderRate < 0.66 || m.OrderRate > 0.67 {
		t.Fatalf("order %d checked, rate %v; want 3 and 2/3", m.OrderChecked, m.OrderRate)
	}
	var out bytes.Buffer
	Table(&out, &Result{Rankers: []RankerResult{{Name: "search", Summary: m, Subsets: map[string]Metrics{SubsetNow: m}}}}, []string{SubsetNow})
	if want := "search right above wrong: all 0.67 (n=3), now 0.67 (n=3)"; !strings.Contains(out.String(), want) {
		t.Fatalf("table lacks %q:\n%s", want, out.String())
	}
}

func TestSetReadsWrongAndStillRefusesAnUnknownField(t *testing.T) {
	src, c := fixture(t)
	if err := src.Set.Validate(c); err != nil { // an old file: no wrong anywhere
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(s *Set)
		want string
	}{
		"wrong is expect":      {func(s *Set) { lq(s).Wrong = lq(s).Expect }, "would be right and wrong"},
		"wrong resolves":       {func(s *Set) { lq(s).Wrong = []string{"demo-app/gone.md"} }, "resolves to no chunk"},
		"newer without wrong":  {func(s *Set) { s.Subsets = append(s.Subsets, SubsetNewer); lq(s).Subset = SubsetNewer }, "needs wrong"},
		"wrong without expect": {func(s *Set) { lq(s).Expect, lq(s).Wrong = nil, []string{olderNote} }, "without expect"},
	} {
		src, c := fixture(t)
		tc.edit(src.Set)
		if err := src.Set.Validate(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	src, c = fixture(t)
	src.Set.Subsets = append(src.Set.Subsets, SubsetNewer)
	lq(src.Set).Subset, lq(src.Set).Wrong = SubsetNewer, []string{olderNote}
	if overlapsAny(lq(src.Set).Expect, olderNote) {
		t.Skip("the fixture's first query expects the older note")
	}
	if err := src.Set.Validate(c); err != nil {
		t.Errorf("a newer question with a wrong label: %v", err)
	}
	if _, err := parse([]byte(`{"version":1,"queries":[{"id":"q","wrong":["a/b.md"],"wrongs":["a/b.md"]}]}`), nil); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("an unknown field: %v, want an error", err)
	}
	if _, err := parse([]byte(`{"version":1,"queries":[{"id":"q","wrong":["a/b.md"]}]}`), nil); err != nil {
		t.Errorf("wrong does not parse: %v", err)
	}
}

// lq is the first query with an answer that is not the older note.
func lq(s *Set) *Query {
	for i, q := range s.Queries {
		if len(q.Expect) > 0 && !overlapsAny(q.Expect, olderNote) {
			return &s.Queries[i]
		}
	}
	panic("the fixture has no labeled query")
}

func overlapsAny(labels []string, l string) bool {
	for _, e := range labels {
		if overlaps(e, l) {
			return true
		}
	}
	return false
}
