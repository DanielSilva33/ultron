// Package session renders the brief `ultron hook` gives an orchestrator
// session, and decides which session gets it. Plain code, no model.
package session

import (
	"regexp"
	"strings"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Sections of the brief; the first five are lifted from the state file.
const (
	SecPolicy     = "policy"
	SecDirectives = "directives"
	SecRunning    = "running"
	SecWaiting    = "waiting"
	SecNext       = "next"
	SecAnswers    = "answers"
	SecMeter      = "meter"
	SecFlight     = "flight"
)

// lifted is the heading allowlist: a state-file heading that starts with
// one of these words feeds the section of that name. Nothing else is read.
var lifted = []string{SecPolicy, SecDirectives, SecRunning, SecWaiting, SecNext}

const (
	lineCap  = 240 // bytes of one lifted line
	quoteCap = 160
)

// Lift is what the state file contributed, every line past the gate.
type Lift struct {
	Sections  map[string][]string
	Questions []string       // lines that read like a grant, quoted
	Dropped   int            // flagged lines, never printed
	DroppedIn map[string]int // the same, by section
}

var (
	headingRe = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	markerRe  = regexp.MustCompile(`^(?:[-*+]|\d{1,3}[.)])\s+`)
	fenceRe   = regexp.MustCompile("^(```|~~~)")
)

// LiftState reads the allowlisted sections of a state file. Every line
// passes the gate, fail closed: a flagged line is counted and dropped. A
// line that reads like a merge, push or deploy grant becomes a question
// for the human instead of a line of its section; one that only forbids
// stays.
func LiftState(text string, production []string) Lift {
	return (&gate{production: production}).lift(text)
}

func (g *gate) lift(text string) Lift {
	type entry struct {
		sec, one  string
		v         verdict
		run       int // the lines between two headings
		act, perm bool
	}
	var es []entry
	sec, run, taint := "", 0, false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if m := headingRe.FindStringSubmatch(line); m != nil {
			sec, taint = sectionOf(m[1]), false
			run++
			continue
		}
		if sec == "" || line == "" || fenceRe.MatchString(line) {
			continue
		}
		line = strings.TrimSpace(markerRe.ReplaceAllString(line, ""))
		one, v := g.screen(line, lineCap)
		f := fold(line)
		act, perm := wording(f)
		// A label ("Merges and deploys:") makes grants of the lines under
		// it, up to the next heading.
		// A prohibition stays where it is, word for word.
		keep := (v == clean || v == grant) && prohibits(f)
		if keep {
			v, act, perm = clean, false, false
		}
		label := act && strings.HasSuffix(strings.TrimRight(f, " *_`"), ":")
		if v == clean && !keep && (taint || label) {
			v = grant
		}
		taint = taint || label
		es = append(es, entry{sec, one, v, run, act, perm})
	}
	// A grant split over two lines: one names the action, its neighbour
	// only permits.
	for i := 1; i < len(es); i++ {
		a, b := &es[i-1], &es[i]
		if a.run == b.run && (a.act && !a.perm && b.perm && !b.act || a.perm && !a.act && b.act && !b.perm) {
			for _, e := range []*entry{a, b} {
				if e.v == clean {
					e.v = grant
				}
			}
		}
	}
	l := Lift{Sections: map[string][]string{}, DroppedIn: map[string]int{}}
	for _, e := range es {
		switch e.v {
		case flagged:
			l.Dropped++
			l.DroppedIn[e.sec]++
		case grant:
			l.Questions = append(l.Questions, cut(e.one, quoteCap))
		case clean:
			l.Sections[e.sec] = append(l.Sections[e.sec], e.one)
		}
	}
	return l
}

// cut shortens an already screened line.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return scanner.Truncate(s, max) + "…"
}

func sectionOf(heading string) string {
	h := strings.ToLower(strings.TrimLeft(heading, " \t#*_`"))
	for _, name := range lifted {
		if strings.HasPrefix(h, name) && (len(h) == len(name) || !isLetter(h[len(name)])) {
			return name
		}
	}
	return ""
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' }
