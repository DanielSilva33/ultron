package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/searchleg"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// --misses and --sweep both print the now subset twice.
func TestEvalPrintsTheNowSubsetTwice(t *testing.T) {
	pgtest.New(t) // skips without the test database
	t.Setenv(searchleg.EnvURL, "")
	t.Setenv(searchleg.EnvModel, "")
	dir := t.TempDir()
	write := func(p, body string) {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mem/now.md", "# CURRENT STATE\nThe export runs on the new worker.\n")
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		write("work/"+n+".md", "# Walrus\nwalrus walrus rotation\n")
	}
	q := func(id, text string) eval.Query {
		return eval.Query{ID: id, Query: text, Lang: "en", Caller: "operator", Scope: []string{"project:demo-app"},
			Expect: []string{"mem/now.md#current-state"}, Subset: eval.SubsetNow}
	}
	b, err := json.Marshal(eval.Set{Version: 1, Name: "now", Subsets: []string{eval.SubsetNow},
		Corpus: []eval.Root{{Name: "mem", Root: "mem", Scope: "project:demo-app", Class: domain.RootMemory},
			{Name: "work", Root: "work", Scope: "project:demo-app", Class: domain.RootSessions}},
		Queries: []eval.Query{q("found", "export worker"), q("crowded", "walrus rotation")}})
	if err != nil {
		t.Fatal(err)
	}
	write("set.json", string(b))
	const want = "R@5 ranked alone 0.50 (1/2), with the block 1.00 (2/2); only the block: crowded; neither: -"
	for _, mode := range [][]string{{"--misses"}, {"--sweep", "default"}} {
		var out bytes.Buffer
		args := append([]string{"--set", filepath.Join(dir, "set.json"), "--embedder", "fake"}, mode...)
		if err := evalCmd(t.TempDir(), args, &out); err != nil {
			t.Fatalf("%v: %v", mode, err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%v: no %q in\n%s", mode, want, out.String())
		}
	}
}
