package eval

import (
	"context"
	"encoding/json"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

func fixture(t *testing.T) (*Source, *Corpus) {
	t.Helper()
	src, err := LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	return src, c
}

func TestFixtureIsValidAndCoversEverySubset(t *testing.T) {
	src, c := fixture(t)
	if err := src.Set.Validate(c); err != nil {
		t.Fatal(err)
	}
	if n := len(c.Docs()); n > 20 {
		t.Errorf("fixture corpus has %d docs, cap 20", n)
	}
	if n := len(src.Set.Queries); n > 40 {
		t.Errorf("fixture has %d queries, cap 40", n)
	}
	used := map[string]int{}
	var pairs, traps int
	for _, q := range src.Set.Queries {
		used[q.Subset]++
		if q.Pair != "" {
			pairs++
		}
		if len(q.Expect) == 0 {
			traps++
		}
	}
	for _, s := range src.Set.Subsets {
		if used[s] == 0 {
			t.Errorf("subset %s has no query", s)
		}
	}
	if pairs == 0 || traps == 0 {
		t.Errorf("want PT pairs and scope-leak traps, got %d and %d", pairs, traps)
	}
}

// shuffled ignores the query and the scope: the ranker a gate must reject.
type shuffled struct {
	c   *Corpus
	rng *rand.Rand
}

func (shuffled) Name() string { return "shuffled" }

func (s shuffled) Rank(_ context.Context, _ Request, k int) ([]Hit, error) {
	var out []Hit
	for _, i := range s.rng.Perm(len(s.c.Chunks))[:min(k, len(s.c.Chunks))] {
		out = append(out, Hit{Anchor: s.c.Chunks[i].Anchor, Tokens: s.c.Chunks[i].Tokens, Scope: s.c.Chunks[i].Scope})
	}
	return out, nil
}

// The negative control: the same gate passes grep and fails a shuffled
// ranker on recall, not only on leaks, for every seed.
func TestShuffledRankerFailsFixtureGate(t *testing.T) {
	src, c := fixture(t)
	g, ok := gateFor(src.Set.Gates, "shuffled")
	if !ok || g.RecallAt5Min == nil {
		t.Fatal("fixture gate has no recall_at_5_min for an unnamed leg")
	}
	res, err := Run(context.Background(), src, c, []Entry{{NewGrep(c), RoleLeg}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass() || res.Rankers[0].Summary.ScopeLeaks != 0 {
		t.Fatalf("grep must pass the fixture gate: %+v", res.Rankers[0].Gate)
	}
	for seed := range uint64(20) {
		sh := shuffled{c, rand.New(rand.NewPCG(seed, 1))}
		res, err := Run(context.Background(), src, c, []Entry{{sh, RoleLeg}})
		if err != nil {
			t.Fatal(err)
		}
		rr := res.Rankers[0]
		if res.Pass() || rr.Gate == nil {
			t.Fatalf("seed %d: shuffled ranker passed the gate", seed)
		}
		if rr.Summary.RecallAt5.Value >= *g.RecallAt5Min ||
			!slices.ContainsFunc(rr.Gate.Failures, func(f string) bool { return strings.HasPrefix(f, "recall_at_5 ") }) {
			t.Fatalf("seed %d: shuffled R@5 %.2f did not fail recall: %v", seed, rr.Summary.RecallAt5.Value, rr.Gate.Failures)
		}
	}
}

func TestBaselineIsNeverGated(t *testing.T) {
	src, c := fixture(t)
	sh := shuffled{c, rand.New(rand.NewPCG(1, 1))}
	res, err := Run(context.Background(), src, c, []Entry{{sh, RoleBaseline}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rankers[0].Gate != nil || !res.Pass() {
		t.Fatalf("baseline was gated: %+v", res.Rankers[0].Gate)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]struct {
		edit func(s *Set)
		want string
	}{
		"duplicate id":      {func(s *Set) { s.Queries[1].ID = s.Queries[0].ID }, "is not unique"},
		"unknown subset":    {func(s *Set) { s.Queries[0].Subset = "nope" }, "is not in subsets"},
		"bad lang":          {func(s *Set) { s.Queries[0].Lang = "pt-BR" }, "lang"},
		"bad caller":        {func(s *Set) { s.Queries[0].Caller = "bot" }, "caller"},
		"unknown scope":     {func(s *Set) { s.Queries[0].Scope = []string{"project:other"} }, "declared by no corpus root"},
		"bad scope":         {func(s *Set) { s.Queries[0].Scope = []string{"demo-app"} }, "want project:<slug>"},
		"unresolved anchor": {func(s *Set) { s.Queries[0].Expect = []string{"demo-app/README.md#nope"} }, "resolves to no chunk"},
		"missing doc":       {func(s *Set) { s.Queries[0].MustNot = []string{"demo-app/gone.md"} }, "resolves to no chunk"},
		"no root prefix":    {func(s *Set) { s.Queries[0].Expect = []string{"README.md"} }, "does not start with a corpus root"},
		"expect in mustnot": {func(s *Set) { s.Queries[0].MustNot = s.Queries[0].Expect }, "also in must_not"},
		"pair missing":      {func(s *Set) { s.Queries[0].Pair = "nope" }, "is not a query id"},
		"pair self":         {func(s *Set) { q := &s.Queries[0]; q.Lang, q.Pair = "pt", q.ID }, "points at itself"},
		"pair not english": {func(s *Set) {
			i := slices.IndexFunc(s.Queries, func(q Query) bool { return q.Pair != "" })
			j := slices.IndexFunc(s.Queries, func(q Query) bool { return q.ID == s.Queries[i].Pair })
			s.Queries[j].Lang = "pt"
		}, "English twin"},
		"pair labels differ": {func(s *Set) {
			i := slices.IndexFunc(s.Queries, func(q Query) bool { return q.Pair != "" })
			s.Queries[i].Expect = []string{"demo-app/README.md"}
		}, "expect differs from twin"},
		"mustnot in expect doc": {func(s *Set) {
			q := &s.Queries[0]
			q.Expect, q.MustNot = []string{"demo-app/README.md"}, []string{"demo-app/README.md#nope"}
		}, "overlaps expect"},
		"expect section in mustnot doc": {func(s *Set) {
			q := &s.Queries[0]
			q.Expect, q.MustNot = []string{"demo-app/decisions/DA-12-sessions-postgres.md#decision"}, []string{"demo-app/decisions/DA-12-sessions-postgres.md"}
		}, "overlaps expect"},
		"trap sees all": {func(s *Set) {
			q := &s.Queries[0]
			q.Expect, q.MustNot, q.Scope = nil, nil, []string{"project:demo-app", "project:demo-billing", "shared:demo"}
		}, "nothing to measure"},
		"unknown subset list": {func(s *Set) { s.Subsets = append(s.Subsets, s.Subsets[0]) }, "invalid or repeated"},
		"bad version":         {func(s *Set) { s.Version = 2 }, "version"},
		"bad root scope":      {func(s *Set) { s.Corpus[0].Scope = "team" }, "corpus[0].scope"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src, c := fixture(t)
			tc.edit(src.Set)
			err := src.Set.Validate(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestSectionsOfOneDocMayBeExpectAndMustNot(t *testing.T) {
	src, c := fixture(t)
	q := &src.Set.Queries[0]
	q.Expect = []string{"demo-app/decisions/DA-12-sessions-postgres.md#decision"}
	q.MustNot = []string{"demo-app/decisions/DA-12-sessions-postgres.md#context"}
	if err := src.Set.Validate(c); err != nil && strings.Contains(err.Error(), "overlaps") {
		t.Fatal(err)
	}
}

func TestParseIsStrict(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field": `{"version":1,"name":"x","typo":true}`,
		"trailing data": `{"version":1,"name":"x"} {}`,
	} {
		if _, err := parse([]byte(body), nil); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestMemoryIDsPassSyntaxOnly(t *testing.T) {
	src, c := fixture(t)
	src.Set.Queries[0].Expect = append(src.Set.Queries[0].Expect, "mem_01JFXYZ")
	if err := src.Set.Validate(c); err != nil {
		t.Fatal(err)
	}
	if n := src.Set.MemoryLabels(); n != 1 {
		t.Fatalf("MemoryLabels = %d, want 1", n)
	}
}

// Anchors must be unique per document and match GitHub's.
func TestHeadingAnchorsAreUniqueLikeGitHub(t *testing.T) {
	doc := "pre\n# Foo\n# Foo\n# Foo-1\n## \U0001F680\n## \U0001F680\n#\n"
	var got []string
	for _, sec := range mdchunk.Split(doc) {
		got = append(got, sec.Slug)
	}
	want := []string{"", "foo", "foo-1", "foo-1-1", "", "-1", "-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("slugs %q, want %q", got, want)
	}
	c, err := LoadCorpus([]Root{{Name: "r", Root: "x", Scope: "global"}},
		func(string) (fs.FS, error) { return fstest.MapFS{"d.md": {Data: []byte(doc)}}, nil })
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ch := range c.Chunks {
		if seen[ch.Anchor] {
			t.Errorf("anchor %q twice", ch.Anchor)
		}
		seen[ch.Anchor] = true
	}
	if len(c.Chunks) != len(want) {
		t.Fatalf("%d chunks, want %d", len(c.Chunks), len(want))
	}
}

func TestLoadCorpusSkipsAndScopes(t *testing.T) {
	fsys := fstest.MapFS{
		"a.md":                    {Data: []byte("# A\nx\n")},
		"notes.txt":               {Data: []byte("# not markdown\n")},
		".git/x.md":               {Data: []byte("# hidden\n")},
		"node_modules/pkg/r.md":   {Data: []byte("# vendored\n")},
		"docs/b.MD":               {Data: []byte("pre\n## B\ny\n")},
		"docs/big.md":             {Data: make([]byte, maxDocBytes+1)},
		"other/c.md":              {Data: []byte("# C\n")},
		"other/.hidden/inside.md": {Data: []byte("# H\n")},
	}
	c, err := LoadCorpus([]Root{{Name: "r", Root: "x", Scope: "global", Paths: []string{"a.md", "docs", "a.md"}}},
		func(string) (fs.FS, error) { return fsys, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.Docs(), []string{"r/a.md", "r/docs/b.MD"}; !slices.Equal(got, want) {
		t.Fatalf("docs %q, want %q", got, want)
	}
	for _, l := range []string{"r/a.md#a", "r/docs/b.MD", "r/docs/b.MD#b"} {
		if !c.Resolves(l) {
			t.Errorf("%s does not resolve", l)
		}
	}
	if ch, _ := c.Chunk("r/a.md#a"); ch.Scope != "global" || ch.Tokens != EstimateTokens("# A\nx") {
		t.Errorf("chunk %+v", ch)
	}
	if _, err := LoadCorpus([]Root{{Name: "r", Root: "x", Scope: "global", Paths: []string{"other/.hidden"}}},
		func(string) (fs.FS, error) { return fsys, nil }); err != nil {
		t.Errorf("an explicitly named dot folder is walked: %v", err)
	}
}

func TestTerms(t *testing.T) {
	got := Terms("Where is DA-12 and the runbooks/deploy.md, where are sessions? posso usar o stash")
	want := []string{"da-12", "runbooks/deploy.md", "sessions", "stash"}
	if !slices.Equal(got, want) {
		t.Fatalf("Terms = %q, want %q", got, want)
	}
}

func TestGrepHonoursScopeAndCountsCalls(t *testing.T) {
	src, c := fixture(t)
	g := NewGrep(c)
	byID := map[string]Query{}
	for _, q := range src.Set.Queries {
		byID[q.ID] = q
	}
	for _, q := range src.Set.Queries {
		hits, _ := g.Rank(context.Background(), q.Request(), Deep)
		for _, h := range hits {
			if ch, _ := c.Chunk(h.Anchor); !slices.Contains(q.Scope, ch.Scope) {
				t.Fatalf("%s: out-of-scope hit %s", q.ID, h.Anchor)
			}
		}
	}
	if n := g.CallsToAnswer(byID["id-da-15"]); n != 1 {
		t.Errorf("DA-15 answered after %d calls, want 1", n)
	}
	if n := g.CallsToAnswer(byID["para-money-type"]); n != 0 {
		t.Errorf("a paraphrase with no overlap answered after %d calls, want 0", n)
	}
	if n := g.CallsToAnswer(byID["cross-leak-refund"]); n != 0 {
		t.Errorf("an unlabeled trap got calls %d", n)
	}
}

func TestScoreCountsLeaksStaleAndRank(t *testing.T) {
	_, c := fixture(t)
	q := Query{ID: "q", Scope: []string{"project:demo-app"},
		Expect:  []string{"demo-app/decisions/DA-12-sessions-postgres.md"},
		MustNot: []string{"demo-app/decisions/DA-07-sessions-mysql.md"}}
	hits := []Hit{
		{Anchor: "demo-app/decisions/DA-07-sessions-mysql.md#decision"},
		{Anchor: "shared/lessons/git.md#keep-the-author-line-clean"},
		{Anchor: "demo-app/unknown.md#x"},
		{Anchor: "demo-app/decisions/DA-12-sessions-postgres.md#decision"},
	}
	qr := score(c, q, hits)
	if qr.Rank != 4 || !qr.Hit5 || qr.RR != 0.25 || qr.Leaks != 2 || qr.Stale == nil || !*qr.Stale {
		t.Fatalf("score = %+v", qr)
	}
}

func TestScoreTakesTokensFromTheLegAndPlacesMemoryHits(t *testing.T) {
	_, c := fixture(t)
	q := Query{ID: "q", Scope: []string{"project:demo-app"}, Expect: []string{"mem_01A"}}
	hits := []Hit{
		{Anchor: "mem_01A", Tokens: 100, Scope: "project:demo-app"},
		{Anchor: "mem_01B", Tokens: 50, Scope: "project:demo-billing"},
		{Anchor: "mem_01C", Tokens: 7},
		{Anchor: "demo-app/unknown.md#x", Tokens: 3, Scope: "project:demo-app"},
		{Anchor: "demo-app/README.md", Tokens: 1},
	}
	qr := score(c, q, hits)
	if qr.Tokens != 161 {
		t.Errorf("tokens %d, want the legs' 161", qr.Tokens)
	}
	if qr.Leaks != 4 {
		t.Errorf("leaks %d: an in-scope mem_ hit is no leak, other-scope, unscoped, unplaced and bare-doc hits are", qr.Leaks)
	}
	if qr.Rank != 1 || !qr.Hit5 {
		t.Errorf("a mem_ label matches its hit: %+v", qr)
	}
}

// Found in the answer: the expected hit is one the answer shows, in the five
// or by its title. A leg that marks no answer has no such number.
func TestFoundInTheAnswer(t *testing.T) {
	_, c := fixture(t)
	q := Query{ID: "q", Scope: []string{"project:demo-app"}, Expect: []string{"demo-app/README.md"}}
	at := func(rank, shown int) QueryResult {
		var hits []Hit
		for i := range 12 {
			h := Hit{Anchor: "mem_x", Scope: "project:demo-app"}
			if i == rank-1 {
				h.Anchor = "demo-app/README.md"
			}
			if i < shown {
				h.Answer = 10
			}
			hits = append(hits, h)
		}
		return score(c, q, hits)
	}
	m := summarize([]QueryResult{at(3, 10), at(7, 10), at(7, 6), at(11, 10)})
	if m.RecallAt5.Value != 0.25 || m.InAnswer == nil || m.InAnswer.Value != 0.5 || m.InAnswer.N != 4 || m.AnswerTokensMedian != 100 {
		t.Errorf("R@5 %.2f, in the answer %+v, %v tokens; want 0.25, 0.50 of 4, 100", m.RecallAt5.Value, m.InAnswer, m.AnswerTokensMedian)
	}
	none := summarize([]QueryResult{at(3, 0)})
	if none.InAnswer != nil {
		t.Errorf("a leg without an answer: %+v", none.InAnswer)
	}
	max := 99.0
	if g := (Gate{TokensMedianMax: &max}).check(m, nil); g.Pass || len(g.Failures) != 1 || !strings.HasPrefix(g.Failures[0], "answer_tokens_median ") {
		t.Errorf("the whole answer stands under the token gate too: %+v", g)
	}
	res := &Result{Rankers: []RankerResult{{Name: "a", Role: RoleLeg, Summary: m}, {Name: "b", Role: RoleLeg, Summary: none}}}
	var table, sweep strings.Builder
	Table(&table, res, nil)
	SweepHeader(&sweep)
	SweepRow(&sweep, res.Rankers[0], "f.json")
	for name, out := range map[string]string{"table": table.String(), "sweep": sweep.String()} {
		if !strings.Contains(out, "FOUND IN THE ANSWER") || !strings.Contains(out, "0.50 (100 tok)") {
			t.Errorf("%s:\n%s", name, out)
		}
	}
}

func TestRecallAtTenAndItsGate(t *testing.T) {
	_, c := fixture(t)
	q := Query{ID: "q", Scope: []string{"project:demo-app"}, Expect: []string{"demo-app/README.md"}}
	var hits []Hit
	for range 6 {
		hits = append(hits, Hit{Anchor: "mem_x", Scope: "project:demo-app"})
	}
	hits = append(hits, Hit{Anchor: "demo-app/README.md"})
	qr := score(c, q, hits)
	if qr.Rank != 7 || qr.Hit5 || !qr.Hit10 || !qr.Hit20 {
		t.Fatalf("rank 7 must hit at 10 and 20 only: %+v", qr)
	}
	miss := score(c, q, hits[:6])
	m := summarize([]QueryResult{qr, miss})
	if m.RecallAt5.Value != 0 || m.RecallAt10.Value != 0.5 || m.RecallAt20.Value != 0.5 {
		t.Fatalf("recall %+v", m)
	}
	floor := 0.75
	r := Gate{RecallAt10Min: &floor}.check(m, nil)
	if r.Pass || len(r.Failures) != 1 || !strings.HasPrefix(r.Failures[0], "recall_at_10 ") {
		t.Fatalf("gate %+v", r)
	}
	floor = 0.5
	if !(Gate{RecallAt10Min: &floor}).check(m, nil).Pass {
		t.Fatal("gate at the measured value must pass")
	}
}

// spy records what Rank was told.
type spy struct{ got []Request }

func (*spy) Name() string { return "spy" }
func (s *spy) Rank(_ context.Context, r Request, _ int) ([]Hit, error) {
	s.got = append(s.got, r)
	return nil, nil
}

func TestLegsNeverSeeTheAnswerKey(t *testing.T) {
	src, c := fixture(t)
	sp := &spy{}
	if _, err := Run(context.Background(), src, c, []Entry{{sp, RoleBaseline}}); err != nil {
		t.Fatal(err)
	}
	if len(sp.got) != len(src.Set.Queries) {
		t.Fatalf("%d calls for %d queries", len(sp.got), len(src.Set.Queries))
	}
	for i, q := range src.Set.Queries {
		want := Request{Text: q.Query, Lang: q.Lang, Caller: q.Caller, Scope: q.Scope}
		if !slices.Equal(sp.got[i].Scope, want.Scope) || sp.got[i].Text != want.Text || sp.got[i].Lang != want.Lang || sp.got[i].Caller != want.Caller {
			t.Fatalf("request %d = %+v, want %+v", i, sp.got[i], want)
		}
	}
	var fields []string
	for f := range reflect.TypeFor[Request]().Fields() {
		fields = append(fields, f.Name)
	}
	if want := []string{"Text", "Lang", "Caller", "Scope"}; !slices.Equal(fields, want) {
		t.Fatalf("Request fields %q, want %q: a field added here may leak the key", fields, want)
	}
}

// fast returns at once; the query's labels make score() slow.
type fast struct{}

func (fast) Name() string { return "fast" }
func (fast) Rank(context.Context, Request, int) ([]Hit, error) {
	h := make([]Hit, Deep)
	for i := range h {
		h[i] = Hit{Anchor: "mem_" + strings.Repeat("x", i+1), Scope: "global"}
	}
	return h, nil
}

func TestLatencyExcludesScoring(t *testing.T) {
	_, c := fixture(t)
	labels := make([]string, 300_000)
	for i := range labels {
		labels[i] = "r/doc-" + strings.Repeat("y", 40) + ".md"
	}
	q := Query{ID: "q", Scope: []string{"global"}, Subset: "s", Expect: labels}
	src := &Source{Set: &Set{Name: "t", Subsets: []string{"s"}, Queries: []Query{q}}}
	res, err := Run(context.Background(), src, c, []Entry{{fast{}, RoleBaseline}})
	if err != nil {
		t.Fatal(err)
	}
	if ms := res.Rankers[0].Queries[0].LatencyMS; ms > 5 {
		t.Fatalf("latency %.1f ms includes scoring", ms)
	}
}

func TestWilson(t *testing.T) {
	for _, tc := range []struct {
		k, n   int
		lo, hi float64
	}{
		{51, 60, 0.7389, 0.9191},
		{0, 10, 0, 0.2775},
		{10, 10, 0.7225, 1},
	} {
		w := Wilson(tc.k, tc.n)
		if math.Abs(w.Lo-tc.lo) > 1e-3 || math.Abs(w.Hi-tc.hi) > 1e-3 {
			t.Errorf("Wilson(%d,%d) = [%.4f, %.4f], want [%.4f, %.4f]", tc.k, tc.n, w.Lo, w.Hi, tc.lo, tc.hi)
		}
	}
	if w := Wilson(0, 0); w != (Interval{}) {
		t.Errorf("Wilson(0,0) = %+v", w)
	}
}

func TestSignTestP(t *testing.T) {
	for _, tc := range []struct {
		a, b int
		p    float64
	}{{0, 0, 1}, {5, 0, 0.0625}, {0, 6, 0.03125}, {8, 2, 0.109375}, {3, 3, 1}} {
		if got := SignTestP(tc.a, tc.b); math.Abs(got-tc.p) > 1e-9 {
			t.Errorf("SignTestP(%d,%d) = %v, want %v", tc.a, tc.b, got, tc.p)
		}
	}
}

func rr(hits map[string]bool) RankerResult {
	var r RankerResult
	for id, h := range hits {
		r.Queries = append(r.Queries, QueryResult{ID: id, Labeled: true, Hit5: h})
	}
	return r
}

func TestCompareVerdicts(t *testing.T) {
	a, b := map[string]bool{}, map[string]bool{}
	for i := range 7 {
		id := string(rune('a' + i))
		a[id], b[id] = true, false
	}
	a["same"], b["same"] = true, true
	for _, tc := range []struct {
		a, b RankerResult
		want string
	}{{rr(a), rr(b), "better"}, {rr(b), rr(a), "worse"}, {rr(map[string]bool{"x": true, "y": false}), rr(map[string]bool{"x": false, "y": true}), "noise"}} {
		c, err := Compare(tc.a, tc.b)
		if err != nil || c.Verdict != tc.want {
			t.Errorf("verdict %q (%v), want %q", c.Verdict, err, tc.want)
		}
	}
	if _, err := Compare(rr(map[string]bool{"x": true}), rr(map[string]bool{"y": true})); err == nil {
		t.Error("no common query compared")
	}
}

func TestWriteIsOwnerOnlyAndRoundTrips(t *testing.T) {
	src, c := fixture(t)
	res, err := Run(context.Background(), src, c, []Entry{{NewGrep(c), RoleLeg}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "results")
	p, err := Write(dir, res)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	if p2, err := Write(dir, res); err != nil || p2 == p {
		t.Errorf("a second write of the same run: %s, %v", p2, err)
	}
	back, err := ReadResult(p)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(res)
	b2, _ := json.Marshal(back)
	if string(b1) != string(b2) {
		t.Error("result does not round-trip")
	}
	for _, q := range src.Set.Queries {
		if strings.Count(q.Query, " ") >= 2 && strings.Contains(string(b1), q.Query) { // ids like DA-15 are anchors too
			t.Fatalf("result file holds query text of %s", q.ID)
		}
	}
}

// The search gates: median tokens, p95 latency, and PT trailing its twins.
func TestGateChecksTokensLatencyAndPTDelta(t *testing.T) {
	tok, lat, pt := 600.0, 200.0, -10.0
	g := Gate{TokensMedianMax: &tok, LatencyP95MSMax: &lat, PTDeltaMin: &pt}
	ok := Metrics{TokensMedian: 600, LatencyP95MS: 200}
	if r := g.check(ok, &PairDelta{Pairs: 6, DeltaPoints: -10}); !r.Pass {
		t.Fatalf("at the thresholds: %v", r.Failures)
	}
	if r := g.check(ok, nil); !r.Pass {
		t.Fatalf("a set without pairs has no PT gate: %v", r.Failures)
	}
	r := g.check(Metrics{TokensMedian: 601, LatencyP95MS: 200.1}, &PairDelta{Pairs: 6, DeltaPoints: -16.7})
	if r.Pass || len(r.Failures) != 3 {
		t.Fatalf("want three failures: %v", r.Failures)
	}
	if r := g.check(ok, &PairDelta{Pairs: 6, DeltaPoints: 16.7}); !r.Pass {
		t.Fatalf("PT ahead of its twins is not a failure: %v", r.Failures)
	}
}

// Flips name the labeled queries whose top-5 outcome changed, by id; an
// unlabeled query and one only the other row has are never a flip.
func TestFlipsAreTheLabeledQueriesThatChangedAtFive(t *testing.T) {
	q := func(id string, labeled, hit bool) QueryResult {
		return QueryResult{ID: id, Labeled: labeled, Hit5: hit}
	}
	base := RankerResult{Queries: []QueryResult{q("a", true, true), q("b", true, false), q("c", true, true), q("d", false, false), q("e", true, false)}}
	other := RankerResult{Queries: []QueryResult{q("a", true, false), q("b", true, true), q("c", true, true), q("d", false, true), q("e", true, true), q("new", true, true)}}
	gained, lost := Flips(base, other)
	if !slices.Equal(gained, []string{"b", "e"}) || !slices.Equal(lost, []string{"a"}) {
		t.Fatalf("gained %v lost %v, want [b e] [a]", gained, lost)
	}
	var out strings.Builder
	FlipRow(&out, "idhead=on", gained, lost)
	FlipRow(&out, "same", nil, nil)
	if got := out.String(); !strings.Contains(got, "+2 -1  gained: b,e  lost: a") || !strings.Contains(got, "+0 -0  gained: -  lost: -") {
		t.Fatalf("rows:\n%s", got)
	}
}
