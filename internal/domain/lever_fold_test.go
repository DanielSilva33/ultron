package domain

import (
	"slices"
	"testing"
)

// A query types an id in lower case as often as not. Under a prefix the
// candidates' headings know (three ids here), it is lifted like the
// upper-case one.
func TestFuseIDHeadingLiftsALowerCaseIDUnderAKnownPrefix(t *testing.T) {
	leg := []SearchHit{
		titled("a/log.md#session-log", "a/log.md", "Session log"),
		titled("a/plan.md#demo-131-banner", "a/plan.md", "Plan > DEMO-131: banner"),
		titled("a/notes.md#after-demo-130", "a/notes.md", "After DEMO-130"),
		titled("a/plan.md#demo-140-export", "a/plan.md", "Plan > DEMO-140: export"),
		titled("a/plan.md#demo-130-rate-limits", "a/plan.md", "Plan > DEMO-130: rate limits"),
	}
	want := []string{"a/plan.md#demo-130-rate-limits", "a/log.md#session-log", "a/plan.md#demo-131-banner",
		"a/notes.md#after-demo-130", "a/plan.md#demo-140-export"}
	for _, q := range []string{"what did demo-130 ship?", "what did DEMO-130 ship?", "demo-130"} {
		if got := liftOrder(leg, q); !slices.Equal(got, want) {
			t.Errorf("%q:\n got %v\nwant %v", q, got, want)
		}
	}
}

// The same shape that is not an item: one or two headings carry it, so
// the prefix is not known and the order stands. The upper-case spelling is
// the anchor: it is lifted, so only the fold decides here.
func TestFuseIDHeadingLeavesLowerCaseNonItemsAlone(t *testing.T) {
	leg := []SearchHit{
		titled("a/log.md#session-log", "a/log.md", "Session log"),
		titled("a/enc.md#utf-16-readers", "a/enc.md", "UTF-16 readers"),
		titled("a/enc.md#utf-8-handling", "a/enc.md", "UTF-8 handling"),
		titled("a/pin.md#sha-256-pins", "a/pin.md", "SHA-256 pins"),
		titled("a/road.md#phase-2", "a/road.md", "PHASE-2"),
		titled("a/plan.md#demo-130-rate-limits", "a/plan.md", "Plan > DEMO-130: rate limits"),
		titled("a/plan.md#demo-131-banner", "a/plan.md", "Plan > DEMO-131: banner"),
	}
	for _, q := range []string{"how is utf-8 read", "sha-256 of the model", "what is in phase-2", "gpt-5 notes", "demo-130 limits"} {
		if got := liftOrder(leg, q); !slices.Equal(got, ids(leg)) {
			t.Errorf("%q lifted a hit:\n got %v", q, got)
		}
	}
	if got := liftOrder(leg, "how is UTF-8 read"); got[0] != "a/enc.md#utf-8-handling" {
		t.Fatalf("anchor: the upper-case id is no longer lifted: %v", got)
	}
}

// Three headings and three ids: one title that lists three hashes, or
// three titles about one encoding, make no prefix.
func TestFuseIDHeadingCountsHeadingsAndIDsForAPrefix(t *testing.T) {
	log := titled("a/log.md#session-log", "a/log.md", "Session log")
	list := titled("a/hash.md#hashes", "a/hash.md", "SHA-1, SHA-256, SHA-512")
	one, two := titled("a/pin.md#sha-256-pins", "a/pin.md", "SHA-256 pins"), titled("b/pin.md#sha-1", "b/pin.md", "SHA-1 is out")
	utf := []SearchHit{log, titled("a/a.md#utf-8", "a/a.md", "UTF-8 handling"), titled("a/b.md#utf-8", "a/b.md", "UTF-8 in forms"), titled("a/c.md#utf-8", "a/c.md", "UTF-8 bugs")}
	for _, c := range []struct {
		name, query string
		leg         []SearchHit
		first       string
	}{
		{"one heading, three ids", "sha-256 of the model", []SearchHit{log, list}, log.ID},
		{"two headings, three ids", "sha-256 of the model", []SearchHit{log, list, one}, log.ID},
		{"three headings, one id", "how is utf-8 read", utf, log.ID},
		{"three headings, three ids", "sha-256 of the model", []SearchHit{log, list, one, two}, one.ID},
	} {
		if got := liftOrder(c.leg, c.query); got[0] != c.first {
			t.Errorf("%s: first %s, want %s", c.name, got[0], c.first)
		}
	}
}

func TestQueryIDsFoldsEveryIDShape(t *testing.T) {
	heads := [][]string{}
	for _, h := range []string{"ULT-UI-04", "ULT-UI-05", "ULT-UI-06", "ULT-H3b", "ULT-21b-eval", "ULT-T2", "TE-01f", "TE-02", "TE-07", "DEMO-050a", "DEMO-050b", "DEMO-051"} {
		heads = append(heads, []string{h})
	}
	for text, want := range map[string][]string{
		"ult-ui-04 mockups":            {"ULT-UI-04"},
		"did ult-h3b and ULT-T2 land":  {"ULT-H3b", "ULT-T2"},
		"ult-21b-eval, then te-01f":    {"ULT-21b-eval", "TE-01f"},
		"demo-050a/b":                  {"DEMO-050a", "DEMO-050b"},
		"ult-ui-99 is in no heading":   nil,
		"Ult-21b-eval in title case":   nil,
		"te-02 te-02 TE-02 named once": {"TE-02"},
	} {
		if got := unfold(QueryIDs(text), heads); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
	if got := ItemIDs("demo-130 and DEMO-131"); !slices.Equal(got, []string{"DEMO-131"}) {
		t.Errorf("ItemIDs reads a heading in its own case only: %v", got)
	}
}
