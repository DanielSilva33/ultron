package docindex

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// Split so the repo's own canary scan never sees a whole key.
var planted = "sk-ant-" + "api03-" + strings.Repeat("Q7x", 8)

func TestPrepareLeavesACleanFileAsIs(t *testing.T) {
	body := "intro\n# A\ntext\n## B\nmore\n"
	if p := Prepare("notes/a.md", body); p.Skip || len(p.Findings) != 0 || p.Body != body {
		t.Fatalf("%+v", p)
	}
}

// Only the flagged section loses its text; its heading and every anchor
// stay, and neither the body nor the finding carries the value.
func TestPrepareQuarantinesTheFlaggedSection(t *testing.T) {
	body := "intro line\n# Deploy\nSteps.\n## Keys\nThe key is " + planted + " for now.\n## Keys\nsecond\n```sh\n# not a heading\n```\n"
	p := Prepare("notes/deploy.md", body)
	if p.Skip || len(p.Findings) != 1 || p.Findings[0].Anchor != "notes/deploy.md#keys" || p.Findings[0].Rule != "anthropic" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Body, planted) || strings.Contains(p.Findings[0].Rule+p.Findings[0].Anchor, planted) {
		t.Fatal("the value left the edge")
	}
	if !strings.Contains(p.Body, "## Keys\n\n"+scanner.Quarantined) || !strings.Contains(p.Body, "Steps.") || !strings.Contains(p.Body, "# not a heading") {
		t.Fatalf("body %q", p.Body)
	}
	if !slices.Equal(anchors("notes/deploy.md", body), anchors("notes/deploy.md", p.Body)) {
		t.Fatal("anchors moved")
	}
	if _, err := docs.Build(api.DocRequest{Path: "notes/deploy.md", Scope: "global", Body: p.Body}); err != nil {
		t.Fatalf("the brain refuses the quarantined body: %v", err)
	}
	if _, err := docs.Build(api.DocRequest{Path: "notes/deploy.md", Scope: "global", Body: body}); err == nil {
		t.Fatal("the brain took the raw body")
	}
}

// The scanner sees each piece the brain stores: a key deep in a long
// section is found, and the preamble is quarantined without a heading.
func TestPrepareScansEveryPiece(t *testing.T) {
	long := "# Long\n" + strings.Repeat("A plain paragraph of prose about rollouts.\n\n", 80) + "token: " + planted + "\n"
	if p := Prepare("n/long.md", long); len(p.Findings) != 1 || p.Findings[0].Anchor != "n/long.md#long" {
		t.Fatalf("%+v", p.Findings)
	}
	if p := Prepare("n/pre.md", planted+"\n# A\nx\n"); len(p.Findings) != 1 || !strings.HasPrefix(p.Body, scanner.Quarantined+"\n\n# A") {
		t.Fatalf("%+v", p)
	}
}

// A flagged heading or path would ride the anchor or the title: nothing of
// the file is sent.
func TestPrepareQuarantinesTheWholeFile(t *testing.T) {
	for path, body := range map[string]string{
		"n/heading.md":         "# Fine\nx\n## Key " + planted + "\ny\n",
		"n/" + planted + ".md": "# Fine\nx\n",
		"n/meta.md":            "---\nname: Fine\ndescription: the key is " + planted + "\n---\nx\n",
	} {
		if p := Prepare(path, body); !p.Skip || len(p.Findings) != 1 || p.Findings[0].Anchor != "" || p.Body != "" {
			t.Errorf("%.20s: %+v", path, p)
		}
	}
}

// A redacted body keeps its frontmatter: the title and summary survive.
func TestPrepareKeepsTheFrontmatterOfARedactedBody(t *testing.T) {
	body := "---\nname: Deploy notes\n---\nintro\n# Keys\nThe key is " + planted + " for now.\n"
	p := Prepare("n/deploy.md", body)
	if p.Skip || len(p.Findings) != 1 || !strings.HasPrefix(p.Body, "---\nname: Deploy notes\n---\nintro") {
		t.Fatalf("%+v", p)
	}
	if m, _ := mdchunk.SplitMeta(p.Body); m.Name != "Deploy notes" {
		t.Fatalf("meta %+v", m)
	}
}

type svcUpserter struct{ docs.Service }

func (s svcUpserter) UpsertDoc(ctx context.Context, r api.DocRequest) (api.DocResponse, error) {
	return s.Upsert(ctx, r)
}

// Accept (ULT-19b): a full run over a root, then a second run, writes no
// row the second time; the planted secret file is quarantined and its
// value is nowhere in the index.
func TestRunIsIdempotentAndQuarantines(t *testing.T) {
	db := pgtest.New(t)
	su := db.Pool(t, "")
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	dir := t.TempDir()
	files := map[string]string{
		"README.md":           "# Notes\nWhere the notes live.\n",
		"decisions/DA-1.md":   "# DA-1 Sessions\nMove sessions to Postgres.\n## Rollback\n" + strings.Repeat("Keep the old table for a week.\n\n", 60),
		"ops/deploy.md":       "# Deploy\nRun the gate.\n## Credentials\nexport KEY=" + planted + "\n",
		"ops/leak.md":         "# Key " + planted + "\nx\n",
		".hidden/skip.md":     "# Hidden\nnot indexed\n",
		"node_modules/x.md":   "# Dep\nnot indexed\n",
		"decisions/notes.txt": "not markdown",
	}
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	roots := []config.IndexRoot{{Name: "notes", Root: dir, Scope: "project:demo-app"}}
	c, err := Corpus(roots)
	if err != nil {
		t.Fatal(err)
	}
	up := svcUpserter{docs.Service{Store: postgres.Docs{Pool: app}, Roots: config.Index{Roots: roots}.Scopes()}}
	var out strings.Builder
	st, err := Run(ctx, c.Documents, up, &out)
	if err != nil || st.Files != 4 || st.Created != 3 || st.QuarantinedSections != 1 || st.QuarantinedFiles != 1 || st.Errors != 0 {
		t.Fatalf("first run %s %v\n%s", st, err, out.String())
	}
	if !strings.Contains(out.String(), "quarantined: notes/ops/deploy.md#credentials (") ||
		!strings.Contains(out.String(), "quarantined: notes/ops/leak.md (") || strings.Contains(out.String(), planted) {
		t.Fatalf("output %q", out.String())
	}
	before := versions(t, su)
	st, err = Run(ctx, c.Documents, up, io.Discard)
	if err != nil || st.Unchanged != 3 || st.Created+st.Updated != 0 {
		t.Fatalf("second run %s %v", st, err)
	}
	if after := versions(t, su); after != before {
		t.Fatalf("the second run wrote rows:\n%s\n%s", before, after)
	}
	var n, leaks int
	var scopes []string
	if err := su.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE c.body LIKE '%' || $1 || '%' OR c.header LIKE '%' || $1 || '%'
	OR d.path LIKE '%' || $1 || '%' OR d.title LIKE '%' || $1 || '%'), array_agg(DISTINCT d.scope)
FROM chunk c JOIN doc d ON d.id = c.doc_id`, planted).Scan(&n, &leaks, &scopes); err != nil {
		t.Fatal(err)
	}
	if n < 5 || leaks != 0 || !slices.Equal(scopes, []string{"project:demo-app"}) {
		t.Fatalf("chunks %d leaks %d scopes %v", n, leaks, scopes)
	}
	var paths []string
	if err := su.QueryRow(ctx, `SELECT array_agg(path ORDER BY path COLLATE "C") FROM doc`).Scan(&paths); err != nil {
		t.Fatal(err)
	}
	if want := []string{"notes/README.md", "notes/decisions/DA-1.md", "notes/ops/deploy.md"}; !slices.Equal(paths, want) {
		t.Fatalf("docs %v, want %v", paths, want)
	}
}

// versions is every doc, chunk and lexeme_stat row's xmin: equal before and
// after means no row was inserted, updated or deleted.
func versions(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT concat_ws(' | ',
	(SELECT string_agg(id || ':' || xmin, ',' ORDER BY id) FROM doc),
	(SELECT string_agg(id || ':' || xmin, ',' ORDER BY id) FROM chunk),
	(SELECT string_agg(field || lexeme || ':' || xmin, ',' ORDER BY field, lexeme) FROM lexeme_stat))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A paths entry, or a folder on its way, that is a symlink out of the root
// indexes nothing under the root's scope.
func TestCorpusStaysInsideTheRoot(t *testing.T) {
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(out, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"outside.md", "sub/deep.md"} {
		if err := os.WriteFile(filepath.Join(out, f), []byte("# Outside\nprivate\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "real.md"), []byte("# Real\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"docs": out, "README.md": filepath.Join(out, "outside.md"), "via": out} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	ok := []config.IndexRoot{{Name: "demo-app", Root: root, Scope: "project:demo-app", Paths: []string{"real.md"}}}
	if c, err := Corpus(ok); err != nil || len(c.Documents) != 1 {
		t.Fatalf("control: %v", err)
	}
	for _, p := range []string{"docs", "README.md", "via/sub", "via/sub/deep.md", "real.md/../docs"} {
		r := []config.IndexRoot{{Name: "demo-app", Root: root, Scope: "project:demo-app", Paths: []string{p}}}
		if c, err := Corpus(r); err == nil {
			t.Errorf("%s: indexed %d docs from outside the root", p, len(c.Documents))
		}
	}
}

// A secret on a long line that the piece cut splits in two is caught by the
// whole-section scan, on the edge and in the brain.
func TestPrepareCatchesASecretSplitAcrossPieces(t *testing.T) {
	secret := "pass" + "word=hunter2abc"
	var body string
	for pad := 1400; pad < 1700 && body == ""; pad++ {
		b := "# Long\n" + strings.Repeat("lorem ", pad/6) + strings.Repeat("z", pad%6) + " " + secret + " " + strings.Repeat("ipsum ", 100) + "\n"
		split := true
		for _, p := range mdchunk.Pieces(mdchunk.Split(b)[0].Text) {
			if scanner.Scan(p) != "" {
				split = false
			}
		}
		if split {
			body = b
		}
	}
	if body == "" {
		t.Fatal("no offset splits the secret; the piece cut changed")
	}
	if p := Prepare("n/long.md", body); len(p.Findings) != 1 || strings.Contains(p.Body, "hunter2abc") {
		t.Fatalf("edge: %+v", p.Findings)
	}
	if _, err := docs.Build(api.DocRequest{Path: "n/long.md", Scope: "global", Body: body}); !errors.Is(err, docs.ErrSecret) {
		t.Fatalf("brain: %v", err)
	}
}

// Removing a root, or moving it to another scope, hides the docs indexed
// under the old entry: the route refuses to rewrite them, so search must.
func TestLexicalDropsDocsOfAStaleRoot(t *testing.T) {
	db := pgtest.New(t)
	su := db.Pool(t, "")
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	store, search := postgres.Docs{Pool: db.Pool(t, "ultron_app")}, postgres.Reader{Pool: db.Pool(t, "ultron_ro")}
	svc := docs.Service{Store: store, Search: search, Roots: map[string]string{"notes": "project:demo-app"}}
	if _, err := svc.Upsert(ctx, api.DocRequest{Path: "notes/rollback.md", Body: "# Rollback\nKeep the old table for a week.\n"}); err != nil {
		t.Fatal(err)
	}
	scopes := []string{"project:demo-app", "global"}
	for name, roots := range map[string]map[string]string{
		"control": {"notes": "project:demo-app"},
		"removed": {},
		"rescope": {"notes": "global"},
	} {
		svc.Roots = roots
		hits, err := svc.Lexical(ctx, "rollback table", scopes, 10)
		if err != nil {
			t.Fatal(err)
		}
		if (name == "control") != (len(hits) > 0) {
			t.Errorf("%s: %d hits", name, len(hits))
		}
	}
}

// A memory note's frontmatter ends in originSessionId: <uuid> then "---",
// which mdchunk reads as a setext heading: the session id must not
// quarantine the file (ULT-19c), and a named UUID still quarantines.
func TestPrepareKeepsASessionIDButNotANamedUUID(t *testing.T) {
	u := "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90"
	note := "---\nname: demo\noriginSessionId: " + u + "\n---\n\nBody text.\n## Next\nmore\n"
	if p := Prepare("memory/demo.md", note); p.Skip || len(p.Findings) != 0 || p.Body != note {
		t.Fatalf("session id: %+v", p)
	}
	named := "# A\nx\n## B\nrailway token " + u + "\n"
	p := Prepare("n/a.md", named)
	if p.Skip || len(p.Findings) != 1 || p.Findings[0].Rule != "uuid" || strings.Contains(p.Body, u) {
		t.Fatalf("named uuid: %+v", p)
	}
}

// A plan heading "Truth pass: a, b" stays indexed as a heading (ULT-19c).
func TestPrepareKeepsAPassListHeading(t *testing.T) {
	body := "# Plan\nx\n## PLAN-1 — Truth pass: marketing, app and docs\ny\n"
	if p := Prepare("n/plan.md", body); p.Skip || len(p.Findings) != 0 || p.Body != body {
		t.Fatalf("%+v", p)
	}
}

// ULT-19c: the edge sends its root's scope. A root the brain's roots file
// still holds under the old scope is refused, file by file, and stores
// nothing.
func TestRunSendsTheScopeAndTheBrainRefusesAMismatch(t *testing.T) {
	db := pgtest.New(t)
	su := db.Pool(t, "")
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for rel, body := range map[string]string{"a.md": "# A\nx\n", "b/c.md": "# C\ny\n"} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Corpus([]config.IndexRoot{{Name: "a", Root: dir, Scope: "project:demo-new"}})
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	up := scopeSpy{svcUpserter{docs.Service{Store: postgres.Docs{Pool: db.Pool(t, "ultron_app")},
		Roots: map[string]string{"a": "project:demo-old"}}}, &sent}
	var out strings.Builder
	st, err := Run(ctx, c.Documents, up, &out)
	if err != nil || st.Files != 2 || st.Errors != 2 || st.Created+st.Updated+st.Unchanged != 0 {
		t.Fatalf("run %s %v\n%s", st, err, out.String())
	}
	if !slices.Equal(sent, []string{"project:demo-new", "project:demo-new"}) ||
		strings.Count(out.String(), docs.ErrScopeMismatch.Error()) != 2 {
		t.Fatalf("sent %v\n%s", sent, out.String())
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT (SELECT count(*) FROM doc) + (SELECT count(*) FROM chunk)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d doc and chunk rows (%v), want 0", n, err)
	}
}

type scopeSpy struct {
	svcUpserter
	sent *[]string
}

func (s scopeSpy) UpsertDoc(ctx context.Context, r api.DocRequest) (api.DocResponse, error) {
	*s.sent = append(*s.sent, r.Scope)
	return s.svcUpserter.UpsertDoc(ctx, r)
}
