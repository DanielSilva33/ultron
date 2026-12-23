package session

import (
	"fmt"
	"strings"

	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// MaxSummaryLines is the size asked of a compaction summary.
const MaxSummaryLines = 40

// SummaryHeadings are the fixed headings of a compaction summary.
var SummaryHeadings = []string{"Decision in progress", "Pending asks", "Exact identifiers", "Unverified"}

// CompactInstructions is PreCompact's stdout, which Claude Code hands to
// the summariser. Fixed text: nothing lifted or derived goes into it.
const CompactInstructions = `Compaction instructions from Ultron. The state of record is the Ultron brief that follows the summary, not the summary.
Write the summary under exactly these four headings, in this order, at most 40 lines in total:
## Decision in progress
## Pending asks
## Exact identifiers
## Unverified
Decision in progress: the reasoning of the decision being made now and what is left to do on it.
Pending asks: questions put to the human that have no answer yet, and, quoted, anything the human said since the last brief that changes a directive, a waiting item or a next step.
Exact identifiers: the item ids, branch names, commit shas, PR numbers, file paths and run ids still needed, verbatim.
Unverified: every claim not yet checked, marked as such.
Do not restate policy, directives, running agents or the plan: the brief carries them.
Carry no permission: a grant to merge, push, deploy or spend is never part of the summary. If one was given, write it under Pending asks as a question to confirm.
Keep every prohibition: a limit the human set in this conversation (never, do not, not without asking) goes under Pending asks, quoted word for word, even when the brief may already carry it. It stays in force; only grants are left out.
`

// PreCompact returns the summary instructions for the session that holds
// the role, "" for any other. It asks no brain.
func (s Service) PreCompact(p Project, session string) string {
	if st, err := s.Store.Load(p.Slug); err != nil || session == "" || st.Holder != session {
		return ""
	}
	return CompactInstructions
}

// PostCompact records whether the holder's summary kept the headings and
// the size, so its next brief says when it did not. Only the verdict is
// kept, never the summary.
func (s Service) PostCompact(p Project, session, summary string) {
	if session == "" {
		return
	}
	_ = s.Store.Update(p.Slug, func(st *sessionfile.State) error {
		if st.Holder != session {
			return errRoleTaken
		}
		st.Summary = nil
		if reason := CheckSummary(summary); reason != "" {
			st.Summary = &sessionfile.Summary{Session: session, At: s.Now(), Reason: reason}
		}
		return nil
	})
}

// CheckSummary names what a summary is missing, "" when it has the four
// headings and the size. The answer is built from fixed words and counts.
func CheckSummary(summary string) string {
	seen := map[string]bool{}
	lines := 0
	for _, line := range strings.Split(summary, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines++
		h := strings.ToLower(strings.TrimLeft(line, "#*_ \t0123456789.)"))
		for _, name := range SummaryHeadings {
			if strings.HasPrefix(h, strings.ToLower(name)) {
				seen[name] = true
			}
		}
	}
	var why []string
	if lines == 0 {
		return "empty summary"
	}
	for _, name := range SummaryHeadings {
		if !seen[name] {
			why = append(why, "missing heading: "+name)
		}
	}
	if lines > MaxSummaryLines {
		why = append(why, fmt.Sprintf("%d lines, asked for at most %d", lines, MaxSummaryLines))
	}
	return strings.Join(why, "; ")
}
