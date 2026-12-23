package searchleg

import (
	"context"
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
	"time"

	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// byIndex scores passage i of a call as i and records each call's size.
type byIndex struct {
	calls []int
	down  bool
}

func (c *byIndex) Score(_ context.Context, _ string, passages []string) (embedder.Reranking, error) {
	if c.down {
		return embedder.Reranking{}, errors.New("model down")
	}
	c.calls = append(c.calls, len(passages))
	out := make([]float64, len(passages))
	for i := range out {
		out[i] = float64(i)
	}
	return embedder.Reranking{Scores: out, Sent: passages}, nil
}

func TestGridRerankAxes(t *testing.T) {
	g, err := ParseGrid([]byte(`{"reranker":["none","m-1"],"rerank_n":[30,100]}`))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := g.Configs()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(names(cs), " "), "degraded vector-only live rerank=m-1 rerank=m-1,n=30 rerank=m-1,n=100"; got != want {
		t.Fatalf("configs\n got %s\nwant %s", got, want)
	}
	by := map[string]Config{}
	for _, c := range cs {
		by[c.Name] = c
	}
	if c := by["live"]; c.Reranker != "" || c.Tune.RerankN != search.RerankPool {
		t.Errorf("live has a second stage: %q, n %d", c.Reranker, c.Tune.RerankN)
	}
	if c := by["rerank=m-1"]; c.Reranker != "m-1" || c.Tune.RerankN != search.RerankPool || !c.Vector {
		t.Errorf("rerank=m-1: %q, n %d, vector %v", c.Reranker, c.Tune.RerankN, c.Vector)
	}
	if c := by["rerank=m-1,n=30"]; c.Reranker != "m-1" || c.Tune.RerankN != 30 {
		t.Errorf("n=30 moves under the grid's model: %q, n %d", c.Reranker, c.Tune.RerankN)
	}
	// Crossed, N without a model is the live row, once.
	g, err = ParseGrid([]byte(`{"reranker":["none","m-1"],"rerank_n":[30,50],"cross":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if cs, err = g.Configs(); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(names(cs), " "), "degraded vector-only live rerank=m-1,n=30 rerank=m-1"; got != want {
		t.Fatalf("crossed\n got %s\nwant %s", got, want)
	}
	// The passage cap: alone under the model, crossed with N, never on its own.
	for spec, want := range map[string]string{
		`{"reranker":["m-1"],"rerank_runes":[400,1200]}`:                                "degraded vector-only live rerank=m-1 rerank=m-1,runes=400 rerank=m-1,runes=1200",
		`{"reranker":["none","m-1"],"rerank_n":[10],"rerank_runes":[400],"cross":true}`: "degraded vector-only live rerank=m-1,n=10,runes=400",
	} {
		if g, err = ParseGrid([]byte(spec)); err != nil {
			t.Fatal(err)
		}
		if cs, err = g.Configs(); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(names(cs), " "); got != want {
			t.Errorf("%s\n got %s\nwant %s", spec, got, want)
		}
		if c := cs[len(cs)-1]; !strings.HasSuffix(c.Name, fmt.Sprintf("runes=%d", c.Tune.RerankRunes)) || cs[2].Tune.RerankRunes != 0 {
			t.Errorf("%s: cap %d, live's %d", c.Name, c.Tune.RerankRunes, cs[2].Tune.RerankRunes)
		}
	}
	for _, bad := range []string{`{"rerank_runes":[400]}`, `{"reranker":["m-1"],"rerank_runes":[49]}`, `{"reranker":["m-1"],"rerank_runes":[2001]}`, `{"rerank_n":[30]}`, `{"reranker":["none"],"rerank_n":[30]}`, `{"reranker":["m-1"],"rerank_n":[0]}`,
		`{"reranker":["m-1"],"rerank_n":[201]}`, `{"reranker":["two words"]}`} {
		g, err := ParseGrid([]byte(bad))
		if err == nil {
			_, err = g.Configs()
		}
		if err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

func TestScoreCacheRerunsFreeAndKeepsTheTimeOfAList(t *testing.T) {
	dir, ctx, inner := t.TempDir(), context.Background(), &byIndex{}
	c, err := OpenScoreCache(dir, "m-1", inner)
	if err != nil {
		t.Fatal(err)
	}
	abc := []string{"a", "b", "c"}
	scores, t1, err := c.rerank(ctx, "q", abc)
	if err != nil || !slices.Equal(scores, []float64{0, 1, 2}) || !t1.ok || !slices.Equal(inner.calls, []int{3}) {
		t.Fatalf("cold: scores %v timed %v calls %v err %v", scores, t1.ok, inner.calls, err)
	}
	// The same set in another order: no request, the scores of each passage, the time of the real one.
	scores, t2, err := c.rerank(ctx, "q", []string{"c", "a", "b"})
	if err != nil || !slices.Equal(scores, []float64{2, 0, 1}) || t2 != t1 || len(inner.calls) != 1 {
		t.Fatalf("warm: scores %v %+v/%+v calls %v err %v", scores, t2, t1, inner.calls, err)
	}
	// A list never sent as such has scores and no time.
	if scores, t2, err = c.rerank(ctx, "q", []string{"b", "c"}); err != nil || !slices.Equal(scores, []float64{1, 2}) || t2.ok || len(inner.calls) != 1 {
		t.Fatalf("subset: scores %v timed %v calls %v err %v", scores, t2.ok, inner.calls, err)
	}
	// One new passage sends the whole list, so its time is a real request's.
	if _, t2, err = c.rerank(ctx, "q", []string{"a", "b", "c", "d"}); err != nil || !t2.ok || !slices.Equal(inner.calls, []int{3, 4}) {
		t.Fatalf("one miss: timed %v calls %v err %v", t2.ok, inner.calls, err)
	}
	// Another query shares nothing.
	if _, _, err = c.rerank(ctx, "other", abc); err != nil || !slices.Equal(inner.calls, []int{3, 4, 3}) {
		t.Fatalf("another query: calls %v err %v", inner.calls, err)
	}
	if c.Calls != 3 || c.Misses != 3+1+3 || c.Hits != 3+2+3 {
		t.Errorf("counters: %d calls, %d misses, %d hits", c.Calls, c.Misses, c.Hits)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "rerank-m-1.json"))
	if err != nil {
		t.Fatalf("no cache file after Save: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("cache file mode %v", st.Mode().Perm())
	}
	// A new run: the model is down and nothing is asked of it.
	again, err := OpenScoreCache(dir, "m-1", &byIndex{down: true})
	if err != nil {
		t.Fatal(err)
	}
	if scores, t3, err := again.rerank(ctx, "q", abc); err != nil || !slices.Equal(scores, []float64{0, 1, 2}) || t3 != t1 {
		t.Fatalf("reopened: scores %v %+v/%+v err %v", scores, t3, t1, err)
	}
	if _, _, err := again.rerank(ctx, "q", []string{"new"}); err == nil {
		t.Fatal("a miss with the model down was answered")
	}
	// Scores of one model never answer for another.
	if err := os.Rename(filepath.Join(dir, "rerank-m-1.json"), filepath.Join(dir, "rerank-m-2.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenScoreCache(dir, "m-2", inner); err == nil || !strings.Contains(err.Error(), `is for model "m-1"`) {
		t.Fatalf("another model's file: err %v", err)
	}
}

// The bug this pins: a grid's N=20 list held one passage past the model's
// window at rank 15, every passage was cut for it, and the cut scores were
// stored for the uncut texts: the N=10 row ranked otherwise on a rerun.
func TestAnOversizePassageLeavesTheScoresOfTheOthers(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var in struct{ Documents []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		results := []map[string]any{}
		for i, d := range in.Documents {
			if strings.Count(d, "x") > 500 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// The request's size is in the score, as a batch's rounding is.
			results = append(results, map[string]any{"index": i, "relevance_score": float64(len(d)) + float64(len(in.Documents))/1000})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m-1", "results": results})
	}))
	defer srv.Close()
	inner, err := embedder.NewReranker(srv.URL+"/v1/rerank", "m-1", time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	dir, ctx := t.TempDir(), context.Background()
	c, err := OpenScoreCache(dir, "m-1", inner)
	if err != nil {
		t.Fatal(err)
	}
	ten := []string{strings.Repeat("a", 1200), strings.Repeat("b", 1100)}
	twenty := append(slices.Clone(ten), strings.Repeat("x", 1000))
	before, _, err := c.rerank(ctx, "q", ten)
	if err != nil || !slices.Equal(before, []float64{1200.002, 1100.002}) {
		t.Fatalf("N=10: scores %v, err %v", before, err)
	}
	wide, t20, err := c.rerank(ctx, "q", twenty)
	if err != nil || !slices.Equal(wide[:2], before) || wide[2] != 421.001 {
		t.Fatalf("N=20: scores %v err %v, want the first two as they were and the third scored on 421 runes", wide, err)
	}
	if !t20.ok || t20.refused < 3 {
		t.Errorf("N=20: %+v, want the refused requests counted", t20)
	}
	sent := requests
	after, _, err := c.rerank(ctx, "q", ten)
	if err != nil || !slices.Equal(after, before) {
		t.Errorf("N=10 again: scores %v, first run %v, err %v", after, before, err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenScoreCache(dir, "m-1", inner)
	if err != nil {
		t.Fatal(err)
	}
	l := &Leg{rr: &legReranker{c: again}}
	got, err := l.rr.Rerank(ctx, "q", twenty)
	if err != nil || !slices.Equal(got, wide) || requests != sent {
		t.Errorf("reopened: scores %v, want %v without a request (%d sent), err %v", got, wide, requests-sent, err)
	}
	if lat, _ := l.RerankLatency(); lat.Timed != 1 || lat.Refused != t20.refused {
		t.Errorf("latency row %+v, want %d refused", lat, t20.refused)
	}
	// The cut text itself is what the score belongs to.
	if s, tm, err := again.rerank(ctx, "q", []string{strings.Repeat("x", 421)}); err != nil || s[0] != wide[2] || tm.ok || requests != sent {
		t.Errorf("the cut text: score %v, %+v, err %v", s, tm, err)
	}
	// A file from before the key was the text sent is refused, not read.
	old := `{"model":"m-1","scores":{},"ms":{}}`
	if err := os.WriteFile(filepath.Join(dir, "rerank-m-1.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenScoreCache(dir, "m-1", inner); err == nil || !strings.Contains(err.Error(), "version 0, want 2") {
		t.Errorf("an old cache file: err %v", err)
	}
}

func TestRerankLatencyIsPerLegAndNearestRank(t *testing.T) {
	c, err := OpenScoreCache(t.TempDir(), "m-1", &byIndex{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := &Leg{rr: &legReranker{c: c}}, &Leg{rr: &legReranker{c: c}}
	ctx := context.Background()
	for _, q := range []string{"q1", "q2"} {
		if _, err := a.rr.Rerank(ctx, q, []string{"x", "y"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.rr.Rerank(ctx, "q1", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if la, _ := a.RerankLatency(); la.Timed != 2 || la.Untimed != 0 {
		t.Errorf("leg a: %+v, want 2 timed", la)
	}
	if lb, ok := b.RerankLatency(); !ok || lb.Timed != 0 || lb.Untimed != 1 {
		t.Errorf("leg b: %+v, want 1 untimed", lb)
	}
	if _, ok := (&Leg{}).RerankLatency(); ok {
		t.Error("a leg without a reranker reports a latency")
	}
	l := &Leg{rr: &legReranker{c: c}}
	for i := 20; i >= 1; i-- {
		l.rr.ms = append(l.rr.ms, float64(i))
	}
	if lat, _ := l.RerankLatency(); lat.P50 != 10 || lat.P95 != 19 || lat.Max != 20 {
		t.Errorf("1..20 ms: %+v, want p50 10, p95 19, max 20", lat)
	}
}

func TestFakeRerankerPrefersThePassageWithTheQueryWords(t *testing.T) {
	r, err := FakeReranker{}.Score(context.Background(), "webhook rate limit", []string{"bananas are yellow", "The rate limit of a Webhook.", "a limit"})
	got := r.Scores
	if err != nil || !(got[1] > got[2] && got[2] > got[0]) || got[1] != 1 {
		t.Fatalf("scores %v, err %v", got, err)
	}
}

// A sweep row with a reranker ranks in the model's order over N
// candidates, and never scores the first stage under the model's name.
func TestRerankRowRanksInTheModelOrder(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	ctx, inner := context.Background(), &byIndex{}
	ix, err := NewIndex(ctx, c, &Embedder{Model: FakeModel, E: Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, err := ix.Ranker(ctx, Config{Name: "x", Vector: true, Reranker: "rev-1"}); !errors.Is(err, ErrNoReranker) {
		t.Fatalf("a model the run does not have: err %v", err)
	}
	if ix.Reranker, err = NewReranker(t.TempDir(), "rev-1", inner); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Ranker(ctx, Config{Name: "x", Vector: true, Reranker: "rev-2"}); !errors.Is(err, ErrNoReranker) {
		t.Fatalf("another model id: err %v", err)
	}
	first, err := ix.Ranker(ctx, Config{Name: "live", Vector: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := ix.Ranker(ctx, Config{Name: "rerank", Vector: true, Reranker: "rev-1", Tune: search.Tuning{RerankN: 3}})
	if err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, q := range src.Set.Queries {
		a, err := first.Rank(ctx, q.Request(), 5)
		if err != nil {
			t.Fatal(err)
		}
		b, err := second.Rank(ctx, q.Request(), 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(a) > 0 && len(b) > 0 && a[0].Anchor != b[0].Anchor {
			moved++
		}
	}
	// byIndex scores the last of the three highest: the first place moves.
	if n := len(src.Set.Queries); moved < n/2 || len(inner.calls) != n || slices.Max(inner.calls) != 3 {
		t.Errorf("%d of %d first places moved, calls %v: want most moved and 3 candidates per query", moved, n, inner.calls)
	}
	if lat, ok := second.RerankLatency(); !ok || lat.Timed != len(src.Set.Queries) {
		t.Errorf("latency %+v, want one timed call per query", lat)
	}
	if _, ok := first.RerankLatency(); ok {
		t.Error("the first-stage row reports a rerank latency")
	}
	down, err := NewReranker(t.TempDir(), "rev-1", &byIndex{down: true})
	if err != nil {
		t.Fatal(err)
	}
	ix.Reranker = down
	failed, err := ix.Ranker(ctx, Config{Name: "rerank", Vector: true, Reranker: "rev-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failed.Rank(ctx, src.Set.Queries[0].Request(), 5); err == nil || !strings.Contains(err.Error(), "reranker") {
		t.Fatalf("a failed reranker was scored: err %v", err)
	}
}
