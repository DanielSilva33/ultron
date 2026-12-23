package lexical

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
)

func fixture(t *testing.T) (*eval.Source, *eval.Corpus) {
	t.Helper()
	if os.Getenv(EnvURL) == "" {
		t.Skip(EnvURL + " not set")
	}
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	return src, c
}

// The leg must pass the fixture gate on its own, return the corpus's own
// anchors, and leave no scratch database behind.
func TestLexicalLegPassesTheFixtureGate(t *testing.T) {
	src, c := fixture(t)
	ctx := context.Background()
	l, err := New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := postgres.Open(ctx, os.Getenv(EnvURL), os.Getenv(EnvPassword))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	// Only this leg's own database: sibling packages and parallel gates
	// create theirs on the same server.
	exists := func() bool {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, l.Database).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if !exists() {
		t.Fatalf("scratch database %q not found", l.Database)
	}
	res, err := eval.Run(ctx, src, c, []eval.Entry{{Ranker: l, Role: eval.RoleLeg}})
	l.Close()
	if err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatalf("scratch database %q left behind", l.Database)
	}
	rr := res.Rankers[0]
	if rr.Gate == nil || !rr.Gate.Pass {
		t.Fatalf("gate %+v, summary %+v", rr.Gate, rr.Summary)
	}
	if m := rr.Subsets["identifier"]; m.RecallAt10.Value != 1 {
		t.Fatalf("identifier R@10 %.2f", m.RecallAt10.Value)
	}
	for _, q := range rr.Queries {
		for _, a := range q.Top {
			if _, ok := c.Chunk(a); !ok {
				t.Fatalf("%s: anchor %q is not a corpus chunk", q.ID, a)
			}
		}
	}
}

func TestLexicalLegNeedsTheScratchServer(t *testing.T) {
	t.Setenv(EnvURL, "")
	if _, err := New(context.Background(), &eval.Corpus{}); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("no URL: %v", err)
	}
	t.Setenv(EnvURL, "postgres://u@127.0.0.1:5432/x")
	if _, err := New(context.Background(), &eval.Corpus{}); err == nil || !strings.Contains(err.Error(), "5441") {
		t.Fatalf("demo-pg URL: %v", err)
	}
}

// The leg indexes what `ultron index` sends: a flagged section is kept out,
// and a long section's pieces come back as one anchor.
func TestLexicalLegQuarantinesAndRanksAnchors(t *testing.T) {
	if os.Getenv(EnvURL) == "" {
		t.Skip(EnvURL + " not set")
	}
	key := "sk-ant-" + "api03-" + strings.Repeat("Z9q", 8)
	fsys := fstest.MapFS{
		"long.md":  {Data: []byte("# Airships\n" + strings.Repeat("The zeppelin fleet docks at the mast every night.\n\n", 60))},
		"short.md": {Data: []byte("# Hangar\nOne zeppelin hangar.\n")},
		"keys.md":  {Data: []byte("# Ops\nfine\n## Vault\nthe dirigible key is " + key + "\n")},
	}
	c, err := eval.LoadCorpus([]eval.Root{{Name: "notes", Root: "mem", Scope: "global"}}, func(string) (fs.FS, error) { return fsys, nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.QuarantinedSections != 1 || l.QuarantinedFiles != 0 {
		t.Fatalf("quarantined %d sections %d files", l.QuarantinedSections, l.QuarantinedFiles)
	}
	hits, err := l.Rank(ctx, eval.Request{Text: "zeppelin", Scope: []string{"global"}}, 5)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.Anchor)
	}
	if len(got) != 2 || !slices.Contains(got, "notes/long.md#airships") || !slices.Contains(got, "notes/short.md#hangar") {
		t.Fatalf("anchors %v", got)
	}
	if hits, err := l.Rank(ctx, eval.Request{Text: "dirigible", Scope: []string{"global"}}, 5); err != nil || len(hits) != 0 {
		t.Fatalf("quarantined text indexed: %v %v", hits, err)
	}
}
