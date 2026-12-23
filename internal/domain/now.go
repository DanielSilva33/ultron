package domain

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// StateNote is a file that says where a project stands, as the edge found
// it: only the edge sees a file's frontmatter and the day it was written.
type StateNote struct {
	Path    string    `json:"path"`    // <root>/<rel>.md, the doc's path
	Written time.Time `json:"written"` // the file's own time
	How     string    `json:"how"`
}

// How a note came to be a project's state note, strongest first.
const (
	StateNamed   = "named"   // config.json names it
	StateCurrent = "current" // its frontmatter says state: current
	StateMarker  = "marker"  // its first lines open with one of StateMarkers
)

var stateHow = []string{StateNamed, StateCurrent, StateMarker}

// StateMarkers is closed: a longer list would be written from the searches
// that failed.
var StateMarkers = []string{"CURRENT STATE", "STATUS", "HANDOFF", "START HERE", "ESTADO ATUAL", "COMECE AQUI"}

// stateMarkerLines is how many written lines may hold the marker: a title
// often stands above it.
const stateMarkerLines = 3

// HasStateMarker reads a note's text without its frontmatter. In capitals a
// marker counts anywhere at the start of a line; in other letters only as a
// heading, or "Status codes are ..." would be one.
func HasStateMarker(body string) bool {
	seen := 0
	for l := range strings.Lines(body) {
		l = strings.TrimSpace(l)
		text := strings.TrimLeft(l, "#>*_-+ \t")
		if text == "" {
			continue
		}
		for _, m := range StateMarkers {
			if len(text) < len(m) || !strings.EqualFold(text[:len(m)], m) {
				continue
			}
			rest := text[len(m):]
			if text[:len(m)] != m {
				if l[0] != '#' {
					continue
				}
				if !strings.Contains(m, " ") { // "# Status codes" is about something else
					rest = strings.TrimLeft(rest, " ")
				}
			}
			if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return true
			}
		}
		if seen++; seen == stateMarkerLines {
			break
		}
	}
	return false
}

// OrderStateNotes puts the note to show first: how it was declared, then the
// newest, then the path.
func OrderStateNotes(notes []StateNote) []StateNote {
	notes = slices.Clone(notes)
	slices.SortFunc(notes, func(a, b StateNote) int {
		return cmp.Or(cmp.Compare(slices.Index(stateHow, a.How), slices.Index(stateHow, b.How)),
			b.Written.Compare(a.Written), cmp.Compare(a.Path, b.Path))
	})
	return notes
}

// StateRivals is the notes that claim the place equally: those declared the
// way the first one is. One is a project in order.
func StateRivals(notes []StateNote) []StateNote {
	notes = OrderStateNotes(notes)
	for i, n := range notes {
		if n.How != notes[0].How {
			return notes[:i]
		}
	}
	return notes
}

// DocHead is the first section of a doc that has a text under its heading.
type DocHead struct {
	Scope, Slug string
	Heading     bool // it has one, so Slug is its anchor
	Text        string
	Status      string // its own, or of a title above it that is not active
}

// NowItem is one item of the block in front of a search.
type NowItem struct {
	Group, ID, Title  string
	State             ItemState
	BlockKind, Reason string
	Updated           time.Time
	Total             int // the group's items, those left out included
}

// The groups of NowItem, in the order they are shown.
const (
	NowRuns  = "runs"
	NowWaits = "waits"
	NowNext  = "next"
	NowDone  = "done"
)
