package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestRunsListsStaleRuns(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	seen := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	item, model := "DEMO-1", "opus"
	var query, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, auth = r.URL.RawQuery, bearerOf(r)
		_ = json.NewEncoder(w).Encode([]api.AgentRun{{ID: "agent-1", ProjectSlug: "demo-app", Agent: "backend-dev",
			Status: "killed", Model: &model, Item: &item, StartedAt: seen, LastSeen: seen, ToolDenied: 2}})
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := runsCmd(home, []string{"--brain", srv.URL, "--stale", "--project", "demo-app"}, &out); err != nil {
		t.Fatal(err)
	}
	if query != "project=demo-app&stale=1" || auth != "Bearer ult_agent_test" {
		t.Errorf("query %q auth %q", query, auth)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "RUN") || !strings.Contains(lines[1], "agent-1") ||
		!strings.Contains(lines[1], "killed") || !strings.Contains(lines[1], "DEMO-1") {
		t.Errorf("output:\n%s", out.String())
	}
	if h, r := strings.Fields(lines[0]), strings.Fields(lines[len(lines)-1]); len(h) < 5 || h[4] != "DENIED" || len(r) < 5 || r[4] != "2" {
		t.Errorf("DENIED column:\n%s", out.String())
	}
	if err := runsCmd(home, []string{"--brain", srv.URL, "--live", "--stale"}, &out); err == nil {
		t.Error("--live with --stale accepted")
	}
}

// TE-03a: a main run's latest context crossing prints as a line under the table.
func TestRunsPrintsCtxNotice(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	seen := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]api.AgentRun{
			{ID: "0123456789ab", SessionID: "0123456789ab", ProjectSlug: "demo-app", Agent: "main", Status: "running",
				StartedAt: seen, LastSeen: seen, CtxNotice: &api.CtxNotice{At: seen, CtxTokens: 132_500, Threshold: 120_000}},
			{ID: "agent-1", SessionID: "0123456789ab", ProjectSlug: "demo-app", Agent: "backend-dev", Status: "done", StartedAt: seen, LastSeen: seen}})
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := runsCmd(home, []string{"--brain", srv.URL}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[3], "main 01234567 ctx 133k > 120k: checkpoint + /clear") {
		t.Errorf("output:\n%s", out.String())
	}
}
