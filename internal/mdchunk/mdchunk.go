// Package mdchunk splits markdown at ATX headings and names each piece with
// its GitHub anchor. The eval corpus and the brain's doc index share it, so
// an anchor means the same chunk on both sides.
package mdchunk

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Section is the text under one heading, down to the next heading of any
// level. Heading is false for the text before the first one, which is
// addressed by the bare document.
type Section struct {
	Slug    string
	Text    string // the heading line included, trimmed
	Heading bool
	Title   string   // the heading text; "" before the first heading
	Path    []string // heading texts from the outermost enclosing heading down to this one
}

// Split cuts a document at every ATX heading outside a fenced code block.
// Frontmatter is metadata (SplitMeta), not text of any section; a document
// that is only frontmatter keeps one empty bare section, so the chunk that
// carries its name and summary exists.
func Split(doc string) []Section {
	meta, doc := SplitMeta(doc)
	var (
		out   []Section
		cur   = Section{}
		buf   strings.Builder
		fence string
		seen  = map[string]int{}
		stack []level
	)
	flush := func() {
		if t := strings.TrimSpace(buf.String()); t != "" || cur.Heading {
			cur.Text = t
			out = append(out, cur)
		}
		buf.Reset()
	}
	for line := range strings.Lines(doc) {
		trimmed := strings.TrimLeft(line, " ")
		if f := fenceOf(trimmed); f != "" && len(line)-len(trimmed) <= 3 {
			switch {
			case fence == "":
				fence = f
			case strings.HasPrefix(f, fence):
				fence = ""
			}
		}
		if fence == "" {
			if h, n, ok := heading(line); ok {
				flush()
				for len(stack) > 0 && stack[len(stack)-1].n >= n {
					stack = stack[:len(stack)-1]
				}
				stack = append(stack, level{n, h})
				path := make([]string, len(stack))
				for i, l := range stack {
					path[i] = l.title
				}
				cur = Section{Slug: uniqueSlug(clipRunes(Slug(h), maxSlugBase), seen), Heading: true, Title: h, Path: path}
			}
		}
		buf.WriteString(line)
	}
	flush()
	if len(out) == 0 && meta.Block != "" {
		out = append(out, Section{})
	}
	return out
}

// MaxSlug caps a slug in characters (the chunk.slug CHECK). The base is
// cut before de-duplication, so a -N suffix still fits and stays unique.
const (
	MaxSlug     = 512
	maxSlugBase = MaxSlug - 12
)

func clipRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

type level struct {
	n     int
	title string
}

func fenceOf(s string) string {
	for _, c := range []string{"```", "~~~"} {
		if strings.HasPrefix(s, c) {
			n := len(s) - len(strings.TrimLeft(s, c[:1]))
			return strings.Repeat(c[:1], n)
		}
	}
	return ""
}

// heading parses an ATX heading: up to three spaces, 1-6 '#', then a space
// or the end of the line. It returns the text and the level.
func heading(line string) (string, int, bool) {
	s := strings.TrimRight(line, "\r\n")
	t := strings.TrimLeft(s, " ")
	if len(s)-len(t) > 3 {
		return "", 0, false
	}
	n := len(t) - len(strings.TrimLeft(t, "#"))
	if n < 1 || n > 6 || (len(t) > n && t[n] != ' ' && t[n] != '\t') {
		return "", 0, false
	}
	text := strings.TrimSpace(t[n:])
	if strip := strings.TrimRight(text, "#"); strip != text && (strip == "" || strings.HasSuffix(strip, " ")) {
		text = strings.TrimSpace(strip)
	}
	return text, n, true
}

// linkTarget is the "(url)" of a markdown link, which GitHub leaves out of
// the anchor.
var linkTarget = regexp.MustCompile(`\]\([^)]*\)`)

// Slug is the GitHub heading anchor: lower case, letters, digits, '-' and
// '_' kept, spaces to '-', link targets and everything else dropped.
func Slug(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(linkTarget.ReplaceAllString(h, "]")) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// uniqueSlug follows github-slugger: a taken slug gets -1, -2, ... until
// free, and the generated slug is taken too ("Foo", "Foo", "Foo-1" is foo,
// foo-1, foo-1-1).
func uniqueSlug(s string, seen map[string]int) string {
	slug := s
	for {
		if _, taken := seen[slug]; !taken {
			break
		}
		seen[s]++
		slug = s + "-" + strconv.Itoa(seen[s])
	}
	seen[slug] = 0
	return slug
}

// Anchor is how a section is addressed under its document: doc#slug, or the
// bare doc for the text before the first heading.
func Anchor(doc string, s Section) string {
	if s.Heading {
		return doc + "#" + s.Slug
	}
	return doc
}

// EstimateTokens is ceil(bytes / 4), the usual heuristic for English prose;
// it is a stable yardstick across legs, not a tokenizer count.
func EstimateTokens(s string) int { return (len(s) + 3) / 4 }
