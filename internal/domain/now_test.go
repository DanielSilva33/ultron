package domain

import (
	"testing"
	"time"
)

func TestHasStateMarker(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{"CURRENT STATE (2026-01-02): the demo is up", true},
		{"# Status\n\nall green", true},
		{"## Estado atual: no ar", true},
		{"\n\n**COMECE AQUI** e leia", true},
		{"# Demo App\n\n> HANDOFF for the next session", true},
		{"START HERE", true},
		{"# Current state of the demo", true},
		{"Status codes are listed below", false},
		{"# Status codes\nx", false},
		{"# Statuses\nx", false},
		{"STATUSES", false},
		{"# One\ntwo\nthree\nCURRENT STATE", false},
		{"", false},
		{"no marker, though CURRENT STATE is named", false},
	} {
		if got := HasStateMarker(c.body); got != c.want {
			t.Errorf("%q = %v, want %v", c.body, got, c.want)
		}
	}
}

func TestOrderStateNotes(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
	old := StateNote{Path: "m/old.md", Written: day(1), How: StateCurrent}
	newer := StateNote{Path: "m/new.md", Written: day(2), How: StateCurrent}
	marked := StateNote{Path: "m/marked.md", Written: day(9), How: StateMarker}
	named := StateNote{Path: "docs/plan.md", Written: day(1), How: StateNamed}
	if got := OrderStateNotes([]StateNote{marked, old, named, newer}); got[0] != named || got[1] != newer || got[2] != old || got[3] != marked {
		t.Errorf("order: %+v", got)
	}
	if got := StateRivals([]StateNote{marked, old, newer}); len(got) != 2 || got[0] != newer || got[1] != old {
		t.Errorf("rivals: %+v", got)
	}
	if got := StateRivals([]StateNote{marked, old, newer, named}); len(got) != 1 {
		t.Errorf("a named note has no rival: %+v", got)
	}
	if len(StateRivals(nil)) != 0 {
		t.Error("no note, no rival")
	}
}
