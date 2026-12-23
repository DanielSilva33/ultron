package turns

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// told are the reasons to drop words a person typed: the client counts them
// too, though it gets no such turn.
var told = []string{"secret", "pasted", "lint", "too-long"}

// remarkRunes bounds the agent's paragraph kept before a person's words.
const remarkRunes = 600

// buildTyped is build for text that goes to a model. It loses words rather
// than let through what nobody typed: a paste goes whole, head included, and
// one flagged line costs the turn.
func buildTyped(c cand, project string, maxTS time.Time) (api.TurnRow, domain.Turn, int, string) {
	none := func(reason string) (api.TurnRow, domain.Turn, int, string) {
		if !slices.Contains(told, reason) || c.role != domain.TurnHuman && reason != "secret" {
			return api.TurnRow{}, domain.Turn{}, 0, reason
		}
		row := api.TurnRow{Project: project, Session: c.session, Run: c.run, Role: c.role, TS: c.ts, Withheld: reason}
		if reason == "secret" {
			row.Text = c.text
		}
		return row, domain.Turn{}, 0, reason
	}
	if len(c.text) > maxRawText {
		return none("too-long")
	}
	text := printable(strings.ToValidUTF8(c.text, " "))
	switch c.role {
	case domain.TurnHuman:
		if !c.typed {
			return none("not-typed")
		}
		if messageBlock.MatchString(text) {
			return none("message")
		}
		if noticeLead.MatchString(text) {
			return none("notice")
		}
		if c.text = typedText(stripTo(text, cutLine, cutLine)); c.text == "" {
			return none("pasted")
		}
	case domain.TurnFinal:
		if c.text = lastParagraph(neutralise(text)); c.text == "" {
			return none("no-words")
		}
	default:
		return none("not-typed")
	}
	row, t, cut, reason := build(c, project, maxTS)
	switch {
	case reason != "":
		return none(reason)
	case cut > 0:
		return none("secret")
	case row.Origin == domain.OriginPasted:
		return none("pasted")
	case t.Status != domain.TurnActive:
		return none("lint")
	}
	return row, t, 0, ""
}

var (
	pasteEnd = regexp.MustCompile(`(?i)</pasted_content(?:\s[^<>]*)?>`)
	fence    = regexp.MustCompile("^(\\s*)(`{3,}|~{3,})(.*)")
)

// cutLine stands for a cut while typedText works. It is blank to every rule
// that counts lines, and printable leaves none in a person's text.
const cutLine = "\r"

// typedText takes out every paste it can tell: the harness's own marks, code
// fences, quoted lines, and the runs and long lines cutPastes looks for. A
// paste of a few lines of plain prose reads as typed and stays: the brain
// takes no quote from it (domain.QuoteIn). Words next to a cut keep a mark, so
// that the brain does not take two halves of a paste for two short runs.
func typedText(s string) string {
	// Closing marks with no opening one before them: their paste began earlier.
	open, from := pasteTag.FindStringIndex(s), 0
	for _, end := range pasteEnd.FindAllStringIndex(s, -1) {
		if open != nil && open[0] < end[0] {
			break
		}
		from = end[1]
	}
	if from > 0 {
		s = cutLine + s[from:]
	}
	// From the first mark to the last: a paste may quote the closing one.
	if open := pasteTag.FindStringIndex(s); open != nil {
		to := len(s)
		if ends := pasteEnd.FindAllStringIndex(s, -1); len(ends) > 0 {
			to = ends[len(ends)-1][1]
		}
		s = s[:open[0]] + cutLine + s[to:]
	}
	lines := unfenced(ownLines(s), cutLine)
	for i, l := range lines {
		if dense(l) || strings.HasPrefix(strings.TrimSpace(l), ">") {
			lines[i] = cutLine
		}
	}
	lines, _ = cutRuns(lines, 0, pasteLines, 0, anyLine)
	lines, _ = cutRuns(lines, codeGap, pasteLines, 0, codeLine)
	lines, _ = cutRuns(lines, 0, 3, 0, codeLine)
	for i, l := range lines {
		if l == pasteMark {
			lines[i] = cutLine
		}
	}
	// Once more with the marks in: they count as the lines they stand for.
	lines, _ = cutRuns(marked(lines), 0, pasteLines, 0, anyLine)
	for i, l := range lines {
		if l == pasteMark {
			lines[i] = ""
		}
	}
	s = strings.TrimSpace(strings.Join(lines, "\n"))
	if utf8.RuneCountInString(s) > domain.MaxTurnText {
		return ""
	}
	return s
}

// ownLines is s in lines, each cut on a line of its own.
func ownLines(s string) (lines []string) {
	for _, l := range strings.Split(s, "\n") {
		if !strings.Contains(l, cutLine) {
			lines = append(lines, l)
			continue
		}
		for i, part := range strings.Split(l, cutLine) {
			if i > 0 {
				lines = append(lines, cutLine)
			}
			if strings.TrimSpace(part) != "" {
				lines = append(lines, part)
			}
		}
	}
	return lines
}

// marked puts one domain.CutMark where cuts in a row touch words, and a
// blank line where they touch none.
func marked(lines []string) (out []string) {
	words := func(i int) bool { return i >= 0 && i < len(lines) && strings.TrimSpace(lines[i]) != "" }
	for i := 0; i < len(lines); i++ {
		if lines[i] != cutLine {
			out = append(out, lines[i])
			continue
		}
		from := i
		for i+1 < len(lines) && lines[i+1] == cutLine {
			i++
		}
		if words(from-1) || words(i+1) {
			out = append(out, domain.CutMark)
		} else {
			out = append(out, "")
		}
	}
	return out
}

// unfenced puts with in place of each line of a fenced block; one with no
// end takes the rest. Only a bare mark of the same character, as long as the
// opening one or longer and no deeper, ends it: any other is a line of the
// block.
func unfenced(lines []string, with string) []string {
	open, depth := "", 0
	indent := func(s string) int { return len(s) + 3*strings.Count(s, "\t") }
	for i, l := range lines {
		m := fence.FindStringSubmatch(l)
		switch {
		case open == "" && m == nil:
			continue
		case open == "":
			open, depth = m[2], indent(m[1])
		case m != nil && strings.HasPrefix(m[2], open) && strings.TrimSpace(m[3]) == "" && indent(m[1]) <= depth:
			open = ""
		}
		lines[i] = with
	}
	return lines
}

// lastParagraph is the words an agent ended on, code and tables aside.
func lastParagraph(s string) string {
	last := ""
	for _, p := range strings.Split(strings.Join(unfenced(strings.Split(s, "\n"), ""), "\n"), "\n\n") {
		var words []string
		for _, l := range strings.Split(p, "\n") {
			if !codeLine(l) && !dense(l) {
				words = append(words, strings.TrimSpace(l))
			}
		}
		if w := strings.TrimSpace(strings.Join(words, " ")); w != "" {
			last = w
		}
	}
	return scanner.Truncate(last, remarkRunes)
}

// Typed is the cut a captured turn goes through, for a caller that holds
// turns from somewhere else than a transcript (the harvest eval).
func Typed(s string) string { return typedText(s) }
