package brainclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestListRunsQueryAndErrors(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		if r.URL.Query().Get("project") == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_query","message":"project"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode([]api.AgentRun{{ID: "a1", Status: "killed"}})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", Token: "tok"}
	runs, err := c.ListRuns(context.Background(), RunsQuery{Project: "demo-app", Stale: true, Limit: 20})
	if err != nil || len(runs) != 1 || runs[0].Status != "killed" {
		t.Fatalf("runs %+v %v", runs, err)
	}
	if got.URL.Path != api.RunsPath || got.URL.RawQuery != "limit=20&project=demo-app&stale=1" ||
		got.Header.Get("Authorization") != "Bearer tok" || got.Header.Get("X-Ultron-Client") == "" {
		t.Errorf("request %s %s %v", got.URL.Path, got.URL.RawQuery, got.Header)
	}
	if _, err := c.ListRuns(context.Background(), RunsQuery{Live: true}); err != nil || got.URL.RawQuery != "live=1" {
		t.Errorf("live query %q %v", got.URL.RawQuery, err)
	}
	_, err = c.ListRuns(context.Background(), RunsQuery{Project: "bad"})
	if err == nil || !strings.Contains(err.Error(), "invalid_query: project") {
		t.Errorf("error envelope: %v", err)
	}
}

func TestListProjectsSharesTheReadPath(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.ProjectsPath || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("<html>"))
			return
		}
		_ = json.NewEncoder(w).Encode(api.ProjectList{Projects: []api.Project{{Slug: "demo-app"}}})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "tok"}
	ps, err := c.ListProjects(context.Background())
	if err != nil || len(ps) != 1 || ps[0].Slug != "demo-app" {
		t.Fatalf("projects %+v %v", ps, err)
	}
	fail.Store(true)
	if _, err := c.ListProjects(context.Background()); err == nil || err.Error() != "brain: 502 Bad Gateway" {
		t.Errorf("non-envelope error: %v", err)
	}
}

func TestSessionRunsFollowsCursor(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("cursor") == "" {
			w.Header().Set(api.NextCursorHeader, "c2")
			_ = json.NewEncoder(w).Encode([]api.AgentRun{{ID: "a1"}})
			return
		}
		_ = json.NewEncoder(w).Encode([]api.AgentRun{{ID: "s-1"}})
	}))
	defer srv.Close()
	runs, err := (&Client{BaseURL: srv.URL, Token: "tok"}).SessionRuns(context.Background(), "s-1")
	if err != nil || len(runs) != 2 || runs[1].ID != "s-1" {
		t.Fatalf("runs %+v %v", runs, err)
	}
	if len(queries) != 2 || queries[0] != "limit=200&session=s-1" || queries[1] != "cursor=c2&limit=200&session=s-1" {
		t.Errorf("queries %v", queries)
	}
}
