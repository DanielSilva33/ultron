package mdchunk

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Meta is a document's YAML frontmatter: a block opened by a "---" first
// line and closed by a "---" or "..." line. Only the top-level name and
// description are read: plain, quoted, or a block scalar.
type Meta struct {
	Block       string // the block, fences and final newline included; "" when there is none
	Name        string
	Description string
}

// Value reads one top-level key of the block, "" when it is absent.
func (m Meta) Value(key string) string {
	var lines []string
	for l := range strings.Lines(m.Block) {
		lines = append(lines, strings.TrimRight(l, " \t\r\n"))
	}
	if len(lines) < 2 {
		return ""
	}
	return metaValue(lines[1:len(lines)-1], key)
}

// Field is Value, else the same key one level down under metadata:, where
// Claude Code keeps a memory's type.
func (m Meta) Field(key string) string {
	if v := m.Value(key); v != "" {
		return v
	}
	in := false
	for l := range strings.Lines(m.Block) {
		l = strings.TrimRight(l, " \t\r\n")
		if l == "" {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' {
			in = l == "metadata:"
			continue
		}
		if v := metaValue([]string{strings.TrimSpace(l)}, key); in && v != "" {
			return v
		}
	}
	return ""
}

// AddMeta puts key first in doc's frontmatter, where it wins over a later
// one; a doc without frontmatter stays as it is.
func AddMeta(doc, key, value string) string {
	m, rest := SplitMeta(doc)
	first, block, ok := strings.Cut(m.Block, "\n")
	if !ok {
		return doc
	}
	return first + "\n" + key + ": " + strconv.Quote(value) + "\n" + block + rest
}

// Flagged reports which sections lint hits: all of them when it hits lead
// (the path and title) or the frontmatter, which every section shows, else
// each one by its heading path and text.
func Flagged(lead string, meta Meta, secs []Section, lint func(string) bool) []bool {
	out := make([]bool, len(secs))
	all := lint(lead) || lint(meta.Block)
	for i, s := range secs {
		out[i] = all || lint(strings.Join(s.Path, " > ")+"\n"+s.Text)
	}
	return out
}

var metaKey = regexp.MustCompile(`^([A-Za-z0-9_.-]+):(?:[ \t]+(.*))?$`)

// SplitMeta cuts the frontmatter off doc and returns the rest. A block with
// a line that is neither a key, an indented continuation, a list item nor
// blank is not frontmatter (a thematic break and prose, say): doc is
// returned whole.
func SplitMeta(doc string) (Meta, string) {
	first, rest, ok := strings.Cut(doc, "\n")
	if !ok || strings.TrimPrefix(strings.TrimRight(first, " \t\r"), "\ufeff") != "---" { // a BOM may lead
		return Meta{}, doc
	}
	var (
		m        Meta
		lines    []string
		consumed = len(first) + 1
	)
	for line := range strings.Lines(rest) {
		consumed += len(line)
		l := strings.TrimRight(line, " \t\r\n")
		if l == "---" || l == "..." {
			m.Block = doc[:consumed]
			if !strings.HasSuffix(m.Block, "\n") {
				m.Block += "\n"
			}
			m.Name, m.Description = metaValue(lines, "name"), metaValue(lines, "description")
			return m, doc[consumed:]
		}
		indented := l != "" && (l[0] == ' ' || l[0] == '\t')
		if l != "" && !indented && !strings.HasPrefix(l, "- ") && l != "-" && !metaKey.MatchString(l) {
			return Meta{}, doc
		}
		lines = append(lines, l)
	}
	return Meta{}, doc
}

// metaValue reads one top-level key: a quoted value (JSON-style double
// quotes, or single quotes), a | or > block scalar, or a plain value
// folded with its indented continuation lines.
func metaValue(lines []string, key string) string {
	for i, l := range lines {
		m := metaKey.FindStringSubmatch(l)
		if m == nil || m[1] != key {
			continue
		}
		v := strings.TrimSpace(m[2])
		var cont []string
		for _, c := range lines[i+1:] {
			if c != "" && c[0] != ' ' && c[0] != '\t' {
				break
			}
			cont = append(cont, strings.TrimSpace(c))
		}
		switch {
		case strings.HasPrefix(v, `"`):
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				return s
			}
			return strings.Trim(v, `"`)
		case strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && len(v) >= 2:
			return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		case strings.HasPrefix(v, "|"):
			return strings.TrimSpace(strings.Join(cont, "\n"))
		case strings.HasPrefix(v, ">"):
			return strings.Join(strings.Fields(strings.Join(cont, " ")), " ")
		}
		return strings.Join(strings.Fields(v+" "+strings.Join(cont, " ")), " ")
	}
	return ""
}
