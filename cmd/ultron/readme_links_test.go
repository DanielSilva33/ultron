package main

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

var (
	codeSpan = regexp.MustCompile("`[^`\n]*`")
	mdTarget = regexp.MustCompile(`\]\(\s*<?([^)\s>]+)|(?m)^ {0,3}\[[^\]\n]+\]:\s*<?([^\s>]+)|(?:src|href)="([^"]+)"`)
	docsWord = regexp.MustCompile(`(?:^|[^\w/.-])(docs/[a-z0-9/-]+\.md)(?:#([\w-]+))?`)
	// sampleDocs hold documents that are made up.
	sampleDocs = regexp.MustCompile(`^(?:internal/eval/fixture/|web/src/api/mock|deploy/config\.example\.json$)`)
	// aside points at a heading in plain words: "see The gate below".
	aside  = regexp.MustCompile(`(?i)\bsee\s+([^.;:()\[\]]{1,60}?)\s+(below|above)\b`)
	scheme = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+.-]*:|//)`)
)

// prose is a document without its code blocks and code spans.
func prose(doc string) string { return codeSpan.ReplaceAllString(unfenced(doc), "") }

func unfenced(doc string) string {
	var b strings.Builder
	fence := ""
	for _, l := range strings.Split(doc, "\n") {
		in := strings.TrimLeft(l, " ")
		switch {
		case fence != "":
			if strings.HasPrefix(in, fence) {
				fence = ""
			}
			continue
		case strings.HasPrefix(in, "```"), strings.HasPrefix(in, "~~~"):
			fence = in[:3]
			continue
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// badAsides names every "see X below" or "see X above" where X is no heading
// on that side of the same document. A link has no such trouble.
func badAsides(files map[string]string, docs []string) (bad []string) {
	plain := func(s string) string {
		s = strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "")), " "))
		return strings.TrimPrefix(s, "the ")
	}
	for _, doc := range docs {
		text := unfenced(files[doc])
		for _, m := range aside.FindAllStringSubmatchIndex(text, -1) {
			name, way, side := text[m[2]:m[3]], strings.ToLower(text[m[4]:m[5]]), text[:m[0]]
			if way == "below" {
				side = text[m[1]:]
			}
			if !slices.ContainsFunc(mdchunk.Split(side), func(s mdchunk.Section) bool { return s.Heading && plain(s.Title) == plain(name) }) {
				bad = append(bad, doc+": no heading "+way+" named "+name+": make it a link")
			}
		}
	}
	return bad
}

// badLinks names every link of the documents to a file git does not list, or
// to a heading its document does not have. files are the tracked ones by name.
func badLinks(files map[string]string, docs []string) (links int, bad []string) {
	for _, doc := range docs {
		for _, m := range mdTarget.FindAllStringSubmatch(prose(files[doc]), -1) {
			to := m[1] + m[2] + m[3]
			if scheme.MatchString(to) {
				continue
			}
			links++
			name, anchor, _ := strings.Cut(to, "#")
			name, err := url.PathUnescape(name)
			at := path.Join(path.Dir(doc), name)
			if name == "" {
				at = doc
			}
			text, there := files[at]
			if !there { // a folder is a link too
				for f := range files {
					there = there || strings.HasPrefix(f, at+"/")
				}
			}
			switch {
			case err != nil || strings.HasPrefix(to, "/") || !there:
				bad = append(bad, doc+": no file "+to)
			case anchor != "" && !hasHeading(text, anchor):
				bad = append(bad, doc+": no heading "+to)
			}
		}
	}
	return links, bad
}

// badWords names every docs/x.md or docs/x.md#heading that the code says, in a
// message or a comment, and that is not there. Tests and sample data have
// documents of their own, and docs/SPEC.md is a file of the project at work: the
// names here are in small letters.
func badWords(files map[string]string) (words int, bad []string) {
	for name, text := range files {
		if strings.HasSuffix(name, ".md") || strings.HasSuffix(name, "_test.go") || strings.Contains(name, "/testdata/") || sampleDocs.MatchString(name) {
			continue
		}
		for _, m := range docsWord.FindAllStringSubmatch(text, -1) {
			words++
			if _, there := files[m[1]]; !there {
				bad = append(bad, name+": no file "+m[1])
			} else if m[2] != "" && !hasHeading(files[m[1]], m[2]) {
				bad = append(bad, name+": no heading "+m[1]+"#"+m[2])
			}
		}
	}
	slices.Sort(bad)
	return words, bad
}

func hasHeading(text, slug string) bool {
	return slices.ContainsFunc(mdchunk.Split(text), func(s mdchunk.Section) bool { return s.Heading && s.Slug == slug })
}

func TestReadmeLinksLeadSomewhere(t *testing.T) {
	files, docs := map[string]string{}, []string{}
	for _, f := range trackedFiles(t) {
		files[f.name] = f.text
		if f.name == "README.md" || f.name == "web/README.md" || strings.HasPrefix(f.name, "docs/") && strings.HasSuffix(f.name, ".md") {
			docs = append(docs, f.name)
		}
	}
	for _, want := range []string{"README.md", "web/README.md", "docs/install.md"} {
		if !slices.Contains(docs, want) {
			t.Fatalf("git does not list %s", want)
		}
	}
	links, bad := badLinks(files, docs)
	if links < 20 {
		t.Errorf("only %d links read", links)
	}
	bad = append(bad, badAsides(files, docs)...)
	words, lost := badWords(files)
	if words < 10 {
		t.Errorf("only %d words in code name a file of docs/", words)
	}
	bad = append(bad, lost...)
	for _, b := range bad {
		t.Error(b)
	}
	if n := strings.Count(files["README.md"], "\n"); n >= 150 {
		t.Errorf("README.md has %d lines: under 150, the rest belongs in docs/", n)
	}
}

func TestReadmeLinkCheckSeesABadLink(t *testing.T) {
	files := map[string]string{
		"README.md":    "# Top\n\n## Set it up\n\n## Set it up\n",
		"docs/a.png":   "",
		"docs/b/c.txt": "",
	}
	for text, want := range map[string]string{
		"[a](../README.md) [b](../README.md#set-it-up-1) [c](#here)": "",
		"[a](a.png) [b](b/) [c](../docs) ![d](a.png \"title\")":      "",
		"<img src=\"a.png\"> [x](https://example.com/no#where)":      "",
		"[a]: a.png\n\n`[x](gone.md)`\n\n```\n[x](gone.md)\n```\n":   "",
		"[a](gone.md)":           "no file gone.md",
		"[a](README.md)":         "no file README.md", // it lies one folder up
		"[a](/README.md)":        "no file /README.md",
		"[a](../../README.md)":   "no file ../../README.md",
		"<img src=\"b.png\">":    "no file b.png",
		"[a]: gone.md":           "no file gone.md",
		"[a](../README.md#gone)": "no heading ../README.md#gone",
		"[a](#set-it-up)":        "no heading #set-it-up",
	} {
		files["docs/x.md"] = "# Here\n\n" + text
		_, bad := badLinks(files, []string{"docs/x.md"})
		if got := strings.TrimPrefix(strings.Join(bad, "|"), "docs/x.md: "); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestReadmeLinkCheckSeesABadAside(t *testing.T) {
	for text, want := range map[string]string{
		"see The gate below, see halt\nabove, see `The gate` below": "",
		"see below, [see Setup](y.md) and seen from above":          "",
		"```\nsee Setup below\n```":                                 "",
		"(see Setup below)":                                         "no heading below named Setup", // a heading of docs/y.md
		"See the gate above":                                        "no heading above named the gate",
		"see Halt below":                                            "no heading below named Halt",
		"see `item land` below":                                     "no heading below named `item land`",
	} {
		files := map[string]string{"docs/x.md": "# X\n\n## Halt\n\n" + text + "\n\n## The gate\n", "docs/y.md": "# Y\n\n## Setup\n"}
		got := strings.Join(badAsides(files, []string{"docs/x.md"}), "|")
		if want != "" {
			want = "docs/x.md: " + want + ": make it a link"
		}
		if got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestReadmeLinkCheckSeesABadWord(t *testing.T) {
	for text, want := range map[string]string{
		`errors.New("no key (docs/x.md#set-it-up)")`:  "",
		"// See docs/x.md. And docs/x.md, set it up.": "",
		`"other/docs/gone.md"`:                        "",
		"// see docs/gone.md":                         "a.go: no file docs/gone.md",
		`("docs/x.md#gone")`:                          "a.go: no heading docs/x.md#gone",
	} {
		files := map[string]string{"docs/x.md": "# X\n\n## Set it up\n", "a.go": text, "a_test.go": "docs/none.md"}
		if _, bad := badWords(files); strings.Join(bad, "|") != want {
			t.Errorf("%q: %q, want %q", text, bad, want)
		}
	}
}
