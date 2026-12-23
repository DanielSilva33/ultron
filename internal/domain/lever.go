package domain

import (
	"math"
	"slices"
	"strings"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/ident"
)

// Recall levers. The id lift is live; FuseConfig switches it
// off for the eval sweep.

func idPrefix(id string) string {
	if m := ident.PlanPrefixRe.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return ""
}

// MinPrefixIDs is how many of the candidates' headings must hold an id of
// a prefix, and how many distinct ids they must hold together, before a
// lower-case word under it reads as an id. A query for demo-130 pulls in the
// sections of many DEMO items (the identifier tokens match the prefix).
// Headings alone would pass utf-8 in three titles; ids alone would pass
// one title that lists SHA-1, SHA-256 and SHA-512.
const MinPrefixIDs = 3

// ItemIDs are the item ids a text holds, in order, once each. A slash
// repeats the id before it with another last letter: DEMO-050a/b is DEMO-050a
// and DEMO-050b.
func ItemIDs(text string) []string {
	ids, _ := itemIDs(text, false)
	return ids
}

// QueryIDs is ItemIDs for a query: it also returns, in lower case, the
// words that are an id once folded. liftIDs resolves those.
func QueryIDs(text string) []string {
	ids, _ := itemIDs(text, true)
	return ids
}

// itemIDs also counts the ids of the text's first word: the ones it
// starts with. folded keeps lower-case candidates, as typed.
func itemIDs(text string, folded bool) (ids []string, lead int) {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '/'
	})
	for n, w := range words {
		last := ""
		for _, part := range strings.Split(w, "/") {
			part = strings.Trim(part, "-")
			switch {
			case ident.PlanIDRe.MatchString(part), folded && ident.FoldedIDRe.MatchString(part):
				last = part
			case last != "" && len(part) == 1 && lower(part[0]) && lower(last[len(last)-1]):
				last = last[:len(last)-1] + part
			default:
				last = ""
				continue
			}
			if !slices.Contains(ids, last) {
				ids = append(ids, last)
			}
		}
		if n == 0 {
			lead = len(ids)
		}
	}
	return ids, lead
}

func lower(b byte) bool { return b >= 'a' && b <= 'z' }

// headingOf is what a hit is named by: a memory's title, a doc section's
// own heading. The heading text, never the slug: a slug folds case, joins
// DEMO-130/DEMO-131 into one word and ends in a counter that reads as an id.
// The own heading is the last of the path ("A > B").
func headingOf(h SearchHit) string {
	if h.Doc == "" {
		return h.Title
	}
	if i := strings.LastIndex(h.Title, " > "); i >= 0 {
		return h.Title[i+3:]
	}
	return h.Title
}

// liftIDs moves to the head of a ranked list, in query order, one hit per
// item id: the best ranked whose heading starts with the id, else the best
// that holds it. A query naming an item is navigational, and neither leg
// ranks a heading match above a long section that repeats the id.
func liftIDs(ranked []SearchHit, ids []string) []SearchHit {
	if len(ids) == 0 {
		return ranked
	}
	type name struct {
		ids  []string
		lead int
	}
	names := make([]name, len(ranked))
	for i, h := range ranked {
		names[i].ids, names[i].lead = itemIDs(headingOf(h), false)
	}
	heads := make([][]string, len(names))
	for i, n := range names {
		heads[i] = n.ids
	}
	if ids = unfold(ids, heads); len(ids) == 0 {
		return ranked
	}
	var lifted []int
	for _, id := range ids {
		pick := -1
		for i, n := range names {
			at := slices.Index(n.ids, id)
			if at < 0 || slices.Contains(lifted, i) {
				continue
			}
			if at < n.lead {
				pick = i
				break
			}
			if pick < 0 {
				pick = i
			}
		}
		if pick >= 0 {
			lifted = append(lifted, pick)
		}
	}
	out := make([]SearchHit, 0, len(ranked))
	for _, i := range lifted {
		h := ranked[i]
		h.Lifted = true
		out = append(out, h)
	}
	for i, h := range ranked {
		if !slices.Contains(lifted, i) {
			out = append(out, h)
		}
	}
	return out
}

// unfold replaces each lower-case candidate by the heading id it spells,
// when that id's prefix is known among the headings, and drops it
// otherwise. Ids typed in their own case pass through. heads is the ids of
// each heading.
func unfold(ids []string, heads [][]string) []string {
	var out []string
	all := slices.Concat(heads...)
	for _, id := range ids {
		if id != strings.ToLower(id) {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
			continue
		}
		i := slices.IndexFunc(all, func(h string) bool { return strings.EqualFold(h, id) })
		if i < 0 {
			continue
		}
		prefix, distinct, holding := idPrefix(all[i]), map[string]bool{}, 0
		for _, of := range heads {
			holds := false
			for _, h := range of {
				if idPrefix(h) == prefix {
					distinct[h], holds = true, true
				}
			}
			holding += b2i(holds)
		}
		if min(len(distinct), holding) >= MinPrefixIDs && !slices.Contains(out, all[i]) {
			out = append(out, all[i])
		}
	}
	return out
}

// priorAt scales a prior factor f by strength in log space; 0 and 1 leave
// it as it is.
func priorAt(f, strength float64) float64 {
	if strength <= 0 || strength == 1 {
		return f
	}
	return math.Pow(f, strength)
}
