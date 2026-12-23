package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

type fakeSearcher struct{ err error }

func (f fakeSearcher) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{Results: []api.SearchResult{}}, f.err
}
func (f fakeSearcher) Get(context.Context, api.GetRequest) (api.GetResponse, error) {
	return api.GetResponse{}, f.err
}

// searchRouter returns the router, an agent token and the log it writes.
func searchRouter(t *testing.T, svc Searcher) (http.Handler, string, *bytes.Buffer) {
	t.Helper()
	tok, _ := auth.Generate(domain.ClassAgent)
	a, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassAgent: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Search: svc})
	return h, tok, &logs
}

func lastEvent(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	var ev map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ev); err != nil {
		t.Fatalf("log line %q: %v", lines[len(lines)-1], err)
	}
	return ev
}

// ULT-21c: a 500 logs a fixed class, never the error text (a store error
// can quote the query or a row).
func TestSearchErrorLogsAClassNotTheText(t *testing.T) {
	const marker = "SECRET-MARKER-9f3a"
	cases := map[string]struct {
		err  error
		want string
	}{
		"store":    {fmt.Errorf("pq: syntax error near %q", marker), "store"},
		"timeout":  {fmt.Errorf("query %s: %w", marker, context.DeadlineExceeded), "timeout"},
		"canceled": {fmt.Errorf("query %s: %w", marker, context.Canceled), "canceled"},
	}
	for name, c := range cases {
		h, tok, logs := searchRouter(t, fakeSearcher{err: c.err})
		w := do(h, req{method: http.MethodPost, path: api.SearchPath, token: tok, ctype: "application/json", body: `{"text":"x"}`})
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%s: status %d %s", name, w.Code, w.Body)
		}
		if got := lastEvent(t, logs)["search_error"]; got != c.want {
			t.Errorf("%s: search_error %v, want %q", name, got, c.want)
		}
		if strings.Contains(logs.String(), marker) || strings.Contains(w.Body.String(), marker) {
			t.Errorf("%s: the error text leaked: %s", name, logs)
		}
	}
}

// ULT-21c: the route is the inner pattern, not the sub-mux's "/v1/".
func TestWideEventLogsTheInnerRoute(t *testing.T) {
	h, tok, logs := searchRouter(t, fakeSearcher{})
	for path, want := range map[string]string{
		api.SearchPath:    "POST " + api.SearchPath,
		api.SearchGetPath: "POST " + api.SearchGetPath,
		"/v1/whoami":      "GET /v1/whoami",
		"/v1/nothing":     "/v1/",
		"/healthz":        "GET /healthz",
	} {
		method := http.MethodPost
		if strings.HasPrefix(want, "GET") || path == "/v1/nothing" {
			method = http.MethodGet
		}
		do(h, req{method: method, path: path, token: tok, ctype: "application/json", body: `{"text":"x","id":"a"}`})
		if got := lastEvent(t, logs)["route"]; got != want {
			t.Errorf("%s: route %v, want %q", path, got, want)
		}
	}
}
