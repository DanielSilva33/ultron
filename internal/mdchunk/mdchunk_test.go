package mdchunk

import (
	"slices"
	"strings"
	"testing"
)

func TestSplitHeadings(t *testing.T) {
	doc := "intro line\n# Title\nbody\n```sh\n# not a heading\n```\n    # indented code\n#hashtag\n## Same\na\n## Same\nb\n### Closing ###\n"
	var got []string
	for _, s := range Split(doc) {
		got = append(got, s.Slug)
	}
	want := []string{"", "title", "same", "same-1", "closing"}
	if !slices.Equal(got, want) {
		t.Fatalf("slugs %q, want %q", got, want)
	}
	if s := Split(doc)[1].Text; !strings.Contains(s, "# not a heading") || !strings.Contains(s, "#hashtag") {
		t.Fatalf("fenced and non-heading lines left the chunk: %q", s)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"DA-12: Move sessions to Postgres": "da-12-move-sessions-to-postgres",
		"Build database URLs with net/url": "build-database-urls-with-neturl",
		"Sessão de login":                  "sessão-de-login",
		"snake_case & co.":                 "snake_case--co",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugDropsLinkTargets(t *testing.T) {
	for in, want := range map[string]string{
		"[a](b)":                  "a",
		"See [the guide](x/y.md)": "see-the-guide",
		"![logo](l.png) Title":    "logo-title",
		"[unclosed](x":            "unclosedx",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitCarriesTheHeadingPath(t *testing.T) {
	doc := "pre\n# Guide\n## Setup\n### Linux\n## Usage\n# Appendix\n"
	var got []string
	for _, s := range Split(doc) {
		got = append(got, s.Title+"="+strings.Join(s.Path, ">"))
	}
	want := []string{"=", "Guide=Guide", "Setup=Guide>Setup", "Linux=Guide>Setup>Linux", "Usage=Guide>Usage", "Appendix=Appendix"}
	if !slices.Equal(got, want) {
		t.Fatalf("paths %q, want %q", got, want)
	}
}

func TestSplitClipsLongSlugsBeforeDeduplicating(t *testing.T) {
	h := "# " + strings.Repeat("é", 600) + "\n"
	secs := Split(h + "a\n" + h + "b\n")
	if len(secs) != 2 || secs[0].Slug == secs[1].Slug {
		t.Fatalf("slugs not distinct: %d sections", len(secs))
	}
	for _, s := range secs {
		if n := len([]rune(s.Slug)); n > MaxSlug {
			t.Fatalf("slug %d characters", n)
		}
	}
	if !strings.HasSuffix(secs[1].Slug, "-1") {
		t.Fatalf("second slug %q", secs[1].Slug[len(secs[1].Slug)-8:])
	}
}

func TestAnchor(t *testing.T) {
	ss := Split("pre\n# A\n")
	if a, b := Anchor("r/d.md", ss[0]), Anchor("r/d.md", ss[1]); a != "r/d.md" || b != "r/d.md#a" {
		t.Fatalf("anchors %q %q", a, b)
	}
}
