package embedder

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// rerankServer answers as model m-a with fn's results for each request.
func rerankServer(t *testing.T, fn func(q string, docs []string) (int, []map[string]any)) *Reranker {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("request: %v", err)
		}
		if _, ok := in["model"]; ok {
			t.Error("the request names a model: the server would echo it and the model check would prove nothing")
		}
		var q string
		var docs []string
		_ = json.Unmarshal(in["query"], &q)
		_ = json.Unmarshal(in["documents"], &docs)
		status, results := fn(q, docs)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m-a", "results": results})
	}))
	t.Cleanup(srv.Close)
	r, err := NewReranker(srv.URL+"/v1/rerank", "m-a", time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRerankReturnsScoresInPassageOrder(t *testing.T) {
	// llama-server sorts its results by score: the index is the order.
	r := rerankServer(t, func(q string, docs []string) (int, []map[string]any) {
		if q != "which one" || !slices.Equal(docs, []string{"a", "b", "c"}) {
			t.Errorf("got query %q documents %q", q, docs)
		}
		return 200, []map[string]any{{"index": 2, "relevance_score": 3.5}, {"index": 0, "relevance_score": -1.25}, {"index": 1, "relevance_score": -7}}
	})
	got, err := r.Rerank(context.Background(), "which one", []string{"a", "b", "c"})
	if err != nil || !slices.Equal(got, []float64{-1.25, -7, 3.5}) {
		t.Errorf("scores %v, err %v", got, err)
	}
	if got, err := r.Rerank(context.Background(), "q", nil); got != nil || err != nil {
		t.Errorf("no passages: %v, %v", got, err)
	}
}

func TestRerankRefusesAnAnswerItCannotTrust(t *testing.T) {
	for name, results := range map[string][]map[string]any{
		"one score short": {{"index": 0, "relevance_score": 1.0}},
		"an index twice":  {{"index": 0, "relevance_score": 1.0}, {"index": 0, "relevance_score": 2.0}},
		"an index past":   {{"index": 0, "relevance_score": 1.0}, {"index": 2, "relevance_score": 2.0}},
		"no score":        {{"index": 0, "relevance_score": 1.0}, {"index": 1}},
	} {
		r := rerankServer(t, func(string, []string) (int, []map[string]any) { return 200, results })
		if got, err := r.Rerank(context.Background(), "q", []string{"a", "b"}); !errors.Is(err, ErrResponse) {
			t.Errorf("%s: scores %v, err %v, want ErrResponse", name, got, err)
		}
	}
	other := rerankServer(t, func(string, []string) (int, []map[string]any) {
		return 200, []map[string]any{{"index": 0, "relevance_score": 1.0}}
	})
	other.c.model = "m-b"
	if _, err := other.Rerank(context.Background(), "q", []string{"a"}); !errors.Is(err, ErrResponse) || !strings.Contains(err.Error(), `want "m-b"`) {
		t.Errorf("another model answered: err %v", err)
	}
	if _, err := NewReranker("http://rerank.example.com/v1/rerank", "m-a", time.Second, ""); !errors.Is(err, ErrNotInternal) {
		t.Errorf("a public host: err %v, want ErrNotInternal", err)
	}
}

// window is a server with a 1200-token window where "é" is a token and
// any other rune a third of one; a passage scores its own tokens.
func window(t *testing.T, sent *[][]string) *Reranker {
	return rerankServer(t, func(_ string, docs []string) (int, []map[string]any) {
		*sent = append(*sent, docs)
		var out []map[string]any
		for i, d := range docs {
			dense := strings.Count(d, "é")
			n := dense + (len([]rune(d))-dense)/3
			if n > 1200 {
				return 400, nil
			}
			out = append(out, map[string]any{"index": i, "relevance_score": n})
		}
		return 200, out
	})
}

func TestRerankCutsOnlyThePassageThatIsTooLarge(t *testing.T) {
	var sent [][]string
	r := window(t, &sent)
	dense, sparse := strings.Repeat("é", 2000), strings.Repeat("a", 2400)
	list := []string{"short", dense, sparse, strings.Repeat("b", 900), "tiny"}
	got, err := r.Score(context.Background(), "q", list)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(list)
	want[1] = strings.Repeat("é", 1125) // 2000, 1500, 1125
	if !slices.Equal(got.Sent, want) {
		var n []int
		for _, p := range got.Sent {
			n = append(n, len([]rune(p)))
		}
		t.Fatalf("runes sent per passage %v, want 5, 1125, 2400, 900, 4: only the dense one cut", n)
	}
	if !slices.Equal(got.Scores, []float64{1, 1125, 800, 300, 1}) {
		t.Errorf("scores %v, want each passage's own", got.Scores)
	}
	if first := sent[0]; first[0] != sparse || first[1] != dense || first[4] != "tiny" {
		t.Error("the first request is not longest first: a late oversize passage costs the work before it")
	}
	refused := 0
	for _, docs := range sent {
		if slices.ContainsFunc(docs, func(d string) bool { return strings.Count(d, "é") > 1200 }) {
			refused++
		}
	}
	if got.Refused != refused || refused < 3 {
		t.Errorf("refused %d, the server refused %d", got.Refused, refused)
	}
	// The cut is the passage's own: alone it is sent as the same text.
	alone, err := r.Score(context.Background(), "q", []string{dense})
	if err != nil || alone.Sent[0] != got.Sent[1] || alone.Refused != 2 {
		t.Errorf("alone: %d runes sent, %d refused, err %v", len([]rune(alone.Sent[0])), alone.Refused, err)
	}
	// A list that fits is one request.
	sent = nil
	if got, err = r.Score(context.Background(), "q", []string{"a", "b", "c"}); err != nil || got.Refused != 0 || len(sent) != 1 {
		t.Errorf("a list that fits: %d requests, %d refused, err %v", len(sent), got.Refused, err)
	}
}

func TestRerankGivesUp(t *testing.T) {
	tries, status := 0, 503
	r := rerankServer(t, func(string, []string) (int, []map[string]any) { tries++; return status, nil })
	if _, err := r.Rerank(context.Background(), "q", []string{"a", "b"}); err == nil || tries != 1 {
		t.Errorf("a loading server: err %v after %d tries, want one try and an error", err, tries)
	}
	// Refused whatever the cut: 2 passages, then the longest from 100 runes to under 64.
	tries, status = 0, 400
	if _, err := r.Rerank(context.Background(), "q", []string{"a", strings.Repeat("b", 100)}); err == nil || tries != 4 {
		t.Errorf("a server that refuses everything: err %v after %d tries, want 4", err, tries)
	}
}
