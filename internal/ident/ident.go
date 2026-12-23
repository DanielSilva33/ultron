// Package ident finds identifier tokens in text: item ids (DEMO-123,
// DEMO-22a), paths, dotted, snake and camel names. Postgres text parsers
// split these (DEMO-123 becomes demo and -123), so the doc index stores them in
// their own tsvector built from this list with array_to_tsvector.
package ident

import (
	"regexp"
	"strings"
)

var itemIDRe = regexp.MustCompile(`^[A-Z]{2,8}(-[A-Za-z0-9]{1,12}){1,3}$`)

// IsItemID is the one rule for a work item id: an upper-case prefix and
// one to three '-' parts (DEMO-C1, DEMO-UI-K1, DEMO-21b-eval, DEMO-050d). The
// item table's CHECK repeats it.
func IsItemID(s string) bool { return itemIDRe.MatchString(s) }

// AgentItem reads an Agent call's description, "<name> - <role> - <model> |
// <ITEM> <round>": the first word after the last "|" is the item, the rest
// the round ("run b", "fix1"), cut to maxRound. Both are "" when that word
// is no item id.
func AgentItem(desc string) (item, round string) {
	i := strings.LastIndexByte(desc, '|')
	if i < 0 {
		return "", ""
	}
	item, round, _ = strings.Cut(strings.TrimSpace(desc[i+1:]), " ")
	if !IsItemID(item) {
		return "", ""
	}
	round = strings.TrimSpace(round)
	if r := []rune(round); len(r) > maxRound {
		round = strings.TrimSpace(string(r[:maxRound]))
	}
	return item, round
}

// maxRound is the CHECK on agent_run.round, in characters: a longer label
// would fail its whole ingest batch, for good.
const maxRound = 160

// WorktreeItem reads a path relative to its project root: the folders of
// .worktrees/<repo>/<ITEM>. A folder not named by an item id is no item.
func WorktreeItem(rel string) (repo, item string) {
	parts := strings.Split(rel, "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == ".worktrees" {
			if item = parts[i+2]; !IsItemID(item) {
				item = ""
			}
			return parts[i+1], item
		}
	}
	return "", ""
}

// Prose needs a narrower shape than IsItemID, which takes HTTP-only for an
// id: these three read ids out of queries and headings.
var (
	// PlanIDRe is an item id as the plans write it: an upper-case prefix, an
	// optional upper-case part, a number that may open with one upper-case
	// letter, an optional lower-case suffix word (DEMO-130, DEMO-01f, DEMO-T2,
	// DEMO-H3b, DEMO-UI-04, DEMO-21b-eval). Case is the filter: phase-2, utf-8,
	// sha-256 and gpt-5 have the same shape in lower case.
	PlanIDRe = regexp.MustCompile(`^[A-Z]{2,8}(-[A-Z]{1,4})?-[A-Z]?[0-9]+[a-z0-9]*(-[a-z][a-z0-9]*)?$`)
	// FoldedIDRe is the same shape typed in lower case (demo-130, demo-ui-04).
	// Shape alone cannot tell it from utf-8, so such a word names an item only
	// under a known prefix (domain.unfold).
	FoldedIDRe = regexp.MustCompile(`^[a-z]{2,8}(-[a-z]{1,4})?-[a-z]?[0-9]+[a-z0-9]*(-[a-z][a-z0-9]*)?$`)
	// PlanPrefixRe cuts an id's prefix: DEMO (of DEMO-H3b too), DEMO-UI.
	PlanPrefixRe = regexp.MustCompile(`^([A-Z]{2,8}(?:-[A-Z]{1,4})?)-[A-Z]?[0-9]`)
)

const (
	// MaxLen bounds one token; a longer run is a blob, not a name.
	MaxLen  = 128
	minPart = 2
)

// Tokens returns the identifier lexemes of s, lower-cased and deduplicated
// in first-seen order: each identifier whole, then its '/' segments, their
// '.' pieces, and the '_' / '-' / camel parts of those, parts shorter than
// two bytes dropped. Plain words are left to the language vector.
func Tokens(s string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		t = strings.ToLower(t)
		if len(t) >= minPart && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, run := range runs(s) {
		run = strings.Trim(run, "./-")
		if len(run) > MaxLen || !isIdent(run) {
			continue
		}
		add(run)
		for _, seg := range splitNonEmpty(run, "/") {
			add(seg)
			for _, piece := range splitNonEmpty(seg, ".") {
				add(piece)
				for _, w := range splitNonEmpty(piece, "_-") {
					add(w)
					for _, c := range camel(w) {
						add(c)
					}
				}
			}
		}
	}
	return out
}

func isWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func isRun(b byte) bool { return isWord(b) || b == '_' || b == '-' || b == '.' || b == '/' }

// runs are the maximal stretches of ASCII letters, digits and _ - . /.
func runs(s string) []string {
	var out []string
	start := -1
	for i := 0; i <= len(s); i++ {
		if i < len(s) && isRun(s[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			out = append(out, s[start:i])
			start = -1
		}
	}
	return out
}

// isIdent: a letter plus a separator between two word characters, a camel
// turn, or a digit.
func isIdent(t string) bool {
	var letter, digit, joined, turn bool
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letter = true
			if i > 0 && len(camel(t[i-1:min(i+2, len(t))])) > 1 {
				turn = true
			}
		default:
			if i > 0 && i < len(t)-1 && isWord(t[i-1]) && isWord(t[i+1]) {
				joined = true
			}
		}
	}
	return letter && (joined || turn || digit)
}

func splitNonEmpty(s, seps string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(seps, r) })
}

// camel splits at lower-to-upper turns and before the last capital of an
// acronym (HTTPServer is HTTP, Server); digits stay with their neighbours.
func camel(w string) []string {
	var out []string
	start := 0
	up := func(i int) bool { return w[i] >= 'A' && w[i] <= 'Z' }
	low := func(i int) bool { return w[i] >= 'a' && w[i] <= 'z' }
	for i := 1; i < len(w); i++ {
		if up(i) && (low(i-1) || (up(i-1) && i+1 < len(w) && low(i+1))) {
			out = append(out, w[start:i])
			start = i
		}
	}
	if start == 0 {
		return nil
	}
	return append(out, w[start:])
}
