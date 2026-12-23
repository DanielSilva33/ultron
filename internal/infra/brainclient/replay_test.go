package brainclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// RunsSince stops at the page that reaches past since and leaves out what
// started before it.
func TestRunsSinceStopsAtThePageThatReachesPastIt(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	run := func(id string, h int) api.AgentRun {
		return api.AgentRun{ID: id, StartedAt: t0.Add(-time.Duration(h) * time.Hour)}
	}
	pages := map[string][]api.AgentRun{"": {run("a", 1), run("b", 2)}, "p2": {run("c", 3), run("d", 5)}, "p3": {run("e", 6)}}
	next := map[string]string{"": "p2", "p2": "p3"}
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		cur := r.URL.Query().Get("cursor")
		w.Header().Set(api.NextCursorHeader, next[cur])
		_ = json.NewEncoder(w).Encode(pages[cur])
	}))
	defer srv.Close()
	got, err := (&Client{BaseURL: srv.URL}).RunsSince(context.Background(), t0.Add(-4*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ids := ""
	for _, r := range got {
		ids += r.ID
	}
	if ids != "abc" || asked != 2 {
		t.Fatalf("runs %q in %d pages, want abc in 2", ids, asked)
	}
}
