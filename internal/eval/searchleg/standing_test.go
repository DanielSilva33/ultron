package searchleg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
)

// standingSet: 230 work files outrank a memory note for one word, far past
// the old 200 read; a second note stands above it in its own class, and a
// third holds no word of its question.
func standingSet(t *testing.T) (*eval.Source, *eval.Corpus) {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 230; i++ {
		write(fmt.Sprintf("work/f/%03d.md", i), fmt.Sprintf("# Filler %03d\ngizmo gizmo gizmo\n", i))
	}
	write("mem/state.md", "# Target\none gizmo here\n")
	write("mem/other.md", "# Other\ngizmo and gizmo\n")
	write("mem/silent.md", "# Target\nwombat\n")
	q := func(id, text, expect string) eval.Query {
		return eval.Query{ID: id, Query: text, Lang: "en", Caller: "agent", Scope: []string{"project:demo-app"},
			Expect: []string{expect}, Subset: "all"}
	}
	set := eval.Set{Version: 1, Name: "standing", Subsets: []string{"all"},
		Corpus: []eval.Root{{Name: "work", Root: "work", Scope: "project:demo-app", Class: domain.RootDocs},
			{Name: "mem", Root: "mem", Scope: "project:demo-app", Class: domain.RootMemory}},
		Queries: []eval.Query{q("q-deep", "gizmo", "mem/state.md#target"), q("q-none", "gizmo", "mem/silent.md#target")}}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "set.json")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := eval.LoadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Set.Validate(c); err != nil {
		t.Fatal(err)
	}
	return src, c
}

func TestMissesRankTheAnswerPastTheCutAndNameWhatStandsAbove(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, c := standingSet(t)
	ctx := context.Background()
	ix, err := NewIndex(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ix.Classes = map[string]string{"work": domain.RootDocs, "mem": domain.RootMemory}
	rep, err := ix.Misses(ctx, src.Set, Config{Name: "search"})
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]Miss{}
	for _, m := range rep.Rows {
		rows[m.ID] = m
	}
	deep := rows["q-deep"]
	if deep.lex != 232 || deep.lexOwn != 2 || deep.Code != DeepLexical || deep.Answer != "memory/mem" {
		t.Errorf("q-deep: lex %d, own %d, code %s, answer %s; want rank 232 (past the old read of 200), second of its class, %s",
			deep.lex, deep.lexOwn, deep.Code, deep.Answer, DeepLexical)
	}
	if deep.AboveLex != "docs/work 230, memory/mem 1" || deep.Top != "docs/work 4, memory/mem 1" {
		t.Errorf("q-deep: above %q, top %q", deep.AboveLex, deep.Top)
	}
	if none := rows["q-none"]; none.Code != Unmatched || none.lex != 0 || !none.lexAll {
		t.Errorf("q-none: code %s, lex %d, whole %v; want %s: the leg was read whole and does not hold it", none.Code, none.lex, none.lexAll, Unmatched)
	}
	// An own cut of 10 holds q-deep (second of its class); it cannot hold q-none.
	if got := rep.Room(10); got != 1 {
		t.Errorf("room at 10: %d, want 1", got)
	}
	if got := rep.Room(1); got != 0 {
		t.Errorf("room at 1: %d, want 0: another note of the class stands above", got)
	}
	var out bytes.Buffer
	rep.Print(&out)
	for _, leak := range []string{"gizmo", "state.md", "mem/", "work/f"} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("the report prints %q:\n%s", leak, out.String())
		}
	}
	for _, want := range []string{"232 (2)", "docs/work 230, memory/mem 1", "room: ", "1 at 10"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
}

func TestClassifyUnmatchedOnlyWhenTheLegsWereReadWhole(t *testing.T) {
	base := facts{indexed: true, inScope: true, depth: 50}
	whole := base
	whole.lexAll, whole.vecAll = true, true
	half := whole
	half.vecAll = false
	for name, c := range map[string]struct {
		f    facts
		want string
	}{"whole": {whole, Unmatched}, "cut": {base, DeepBoth}, "vector cut": {half, DeepBoth}} {
		if got := classify(c.f); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
