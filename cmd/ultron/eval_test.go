package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
	"github.com/DanielSilva33/ultron/internal/eval/searchleg"
)

// The default legs need no server, so this runs without the test DB too.
func TestEvalFixtureGatePasses(t *testing.T) {
	t.Setenv(lexical.EnvURL, "")
	home := t.TempDir()
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "fixture"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "grep gate: pass") {
		t.Fatalf("no gate line:\n%s", out.String())
	}
	files, _ := filepath.Glob(filepath.Join(home, "eval", "results", "fixture-*.json"))
	if len(files) != 1 {
		t.Fatalf("results files %v", files)
	}
}

func TestEvalFixtureLexicalLegPasses(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	home := t.TempDir()
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "fixture", "--leg", "grep", "--leg", "lexical", "--leg", "search"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, l := range []string{"grep gate: pass", "lexical gate: pass", "search gate: pass"} {
		if !strings.Contains(out.String(), l) {
			t.Fatalf("no %q:\n%s", l, out.String())
		}
	}
}

// writePrivate puts a small set under home/eval with an absolute corpus
// root elsewhere, as the private set names its roots.
func writePrivate(t *testing.T, home string, gates string) (root string) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	doc := "# Lessons\n\n## Pin the toolchain\n\nSet GOTOOLCHAIN to auto.\n\n## Quote globs\n\nzsh aborts on an unmatched glob.\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "lessons.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	set := `{"version":1,"name":"private","corpus":[{"name":"p","root":` + jsonString(root) + `,"scope":"project:p","paths":["docs"]}],
"subsets":["lesson","pt"],` + gates + `
"queries":[
 {"id":"l1","query":"which GOTOOLCHAIN value","lang":"en","caller":"agent","scope":["project:p"],"expect":["p/docs/lessons.md#pin-the-toolchain"],"subset":"lesson"},
 {"id":"l2","query":"unmatched glob in zsh","lang":"en","caller":"agent","scope":["project:p"],"expect":["p/docs/lessons.md#quote-globs"],"subset":"lesson"},
 {"id":"p1","query":"qual valor de GOTOOLCHAIN","lang":"pt","caller":"operator","scope":["project:p"],"expect":["p/docs/lessons.md#pin-the-toolchain"],"subset":"pt","pair":"l1"}
]}`
	if err := os.MkdirAll(filepath.Join(home, "eval"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "eval", "private.json"), []byte(set), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestEvalPrivateBaselineWritesIntervalsPerSubset(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	var out strings.Builder
	if err := evalCmd(home, []string{"--validate", "private"}, &out); err != nil || !strings.Contains(out.String(), "ok: set private, 3 queries") {
		t.Fatalf("validate: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := evalCmd(home, []string{"--set", "private", "--baseline", "grep"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "grep (baseline)") || strings.Contains(out.String(), "gate:") {
		t.Fatalf("want an ungated baseline only:\n%s", out.String())
	}
	files, _ := filepath.Glob(filepath.Join(home, "eval", "results", "private-*.json"))
	if len(files) != 1 {
		t.Fatalf("results %v", files)
	}
	r, err := eval.ReadResult(files[0])
	if err != nil {
		t.Fatal(err)
	}
	// The baseline is the only default leg, so it runs once, as baseline.
	if len(r.Rankers) != 1 || r.Rankers[0].Role != eval.RoleBaseline {
		t.Fatalf("rankers %+v", r.Rankers)
	}
	base := r.Rankers[len(r.Rankers)-1]
	for _, s := range []string{"lesson", "pt"} {
		m, ok := base.Subsets[s]
		if !ok || m.RecallAt5.N == 0 || m.RecallAt5.Hi < m.RecallAt5.Lo {
			t.Errorf("subset %s: %+v", s, m.RecallAt5)
		}
	}
	if base.PTPairs == nil || base.PTPairs.Pairs != 1 {
		t.Errorf("pt pairs %+v", base.PTPairs)
	}
	if base.Summary.Calls == nil {
		t.Error("grep baseline has no calls-to-answer")
	}
}

// A private doc over the route's body cap is left out of the lexical
// index; the run says so instead of scoring a silently smaller corpus.
func TestEvalLexicalReportsSkippedDocs(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	home := t.TempDir()
	root := writePrivate(t, home, "")
	big := "# Big\n\n" + strings.Repeat("filler text ", api.MaxDocBody/12+1)
	if err := os.WriteFile(filepath.Join(root, "docs", "big.md"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	// Under MaxDocBody, but over the request cap once each < is escaped.
	html := "# Html\n\n" + strings.Repeat("<", 200<<10)
	if err := os.WriteFile(filepath.Join(root, "docs", "html.md"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "private", "--leg", "lexical"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "lexical: 2 documents too large") {
		t.Fatalf("no skipped line:\n%s", out.String())
	}
}

func TestEvalGateFailureIsAnError(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, `"gates":{"grep":{"mrr_at_10_min":1.01}},`)
	var out strings.Builder
	err := evalCmd(home, []string{"--set", "private", "--leg", "grep"}, &out)
	if err == nil || !strings.Contains(out.String(), "grep gate: FAIL mrr_at_10") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
}

func TestEvalValidateRejectsABrokenSet(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	p := filepath.Join(home, "eval", "private.json")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "#quote-globs", "#gone", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(home, []string{"--validate", p}, &out); err == nil || !strings.Contains(err.Error(), "resolves to no chunk") {
		t.Fatalf("err %v", err)
	}
}

func TestEvalCompareSameRunsIsNoise(t *testing.T) {
	home := t.TempDir()
	var out strings.Builder
	for range 2 {
		if err := evalCmd(home, []string{"--set", "fixture"}, &out); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(home, "eval", "results", "fixture-*.json"))
	if len(files) != 2 {
		t.Fatalf("results %v", files)
	}
	out.Reset()
	if err := evalCmd(home, []string{"--compare", filepath.Base(files[0]), files[1] + "@grep"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "A-only 0, B-only 0, sign test p=1.000: A is noise") {
		t.Fatalf("compare:\n%s", out.String())
	}
	if err := evalCmd(home, []string{"--compare", files[0] + "@nope", files[1]}, &out); err == nil {
		t.Fatal("unknown ranker accepted")
	}
}

func TestEvalUsage(t *testing.T) {
	t.Setenv(searchleg.EnvURL, "")
	t.Setenv(searchleg.EnvModel, "")
	t.Setenv(lexical.EnvURL, "")
	for _, args := range [][]string{nil, {"--compare", "a"}, {"--set", "fixture", "extra"}, {"--set", "fixture", "--leg", "vector"}} {
		if err := evalCmd(t.TempDir(), args, &strings.Builder{}); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

func TestEvalRejectsABaselineThatIsAlsoALeg(t *testing.T) {
	var out strings.Builder
	err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--leg", "grep", "--baseline", "grep"}, &out)
	if err == nil || !strings.Contains(err.Error(), "both --leg and --baseline") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "grep") {
		t.Fatalf("scored before rejecting:\n%s", out.String())
	}
}

func needEvalDB(t *testing.T) {
	t.Helper()
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
}

// tops is each query's top results under one ranker of the newest result file.
func tops(t *testing.T, home, ranker string) map[string]string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(home, "eval", "results", "*.json"))
	if len(files) == 0 {
		t.Fatal("no result file")
	}
	res, err := eval.ReadResult(files[len(files)-1])
	if err != nil {
		t.Fatal(err)
	}
	rr, err := res.Pick(ranker)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, q := range rr.Queries {
		out[q.ID] = strings.Join(q.Top, " ")
	}
	return out
}

// The fixture gate through the real path: stored vectors, KNN and fusion,
// with the degraded answer beside it.
func TestEvalSearchFusesTheVectorLegOfAFakeEmbedder(t *testing.T) {
	needEvalDB(t)
	t.Setenv(searchleg.EnvURL, "")
	t.Setenv(searchleg.EnvModel, "")
	home := t.TempDir()
	var out strings.Builder
	err := evalCmd(home, []string{"--set", "fixture", "--embedder", "fake", "--leg", "search", "--leg", "search-degraded", "--baseline", "vector"}, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, l := range []string{"embedder: model fake-hash-v1", "search gate: pass", "search-degraded gate: pass"} {
		if !strings.Contains(out.String(), l) {
			t.Fatalf("no %q:\n%s", l, out.String())
		}
	}
	fused, degraded, vec := tops(t, home, "search"), tops(t, home, "search-degraded"), tops(t, home, "vector")
	differ, vecAnswers := 0, 0
	for id := range fused {
		if fused[id] != degraded[id] {
			differ++
		}
		if vec[id] != "" {
			vecAnswers++
		}
	}
	if differ == 0 {
		t.Error("search ranks exactly like search-degraded: the vector leg was not fused")
	}
	if vecAnswers != len(fused) {
		t.Errorf("the vector leg answered %d of %d queries", vecAnswers, len(fused))
	}
}

func TestEvalSearchWithoutAnEmbedderIsTheDegradedAnswer(t *testing.T) {
	needEvalDB(t)
	t.Setenv(searchleg.EnvURL, "")
	t.Setenv(searchleg.EnvModel, "")
	home := t.TempDir()
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "fixture", "--leg", "search", "--leg", "search-degraded"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "search: no embedder, scored as degraded: no-vector") {
		t.Fatalf("no degraded note:\n%s", out.String())
	}
	a, b := tops(t, home, "search"), tops(t, home, "search-degraded")
	for id := range a {
		if a[id] != b[id] {
			t.Fatalf("%s: search %q, degraded %q", id, a[id], b[id])
		}
	}
	for _, args := range [][]string{{"--leg", "vector"}, {"--sweep", "default"}} {
		err := evalCmd(home, append([]string{"--set", "fixture"}, args...), &strings.Builder{})
		if err == nil || !strings.Contains(err.Error(), "no embedder") {
			t.Errorf("%v without an embedder: err %v", args, err)
		}
	}
}

// Refused before any index exists, so this needs no database.
func TestEvalEmbedderEndpointIsRefusedUnlessLoopback(t *testing.T) {
	t.Setenv(lexical.EnvURL, "")
	for _, c := range []struct{ url, model, want string }{
		{"http://embed.example.com/v1/embeddings", "m-1", "never leaves"},
		{"http://embedder:8080/v1/embeddings", "m-1", "never leaves"},
		{"https://127.0.0.1:1/v1/embeddings", "m-1", "never leaves"},
		{"http://127.0.0.1:1/v1/embeddings", "", "no embedder"},
		{"", "m-1", "no embedder"},
		{"http://127.0.0.1:1/v1/embeddings", "../m", "not a model id"},
		{"http://127.0.0.1:1/v1/embeddings", searchleg.FakeModel, "not a model id"},
	} {
		t.Setenv(searchleg.EnvURL, c.url)
		t.Setenv(searchleg.EnvModel, c.model)
		err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--leg", "search"}, &strings.Builder{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q %q: err %v, want %q", c.url, c.model, err, c.want)
		}
	}
	err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--embedder", "real", "--leg", "search"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "want fake") {
		t.Errorf("--embedder real: %v", err)
	}
	err = evalCmd(t.TempDir(), []string{"--set", "fixture", "--leg", "hybrid"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Errorf("hybrid: %v", err)
	}
	err = evalCmd(t.TempDir(), []string{"--set", "fixture", "--sweep", "default", "--leg", "search"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Errorf("--sweep with --leg: %v", err)
	}
}

// embedServer answers as model with the hashed-word vectors, and counts
// how often it was sent each text.
func embedServer(t *testing.T, model string, sent map[string]int) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		vs, _ := searchleg.Fake{}.Embed(r.Context(), req.Input)
		var data []map[string]any
		for i, text := range req.Input {
			sent[text]++
			data = append(data, map[string]any{"index": i, "embedding": vs[i]})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "data": data})
	}))
	t.Cleanup(s.Close)
	return s
}

// One grid over the brain's HTTP client: a row and a result file per
// config, each text sent to the server once, and nothing on a second run.
func TestEvalSweepPrintsARowPerConfigAndEmbedsEachTextOnce(t *testing.T) {
	needEvalDB(t)
	sent := map[string]int{}
	s := embedServer(t, "sweep-model-1", sent)
	t.Setenv(searchleg.EnvURL, s.URL+"/v1/embeddings")
	t.Setenv(searchleg.EnvModel, "sweep-model-1")
	home := t.TempDir()
	grid := filepath.Join(t.TempDir(), "grid.json")
	if err := os.WriteFile(grid, []byte(`{"k":[20],"header":["none"],"bm25":[true]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "fixture", "--sweep", grid}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	rows := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 3 && strings.HasSuffix(l, ".json") {
			rows[f[0]] = f[len(f)-1]
		}
	}
	want := []string{"degraded", "vector-only", "live", "k=20", "hdr=none", "bm25=on"}
	if len(rows) != len(want) {
		t.Fatalf("rows %v\n%s", rows, out.String())
	}
	for _, name := range want {
		res, err := eval.ReadResult(filepath.Join(home, "eval", "results", rows[name]))
		if err != nil {
			t.Fatalf("row %s: %v\n%s", name, err, out.String())
		}
		if rr := res.Rankers[0]; rr.Name != name || rr.Gate != nil || rr.Summary.RecallAt5.N != 30 {
			t.Errorf("row %s: file holds ranker %q, gate %v, %d labeled queries", name, rr.Name, rr.Gate, rr.Summary.RecallAt5.N)
		}
	}
	if !strings.Contains(out.String(), "CONFIG") || !strings.Contains(out.String(), "PT R@5 (n)") || !strings.Contains(out.String(), "(6)") {
		t.Errorf("header or PT column missing:\n%s", out.String())
	}
	// 51 pieces under two header variants, plus the queries.
	if len(sent) < 100 {
		t.Fatalf("the server saw %d texts", len(sent))
	}
	for text, n := range sent {
		if n != 1 {
			t.Fatalf("a text was embedded %d times (%d bytes)", n, len(text))
		}
	}
	if fi, err := os.Stat(filepath.Join(home, "eval", "cache", "sweep-model-1.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("cache file: %v %v", fi, err)
	}
	before := len(sent)
	clear(sent)
	out.Reset()
	if err := evalCmd(home, []string{"--set", "fixture", "--sweep", grid}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(sent) != 0 {
		t.Errorf("the second run sent %d of %d texts again", len(sent), before)
	}
	// Result files of a sweep compare like any other.
	out.Reset()
	if err := evalCmd(home, []string{"--compare", rows["live"], rows["degraded"]}, &out); err != nil || !strings.Contains(out.String(), "A live R@5") {
		t.Errorf("compare: %v\n%s", err, out.String())
	}
}

// A server that answers as another model is an error, not a degraded row.
func TestEvalSweepRefusesAnotherModel(t *testing.T) {
	needEvalDB(t)
	s := embedServer(t, "other-model", map[string]int{})
	t.Setenv(searchleg.EnvURL, s.URL+"/v1/embeddings")
	t.Setenv(searchleg.EnvModel, "sweep-model-1")
	err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--sweep", "default"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "unexpected response") {
		t.Fatalf("err %v", err)
	}
}

// A result file written before the vector leg moved into search still compares.
func TestEvalCompareReadsAnOldVectorResult(t *testing.T) {
	home := t.TempDir()
	q := eval.QueryResult{ID: "q1", Labeled: true, Hit5: true}
	old := &eval.Result{Version: 1, Set: "fixture", Rankers: []eval.RankerResult{{Name: "hybrid", Role: eval.RoleLeg, Queries: []eval.QueryResult{q}}}}
	a, err := eval.Write(filepath.Join(home, "eval", "results"), old)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(home, []string{"--compare", filepath.Base(a) + "@hybrid", filepath.Base(a)}, &out); err != nil || !strings.Contains(out.String(), "A hybrid R@5") {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

func TestEvalMissesPrintsCodesAndNoText(t *testing.T) {
	home := t.TempDir()
	var out strings.Builder
	for _, args := range [][]string{
		{"--set", "fixture", "--misses", "--sweep", "default"},
		{"--set", "fixture", "--misses", "--leg", "search"},
		{"--set", "fixture", "--misses", "--baseline", "grep"},
	} {
		if err := evalCmd(home, args, &out); err == nil || !strings.Contains(err.Error(), "usage: ultron eval") {
			t.Fatalf("%v: %v, want the usage", args, err)
		}
	}
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	if err := evalCmd(home, []string{"--set", "fixture", "--misses", "--embedder", "fake"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got := out.String()
	for _, l := range []string{"misses: set fixture, config search: 30 labeled", "QUERY", "R@20-IF-FIXED", "misses by class:"} {
		if !strings.Contains(got, l) {
			t.Fatalf("no %q:\n%s", l, got)
		}
	}
	// An anchor or a results path would carry document names out.
	if strings.Contains(got, ".md") || strings.Contains(got, "results:") {
		t.Fatalf("the misses output names a file:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(home, "eval", "results")); !os.IsNotExist(err) {
		t.Fatalf("--misses wrote a result file (%v)", err)
	}
	out.Reset()
	if err := evalCmd(home, []string{"--set", "fixture", "--misses"}, &out); err != nil || !strings.Contains(out.String(), "no vector leg in this run") {
		t.Fatalf("without an embedder: %v\n%s", err, out.String())
	}
}

// A sweep ends with each config's flips against the live row: the ids a
// config gained and lost at R@5, which a recall on a small set hides.
func TestEvalSweepPrintsFlipsAgainstLive(t *testing.T) {
	needEvalDB(t)
	grid := filepath.Join(t.TempDir(), "grid.json")
	if err := os.WriteFile(grid, []byte(`{"per_doc":[1]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--sweep", grid, "--embedder", "fake"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	_, flips, ok := strings.Cut(out.String(), "flips vs live at R@5")
	if !ok {
		t.Fatalf("no flips block:\n%s", out.String())
	}
	var names []string
	for _, l := range strings.Split(flips, "\n")[1:] {
		if f := strings.Fields(l); len(f) > 3 && strings.HasPrefix(f[1], "+") && strings.HasPrefix(f[2], "-") {
			names = append(names, f[0])
		}
	}
	if !slices.Equal(names, []string{"degraded", "vector-only", "perdoc=1"}) {
		t.Fatalf("flip rows %v, want every config but live\n%s", names, out.String())
	}
}

// --misses opens with the union pool: how many answers the legs hold
// before any fusion, the ceiling of a reranker.
func TestEvalMissesReportsTheUnionPool(t *testing.T) {
	needEvalDB(t)
	var out strings.Builder
	if err := evalCmd(t.TempDir(), []string{"--set", "fixture", "--misses", "--embedder", "fake"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var inPool, labeled, depth, p50, max, hit5, hit20, misses int
	var r5, r20, ratio float64
	for _, l := range strings.Split(out.String(), "\n") {
		fmt.Sscanf(l, "pool: config search: the union of the legs at %d, one entry per section, holds the answer of %d of %d labeled (%f); size p50 %d, max %d",
			&depth, &inPool, &labeled, &ratio, &p50, &max)
		fmt.Sscanf(l, "misses: set fixture, config search: %d labeled, R@5 %f (%d), R@20 %f (%d), %d misses", &labeled, &r5, &hit5, &r20, &hit20, &misses)
	}
	// Every fused result comes from the pool, so the pool holds at least the top 20's answers.
	if depth != 50 || labeled != 30 || inPool < hit20 || inPool > labeled || hit20 == 0 || p50 < 5 || max < p50 || max > 150 {
		t.Fatalf("pool: depth %d, %d of %d in the pool, %d in the top 20, size p50 %d max %d\n%s", depth, inPool, labeled, hit20, p50, max, out.String())
	}
	if !strings.Contains(out.String(), "CODE") || !strings.Contains(out.String(), "  POOL\n") {
		t.Fatalf("no POOL column:\n%s", out.String())
	}
}

// A grid may name a second stage: a row per model and N, the model's time
// per row, and a second run that asks the model nothing.
func TestEvalSweepScoresARerankerAndRerunsFromTheScoreCache(t *testing.T) {
	needEvalDB(t)
	home := t.TempDir()
	grid := filepath.Join(t.TempDir(), "grid.json")
	if err := os.WriteFile(grid, []byte(`{"reranker":["none","`+searchleg.FakeRerankModel+`"],"rerank_n":[30]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--set", "fixture", "--sweep", grid, "--embedder", "fake"}
	var out strings.Builder
	if err := evalCmd(home, args, &out); !errors.Is(err, searchleg.ErrNoReranker) {
		t.Fatalf("a grid with a model and a run without one: err %v\n%s", err, out.String())
	}
	args = append(args, "--reranker", "fake")
	out.Reset()
	if err := evalCmd(home, args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	first := out.String()
	row, rowN := "rerank="+searchleg.FakeRerankModel, "rerank="+searchleg.FakeRerankModel+",n=30"
	for _, want := range []string{"reranker: model " + searchleg.FakeRerankModel + "\n", "\n" + row + " ", "\n" + rowN + " ",
		"rerank latency (the model request per query, ms", "  " + row + ": p50 ", "  " + rowN + ": p50 "} {
		if !strings.Contains(first, want) {
			t.Fatalf("no %q in:\n%s", want, first)
		}
	}
	if strings.Contains(first, "  live: ") || strings.Contains(first, " 0 scored in 0 requests") {
		t.Fatalf("the first-stage row has a rerank latency, or the first run scored nothing:\n%s", first)
	}
	out.Reset()
	if err := evalCmd(home, args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if again := out.String(); !strings.Contains(again, " 0 scored in 0 requests") || !strings.Contains(again, "  "+row+": p50 ") {
		t.Fatalf("the second run asked the model, or lost the times:\n%s", again)
	}
	out.Reset()
	if err := evalCmd(home, []string{"--set", "fixture", "--reranker", "fake"}, &out); err == nil || !strings.Contains(err.Error(), "--reranker needs --sweep") {
		t.Fatalf("--reranker without --sweep: err %v", err)
	}
}
