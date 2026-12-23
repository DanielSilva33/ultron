package lane

import (
	"strings"
	"testing"
	"time"
)

func TestSourcesComeBeforeTheWriter(t *testing.T) {
	need := Sources{Need: true}
	it := func(state string, s Sources, f func(*Item)) Snapshot {
		i := item(state, "")
		i.Sources = s
		if f != nil {
			f(&i)
		}
		return base(i)
	}
	for _, c := range []struct {
		name string
		s    Snapshot
		kind Kind
		why  string
	}{
		{"ready", it(StateReady, need, nil), Research, ""},
		{"running", it(StateRunning, need, nil), Research, ""},
		{"a head that goes back", it(StateReview, need, func(i *Item) { i.Green, i.Verdict = true, VerdictChanges }), Research, ""},
		{"a green head is reviewed first", it(StateReview, need, func(i *Item) { i.Green = true }), Review, ""},
		{"a hand-in is gated first", it(StateRunning, need, func(i *Item) { i.Pending = true }), Gate, ""},
		{"an approved head lands", it(StateLanding, need, nil), Land, ""},
		{"no session under a claim that ends", it(StateRunning, need, func(i *Item) { i.Lease = t0.Add(5 * time.Minute) }), Hold, "its claim ends"},
		{"links are opened even then", it(StateRunning, Sources{Need: true, Answered: true, Fails: 9}, func(i *Item) { i.Lease = t0.Add(5 * time.Minute) }), Links, ""},
		{"a spent item asks him, not the web", it(StateRunning, need, func(i *Item) { i.Attempts = 3 }), Block, "3 attempts"},
		{"two failures", it(StateReady, Sources{Need: true, Fails: 2}, nil), Research, ""},
		{"three", it(StateReady, Sources{Need: true, Fails: 3, Why: "all gone"}, nil), Block, "3 research sessions gave no link, the last: all gone"},
		{"no network for hours", it(StateReady, Sources{Need: true, Answered: true, Offline: 24*time.Hour - time.Second}, nil), Links, ""},
		{"for a day", it(StateReady, Sources{Need: true, Answered: true, Offline: 24 * time.Hour}, nil), Block, "no network for 24 hours, so the links its research named could not be opened: ultron lane status shows"},
		{"links that could not be kept five times", it(StateReady, Sources{Need: true, Answered: true}, func(i *Item) { i.NotStarts = 5 }), Links, ""},
		{"six", it(StateReady, Sources{Need: true, Answered: true}, func(i *Item) { i.NotStarts, i.NotStartWhy = 6, "no space" }), Block, "6 starts in a row failed before their session"},
		{"a research session that never started", it(StateReady, need, func(i *Item) { i.NotStarts = 6 }), Block, "6 starts in a row failed before their session"},
		{"a list is there, whatever failed before it", it(StateReady, Sources{Fails: 3}, nil), Start, ""},
	} {
		got := Next(c.s)
		if got.Kind != c.kind || !strings.Contains(got.Why, c.why) {
			t.Errorf("%s: %s %q, want %s %q", c.name, got.Kind, got.Why, c.kind, c.why)
		}
		if got.Kind == Research && (got.Role != RoleResearch || got.Round != c.s.Items[0].Sources.Fails+1) {
			t.Errorf("%s: role %q round %d", c.name, got.Role, got.Round)
		}
	}
}

func TestResearchWaitsForThePlan(t *testing.T) {
	s := base(Item{ID: "DEMO-1", State: StateReady, Ok: t0.Add(time.Hour), Sources: Sources{Need: true}})
	s.Agents = s.Cap
	if got := Next(s); got.Kind != Hold || !strings.Contains(got.Why, "the cap is") {
		t.Errorf("%s %q", got.Kind, got.Why)
	}
}
