package searchleg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
)

func TestClassifyPicksTheFirstCodeThatHolds(t *testing.T) {
	// A candidate of neither leg, indexed and in scope: the base every case moves from.
	base := facts{indexed: true, inScope: true, depth: 50}
	with := func(edit func(*facts)) facts {
		f := base
		edit(&f)
		return f
	}
	for _, c := range []struct {
		want string
		f    facts
	}{
		{NotIndexed, with(func(f *facts) { f.indexed, f.inScope = false, false })},
		{OutOfScope, with(func(f *facts) { f.inScope = false })},
		{Superseded, with(func(f *facts) { f.superseded = true })},
		{Capped, with(func(f *facts) { f.lex, f.vec, f.pre, f.prior = 3, 3, 3, 3 })},
		{Prior, with(func(f *facts) { f.lex, f.pre, f.prior, f.post = 1, 2, 51, 51 })},
		{Prior, with(func(f *facts) { f.lex, f.vec, f.pre, f.prior, f.post = 1, 1, 2, 8, 8 })},
		{Outranked, with(func(f *facts) { f.vec, f.pre, f.prior, f.post = 10, 10, 10, 10 })},
		{Outranked, with(func(f *facts) { f.lex, f.vec, f.pre, f.prior, f.post = 40, 40, 30, 30, 30 })},
		{DeepMemory, with(func(f *facts) { f.memory, f.mem = true, 51 })},
		{Outranked, with(func(f *facts) { f.memory, f.mem, f.pre, f.prior, f.post = true, 40, 40, 40, 40 })},
		{Split, with(func(f *facts) { f.split, f.lex, f.pre, f.prior, f.post = true, 31, 61, 61, 61 })},
		{DeepLexical, with(func(f *facts) { f.vec, f.pre, f.prior, f.post = 31, 31, 31, 31 })},
		{DeepLexical, with(func(f *facts) { f.lex, f.vec = 51, 50 })},
		{DeepVector, with(func(f *facts) { f.lex, f.vec = 50, 51 })},
		{DeepBoth, with(func(f *facts) { f.lex, f.vec = 51, 51 })},
		{DeepBoth, base},
		{DeepLexical, with(func(f *facts) { f.noVector = true })},
		{Outranked, with(func(f *facts) { f.noVector, f.lex, f.pre, f.prior, f.post = true, 30, 30, 30, 30 })},
		// A capped answer in a split section is the cap's: the order is the contract.
		{Capped, with(func(f *facts) { f.split, f.lex, f.pre, f.prior = true, 3, 3, 3 })},
	} {
		if got := classify(c.f); got != c.want {
			t.Errorf("classify(%+v) = %s, want %s", c.f, got, c.want)
		}
	}
}

// marked maps a word in a text to an axis and a weight; a text's vector is
// the normalised sum, and a text with no marker lies on axis 0. It ranks
// the vector leg by rule, apart from the words the lexical leg reads.
type marked map[string][2]float64

func (m marked) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float64, domain.EmbedDim)
		for word, aw := range m {
			if strings.Contains(strings.ToLower(t), word) {
				v[int(aw[0])] += aw[1]
				if aw[1] < 1 { // a weak marker mostly points away
					v[9]++
				}
			}
		}
		var n float64
		for _, x := range v {
			n += x * x
		}
		if n == 0 {
			v[0], n = 1, 1
		}
		out[i] = make([]float32, len(v))
		for j, x := range v {
			out[i][j] = float32(x / math.Sqrt(n))
		}
	}
	return out, nil
}

// missSet writes a corpus that forces one query into each code: 60 one
// section filler files, and one answer file per code.
func missSet(t *testing.T) (*eval.Source, *eval.Corpus) {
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
	for i := 1; i <= 60; i++ {
		body := fmt.Sprintf("# Filler %02d\nvfill\n", i)
		if i <= 30 {
			body += "vmid gizmo gizmo gizmo quasar nebula quasar nebula\n"
		}
		if i <= 9 {
			body += "vout\n"
		}
		write(fmt.Sprintf("kb/f/%02d.md", i), body)
	}
	long := strings.Repeat("lorem ipsum dolor sit amet ", 40)
	write("kb/both.md", "# Target\nplain words\n")
	write("kb/lex.md", "# Target\nalex words\n")
	write("kb/vec.md", "# Target\nplain words around one gizmo here\n")
	write("kb/cap.md", "# One\nvcap zephyr zephyr zephyr\n\n# Two\nvcap zephyr zephyr\n\n# Target\nvcap zephyr\n")
	write("kb/prior.md", "# Target\nStatus: proposed\n\nblorple\n")
	write("kb/out.md", "# Target\naout words\n")
	write("kb/split.md", "# Target\n"+long+"quasar once.\n\n"+long+"\n\n"+long+"nebula last.\n")
	write("kb/big.md", "# Target\n"+strings.Repeat("lorem ipsum dolor sit amet\n", (api.MaxDocBody+4096)/27)+"\n")
	write("kb/old.md", "# Target\nStatus: superseded\n\nwombat\n")
	write("kb/easy.md", "# Target\nveasy xylophone\n")
	write("other/x.md", "# Target\nplain words\n")
	q := func(id, lang, text, expect string) eval.Query {
		return eval.Query{ID: id, Query: text, Lang: lang, Caller: "agent", Scope: []string{"project:demo-app"},
			Expect: []string{expect}, Subset: "all"}
	}
	set := eval.Set{Version: 1, Name: "misses", Subsets: []string{"all"},
		Corpus: []eval.Root{{Name: "kb", Root: "kb", Scope: "project:demo-app"}, {Name: "other", Root: "other", Scope: "project:demo-billing"}},
		Queries: []eval.Query{
			q("q-both", "en", "qboth sprocket", "kb/both.md#target"),
			q("q-lex", "pt", "qlex sprocket", "kb/lex.md#target"),
			q("q-vec", "en", "qvec gizmo", "kb/vec.md#target"),
			q("q-cap", "en", "qcap zephyr", "kb/cap.md#target"),
			q("q-prior", "en", "qprior blorple", "kb/prior.md#target"),
			q("q-out", "en", "qout DEMO-123", "kb/out.md#target"),
			q("q-split", "en", "qsplit quasar nebula", "kb/split.md#target"),
			q("q-big", "en", "qbig sprocket", "kb/big.md#target"),
			q("q-old", "en", "qold wombat", "kb/old.md#target"),
			q("q-scope", "en", "qscope sprocket", "other/x.md#target"),
			q("q-mem", "en", "qmem sprocket", "mem_01HZZZZZZZZZZZZZZZZZZZZZZZ"),
			q("q-easy", "en", "qeasy xylophone", "kb/easy.md#target"),
		}}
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

var missMarks = marked{
	"vfill": {1, 1}, "qboth": {1, 1}, "qvec": {1, 1}, "qprior": {1, 1}, "qsplit": {1, 1}, "qbig": {1, 1}, "qold": {1, 1},
	"qscope": {1, 1}, "qmem": {1, 1},
	"vmid": {2, 1}, "qlex": {2, 1}, "alex": {2, 0.3},
	"vout": {3, 1}, "qout": {3, 1}, "aout": {3, 0.3},
	"vcap": {4, 1}, "qcap": {4, 1},
	"veasy": {5, 1}, "qeasy": {5, 1},
}

func TestMissesForcesOneQueryIntoEachCode(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, c := missSet(t)
	ctx := context.Background()
	ix, err := NewIndex(ctx, c, &Embedder{Model: "marked-1", E: missMarks})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Skipped != 1 {
		t.Fatalf("skipped %d documents, want the one over the doc route's size", ix.Skipped)
	}
	cfg := Config{Name: "search", Vector: true}
	rep, err := ix.Misses(ctx, src.Set, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"q-both": DeepBoth, "q-lex": DeepLexical, "q-vec": DeepVector, "q-cap": Capped, "q-prior": Prior,
		"q-out": Outranked, "q-split": Split, "q-big": NotIndexed, "q-old": Superseded, "q-scope": OutOfScope, "q-mem": NotIndexed}
	rows := map[string]Miss{}
	for _, m := range rep.Rows {
		rows[m.ID] = m
		if want[m.ID] != m.Code {
			t.Errorf("%s: code %s, want %s (%+v)", m.ID, m.Code, want[m.ID], m.facts)
		}
	}
	if len(rep.Rows) != len(want) || rep.Labeled != 12 || rep.Hit5 != 1 || rep.Hit20 != 2 {
		t.Fatalf("%d rows, %d labeled, hit5 %d, hit20 %d; want 11 rows of 12, 1 and 2", len(rep.Rows), rep.Labeled, rep.Hit5, rep.Hit20)
	}
	// The ranks behind the codes: each is the anchor of its case.
	type ranks struct{ lex, vec, pre, prior, post int }
	for id, w := range map[string]ranks{
		"q-lex":   {0, 31, 31, 31, 31}, // one leg, past the top 20, inside the depth
		"q-vec":   {31, 0, 61, 61, 61},
		"q-cap":   {3, 3, 3, 3, 0},
		"q-prior": {1, 0, 2, 27, 27}, // a proposed section: 0.5 at half strength
		"q-out":   {0, 10, 10, 10, 10},
	} {
		m := rows[id]
		got := ranks{m.lex, m.vec, m.pre, m.prior, m.post}
		if id == "q-vec" || id == "q-prior" { // the vector leg ranks it after the 60 fillers, among the ties
			if m.vec <= 60 {
				t.Errorf("%s: vector rank %d, want over 60", id, m.vec)
			}
			got.vec = 0
		}
		if got != w {
			t.Errorf("%s: ranks %+v, want %+v", id, got, w)
		}
	}
	if m := rows["q-split"]; m.Pieces != 3 || !m.split || m.lex == 0 || m.lex > 50 || top(m.vec, 50) {
		t.Errorf("q-split: %+v, want 3 pieces, a lexical candidate only", m)
	}
	if m := rows["q-both"]; top(m.lex, 50) || top(m.vec, 50) || m.vec == 0 {
		t.Errorf("q-both: %+v, want the vector leg to hold it past the depth and the lexical leg not at all", m.facts)
	}
	if rows["q-lex"].Class != "PT prose" || rows["q-out"].Class != "EN identifier" {
		t.Errorf("classes %q and %q", rows["q-lex"].Class, rows["q-out"].Class)
	}
	sum := map[string]CodeCount{}
	for _, s := range rep.Summary() {
		sum[s.Code] = s
	}
	if s := sum[Capped]; s.Count != 1 || s.Out20 != 1 || s.R20 != 3.0/12 || s.R5 != 2.0/12 {
		t.Errorf("capped summary %+v", s)
	}
	if s := sum[Outranked]; s.Count != 1 || s.Out20 != 0 || s.R20 != 2.0/12 {
		t.Errorf("outranked summary %+v: a miss inside the top 20 cannot lift R@20", s)
	}
	if s := sum[NotIndexed]; s.Count != 2 {
		t.Errorf("not-indexed summary %+v", s)
	}
	// The report agrees with the scored run on what a miss is.
	r, err := ix.Ranker(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := eval.Run(ctx, src, c, []eval.Entry{{Ranker: r, Role: eval.RoleSweep}})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range res.Rankers[0].Queries {
		if _, miss := rows[q.ID]; miss == q.Hit5 {
			t.Errorf("%s: hit5 %v in the run, a miss row: %v", q.ID, q.Hit5, miss)
		}
		if m, ok := rows[q.ID]; ok && top(m.post, eval.Deep) != q.Hit20 {
			t.Errorf("%s: live rank %d, run hit20 %v", q.ID, m.post, q.Hit20)
		}
	}
	// What leaves the machine: no query word, no path, no slug.
	var out bytes.Buffer
	rep.Print(&out)
	for _, text := range []string{"sprocket", "zephyr", "blorple", "DEMO-123", "kb/", ".md", "target", "mem_"} {
		if strings.Contains(out.String(), text) {
			t.Errorf("the report prints %q:\n%s", text, out.String())
		}
	}
	for _, line := range []string{"q-cap    EN prose       3    3    -    3    3      -     1       capped", "capped        1       1           0.17          0.25"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("the report lacks %q:\n%s", line, out.String())
		}
	}
	// A quarantined section is no live answer: a default search leaves it out.
	if tag, err := ix.Pool().Exec(ctx, `UPDATE chunk c SET status = 'quarantined' FROM doc d WHERE d.id = c.doc_id AND d.path = 'kb/easy.md'`); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("%v, %v", tag, err)
	}
	if rep, err = ix.Misses(ctx, src.Set, cfg); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(rep.Rows, func(m Miss) bool { return m.ID == "q-easy" }); i < 0 || rep.Rows[i].Code != Superseded {
		t.Errorf("a quarantined answer: row %d of %+v, want code %s", i, rep.Rows, Superseded)
	}
}

// The pool line and column: counts and positions, and a miss absent from
// the pool is one no reranker over it could fix.
func TestMissReportPrintsThePool(t *testing.T) {
	r := &MissReport{Set: "s", Config: "search", Depth: 50, Labeled: 4, Hit5: 2, Hit20: 3, InPool: 3, PoolP50: 70, PoolMax: 96,
		Rows: []Miss{{ID: "q-in", Class: "EN prose", Code: Outranked, facts: facts{lex: 9, post: 8, pool: 17}},
			{ID: "q-out", Class: "EN prose", Code: DeepBoth}}}
	var out strings.Builder
	r.Print(&out)
	for _, want := range []string{
		"pool: config search: the union of the legs at 50, one entry per section, holds the answer of 3 of 4 labeled (0.75); size p50 70, max 96",
		"outranked  17\n", "deep-both  -\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
}
