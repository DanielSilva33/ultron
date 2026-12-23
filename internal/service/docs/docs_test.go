package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

func TestBuildChunksLikeTheEvalCorpus(t *testing.T) {
	body := "intro\n# Sessions (DA-12)\nMove to Postgres.\n## Rollback\nSee internal/eval/corpus.go.\n## Rollback\nagain\n"
	d, err := Build(api.DocRequest{Path: "demo-app/decisions/DA-12.md", Scope: "project:demo-app", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, c := range d.Chunks {
		got = append(got, mdchunk.Anchor(d.Path, mdchunk.Section{Heading: c.Heading, Slug: c.Slug}))
	}
	for _, s := range mdchunk.Split(body) {
		want = append(want, mdchunk.Anchor(d.Path, s))
	}
	if !slices.Equal(got, want) || len(got) != 4 {
		t.Fatalf("anchors %q, want %q", got, want)
	}
	if d.Title != "Sessions (DA-12)" || d.Chunks[2].Path != "Sessions (DA-12) > Rollback" {
		t.Fatalf("title %q path %q", d.Title, d.Chunks[2].Path)
	}
	c := d.Chunks[2]
	for _, id := range []string{"da-12", "demo-app/decisions/da-12.md", "internal/eval/corpus.go"} {
		if !slices.Contains(c.Idents, id) {
			t.Errorf("chunk idents %q lack %q", c.Idents, id)
		}
	}
	if c.Tokens != mdchunk.EstimateTokens(c.Body) || c.Ord != 2 {
		t.Fatalf("tokens %d ord %d", c.Tokens, c.Ord)
	}
	same, _ := Build(api.DocRequest{Path: "x/y.md", Scope: "global", Body: body})
	other, _ := Build(api.DocRequest{Path: "x/y.md", Scope: "global", Body: body + " "})
	if same.Hash != d.Hash || other.Hash == d.Hash {
		t.Fatal("hash must follow the body only")
	}
	if t2, _ := Build(api.DocRequest{Path: "x/notes.md", Scope: "global", Body: "no heading"}); t2.Title != "notes" {
		t.Fatalf("default title %q", t2.Title)
	}
}

func TestBuildRejects(t *testing.T) {
	ok := api.DocRequest{Path: "r/a.md", Scope: "global", Body: "# A\n"}
	for name, mut := range map[string]func(*api.DocRequest){
		"absolute path": func(r *api.DocRequest) { r.Path = "/Users/alice/a.md" },
		"dot dot":       func(r *api.DocRequest) { r.Path = "r/../a.md" },
		"no root":       func(r *api.DocRequest) { r.Path = "a.md" },
		"not md":        func(r *api.DocRequest) { r.Path = "r/a.txt" },
		"fragment":      func(r *api.DocRequest) { r.Path = "r/a#b.md" },
		"control":       func(r *api.DocRequest) { r.Path = "r/a\n.md" },
		"long path":     func(r *api.DocRequest) { r.Path = "r/" + strings.Repeat("a", 512) + ".md" },
		"scope":         func(r *api.DocRequest) { r.Scope = "project:Demo" },
		"title":         func(r *api.DocRequest) { r.Title = strings.Repeat("é", 201) },
		"sha":           func(r *api.DocRequest) { r.GitSHA = strings.Repeat("A", 40) },
		"body size":     func(r *api.DocRequest) { r.Body = strings.Repeat("a", api.MaxDocBody+1) },
		"body nul":      func(r *api.DocRequest) { r.Body = "a\x00b" },
		"body utf8":     func(r *api.DocRequest) { r.Body = "a\xffb" },
		"sections":      func(r *api.DocRequest) { r.Body = strings.Repeat("# h\n", maxChunks+1) },
	} {
		r := ok
		mut(&r)
		if _, err := Build(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Build(ok); err != nil {
		t.Fatal(err)
	}
}

// A huge section becomes pieces within the token cap, all under its
// anchor, numbered in order, each with a header naming its part.
func TestBuildCutsAHugeSectionIntoPieces(t *testing.T) {
	body := "# Big\n" + strings.Repeat("é", 64<<10)
	d, err := Build(api.DocRequest{Path: "r/big.md", Scope: "global", Body: body})
	if err != nil || len(d.Chunks) < 40 {
		t.Fatal(err, len(d.Chunks))
	}
	var all strings.Builder
	for i, c := range d.Chunks {
		if c.Slug != "big" || c.Part != i || c.Ord != i || c.Tokens > mdchunk.MaxPieceTokens ||
			!strings.HasSuffix(c.Header, fmt.Sprintf("part %d/%d", i+1, len(d.Chunks))) {
			t.Fatalf("piece %d: slug %q part %d tokens %d header %q", i, c.Slug, c.Part, c.Tokens, c.Header)
		}
		all.WriteString(c.Body)
	}
	if strings.Count(all.String(), "é") != 64<<10 {
		t.Fatal("pieces lost text")
	}
}

// A credential anywhere refuses the whole doc: path, title or a piece.
func TestBuildRefusesSecrets(t *testing.T) {
	key := "sk-ant-" + "api03-abcdefghijklmnop"
	for name, req := range map[string]api.DocRequest{
		"body":    {Path: "r/a.md", Scope: "global", Body: "# A\nfine\n## B\nthe key is " + key + "\n"},
		"title":   {Path: "r/a.md", Scope: "global", Title: key, Body: "# A\nfine\n"},
		"path":    {Path: "r/" + key + ".md", Scope: "global", Body: "# A\nfine\n"},
		"summary": {Path: "r/a.md", Scope: "global", Body: "---\ndescription: the key is " + key + "\n---\n# A\nfine\n"},
	} {
		if _, err := Build(req); !errors.Is(err, ErrSecret) || strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// ULT-19e: frontmatter is metadata. A memory note's title is its name, its
// description the summary, and no piece starts with a frontmatter line.
func TestBuildReadsFrontmatterAsMetadata(t *testing.T) {
	note := "---\nname: Repo layout\ndescription: Four repos; qa is local-only.\ntype: project\n---\n\nEverything on main.\n\n## Why\nOne path.\n"
	d, err := Build(api.DocRequest{Path: "memory/repo_layout.md", Scope: "global", Body: note})
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Repo layout" || d.Summary != "Four repos; qa is local-only." || len(d.Chunks) != 2 {
		t.Fatalf("title %q summary %q chunks %d", d.Title, d.Summary, len(d.Chunks))
	}
	for _, c := range d.Chunks {
		if strings.HasPrefix(c.Body, "---") || strings.Contains(c.Body, "name:") || strings.Contains(c.Body, "description:") {
			t.Fatalf("piece %q carries the frontmatter", c.Body)
		}
	}
	if d.Chunks[0].Body != "Everything on main." {
		t.Fatalf("first piece %q", d.Chunks[0].Body)
	}
	// No name: the first heading, else the file name.
	for body, want := range map[string]string{
		"---\ndescription: x\n---\n# Heading\ny\n": "Heading",
		"---\ndescription: x\n---\ny\n":            "repo_layout",
	} {
		if d, err := Build(api.DocRequest{Path: "memory/repo_layout.md", Scope: "global", Body: body}); err != nil || d.Title != want {
			t.Errorf("%q: title %q (%v), want %q", body, d.Title, err, want)
		}
	}
}

// Two equal long headings stay distinct after the slug cap, so the
// UNIQUE (doc_id, slug) insert cannot collide.
func TestBuildKeepsLongEqualHeadingsDistinct(t *testing.T) {
	h := "## " + strings.Repeat("x", 600) + "\n"
	d, err := Build(api.DocRequest{Path: "r/long.md", Scope: "global", Body: h + "a\n" + h + "b\n"})
	if err != nil || len(d.Chunks) != 2 {
		t.Fatal(err, len(d.Chunks))
	}
	if a, b := d.Chunks[0].Slug, d.Chunks[1].Slug; a == b || len(a) > mdchunk.MaxSlug || len(b) > mdchunk.MaxSlug {
		t.Fatalf("slugs %d/%d bytes, equal %v", len(a), len(b), a == b)
	}
}

type fakeSearch struct{ got domain.LexicalQuery }

func (f *fakeSearch) SearchLexical(_ context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	f.got = q
	return nil, nil
}

func TestLexicalValidatesAndTokenizes(t *testing.T) {
	f := &fakeSearch{}
	s := Service{Search: f}
	ctx := context.Background()
	if _, err := s.Lexical(ctx, "what is DEMO-123", []string{"global"}, 10); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.got.Idents, []string{"demo-123", "demo", "123"}) || f.got.Limit != 10 {
		t.Fatalf("query %+v", f.got)
	}
	for name, call := range map[string]func() error{
		"no scope":  func() error { _, err := s.Lexical(ctx, "x", nil, 10); return err },
		"bad scope": func() error { _, err := s.Lexical(ctx, "x", []string{"all"}, 10); return err },
		"limit":     func() error { _, err := s.Lexical(ctx, "x", []string{"global"}, MaxLimit+1); return err },
		"long query": func() error {
			_, err := s.Lexical(ctx, strings.Repeat("a", maxQuery+1), []string{"global"}, 1)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The brain scans as the edge does: a session id in frontmatter is stored,
// a named UUID is refused (ULT-19c).
func TestBuildTakesASessionIDButNotANamedUUID(t *testing.T) {
	u := "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90"
	if _, err := Build(api.DocRequest{Path: "m/a.md", Scope: "global", Body: "---\noriginSessionId: " + u + "\n---\n\nx\n"}); err != nil {
		t.Fatalf("session id: %v", err)
	}
	if _, err := Build(api.DocRequest{Path: "m/a.md", Scope: "global", Body: "# A\nthe api key is " + u + "\n"}); !errors.Is(err, ErrSecret) {
		t.Fatalf("named uuid: %v", err)
	}
}

// A status marker covers its section and the sections under it; one in the
// front matter or under the file's first heading covers the file.
func TestBuildReadsSectionStatus(t *testing.T) {
	status := func(body string) map[string]string {
		t.Helper()
		d, err := Build(api.DocRequest{Path: "demo-app/x.md", Scope: "project:demo-app", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range d.Chunks {
			out[c.Slug] = c.Status
		}
		return out
	}
	eq := func(name string, got, want map[string]string) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	eq("file marker under the title", status("# DA-07: MySQL\n\nStatus: superseded by DA-12.\n\n## Decision\nMySQL.\n### Detail\nx\n"),
		map[string]string{"da-07-mysql": "superseded", "decision": "superseded", "detail": "superseded"})
	eq("banner", status("# Plan v2\n\n> **SUPERSEDED by `16-plan-v3.md` (2026-12-19).** Kept for history.\n\n## Items\nx\n"),
		map[string]string{"plan-v2": "superseded", "items": "superseded"})
	eq("one section of a log", status("# Decisions\n\n## DEC-1\n\n- **Status:** superseded by DEC-2\n\n### Why\nx\n\n## DEC-2\n\nStatus: accepted\n"),
		map[string]string{"decisions": "active", "dec-1": "superseded", "why": "superseded", "dec-2": "active"})
	eq("proposal", status("# Backlog\n\nStatus: **proposal, 2026-12-09. Nothing here is approved.**\n\n## Items\nx\n"),
		map[string]string{"backlog": "proposed", "items": "proposed"})
	if got := status("---\nname: old-note\ndescription: \"Superseded as a backlog by PLAN.md.\"\n---\n\n# Note\nx\n"); got["note"] != "superseded" {
		t.Errorf("front matter: %v", got)
	}
	eq("table, fence and in part", status("# Sets\n\n| Subset | N |\n|---|---|\n| Superseded and temporal traps | 10 |\n\n## Patch\n\n```\n**Superseded by ADR-2.**\n```\n\n## Item\n\nSuperseded in part (2026-12-09): see DEMO-26.\n\n## Gone\n\n~~~\nx\n~~~\nSuperseded — see RB-03.\n"),
		map[string]string{"sets": "active", "patch": "active", "item": "active", "gone": "superseded"})
	eq("not a marker", status("# Plan v3\n\nSupersedes `plan-v2.md`. Status of every item below.\n\n## Superseded items\n\nNone were superseded.\n\n## Late\n1\n2\n3\n4\n5\n6\n7\n8\nStatus: superseded\n"),
		map[string]string{"plan-v3": "active", "superseded-items": "active", "late": "active"})
}
