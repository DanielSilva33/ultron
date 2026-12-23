package lane

import (
	"fmt"
	"slices"
	"strings"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// Said is the final answer of one session, in the worker's words.
type Said struct {
	Item, Session string
	At            time.Time
	Text          string
}

// gaveUp is what readResult puts before the words of a worker that failed.
const gaveUp = "the worker gave up: "

// Answers are the final answers in a journal, oldest first. An exit's line
// has the whole of one: the schema holds it to the 400 characters the line
// takes. An exit whose reason is the executor's or the check's says nothing
// here, and neither does a research session, which answers with links.
func Answers(es []Entry) (out []Said) {
	for _, e := range es {
		if e.Kind != EntryExit || e.Role != dlane.RoleWriter && e.Role != dlane.RoleReviewer {
			continue
		}
		text, failed := strings.CutPrefix(e.Why, gaveUp)
		if !slices.Contains([]dlane.Exit{dlane.ExitDone, dlane.ExitChanges, dlane.ExitBlocked}, e.Exit) && (e.Exit != dlane.ExitCrash || !failed) {
			continue
		}
		for _, f := range e.Findings {
			text += fmt.Sprintf("\n[%s] %s:%d %s", f.Severity, f.File, f.Line, f.Defect)
		}
		out = append(out, Said{Item: e.Item, Session: e.Session, At: e.At, Text: text})
	}
	return out
}
