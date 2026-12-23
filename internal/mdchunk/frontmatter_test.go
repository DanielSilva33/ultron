package mdchunk

import (
	"strings"
	"testing"
)

const memoryNote = "---\nname: Repo layout\ndescription: Four repos; qa is local-only.\ntype: project\n" +
	"originSessionId: 0b6f2a2e-1c1d-4a57-9e43-7a0d1c2f9b11\n---\n\nEverything lives on `main`.\n\n## Why\nOne deploy path.\n"

func TestSplitMetaReadsAMemoryNote(t *testing.T) {
	m, rest := SplitMeta(memoryNote)
	if m.Name != "Repo layout" || m.Description != "Four repos; qa is local-only." {
		t.Fatalf("meta %+v", m)
	}
	if m.Block+rest != memoryNote || !strings.HasPrefix(rest, "\nEverything") {
		t.Fatalf("block %q rest %q", m.Block, rest)
	}
	secs := Split(memoryNote)
	if len(secs) != 2 || secs[0].Heading || secs[0].Text != "Everything lives on `main`." || secs[1].Slug != "why" {
		t.Fatalf("sections %+v", secs)
	}
}

// A frontmatter-only note keeps one bare section for its name and summary;
// an empty file still has none.
func TestSplitFrontmatterOnlyKeepsABareSection(t *testing.T) {
	for _, doc := range []string{"---\nname: x\n---\n", "---\nname: x\n---\n\n  \n"} {
		if secs := Split(doc); len(secs) != 1 || secs[0].Heading || secs[0].Text != "" || Anchor("m/x.md", secs[0]) != "m/x.md" {
			t.Fatalf("%q: sections %+v", doc, secs)
		}
	}
	if secs := Split(""); len(secs) != 0 {
		t.Fatalf("empty file: sections %+v", secs)
	}
}

func TestSplitMetaValues(t *testing.T) {
	for _, c := range []struct{ doc, name, desc string }{
		{"---\nname: \"a \\\"b\\\" c\"\ndescription: 'it''s'\n---\n", `a "b" c`, "it's"},
		{"---\r\nname: x\r\ndescription: >-\n  folded\n  text\n---\r\nbody\n", "x", "folded text"},
		{"---\ndescription: |\n  line one\n  line two\ntags:\n  - a\n...\n", "", "line one\nline two"},
		{"---\ndescription: plain\n  continued\nname:\n---\n", "", "plain continued"},
	} {
		m, _ := SplitMeta(c.doc)
		if m.Block == "" || m.Name != c.name || m.Description != c.desc {
			t.Errorf("%q: %+v", c.doc, m)
		}
	}
}

// A thematic break with prose under it, or a block never closed, is text.
func TestSplitMetaLeavesTextAlone(t *testing.T) {
	for _, doc := range []string{
		"---\nSome prose, not a key.\n---\n# H\n",
		"---\nname: x\n# H\nbody\n",
		"intro\n---\nname: x\n---\n",
		"---",
	} {
		if m, rest := SplitMeta(doc); m != (Meta{}) || rest != doc {
			t.Errorf("%q: meta %+v rest %q", doc, m, rest)
		}
	}
}

func TestSplitMetaSkipsALeadingBOM(t *testing.T) {
	m, rest := SplitMeta("\ufeff---\nname: x\n---\n# H\n")
	if m.Name != "x" || rest != "# H\n" {
		t.Errorf("meta %+v rest %q", m, rest)
	}
}

// A thematic break, a list, then another break reads as frontmatter: the
// list is metadata, never indexed (it is still scanned and hashed).
func TestSplitMetaTakesABreakListBreakAsMeta(t *testing.T) {
	if m, rest := SplitMeta("---\n- a\n- b\n---\n# H\n"); m.Block == "" || rest != "# H\n" {
		t.Errorf("meta %+v rest %q", m, rest)
	}
}
