package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// brainStub records each request and answers one canned result.
func brainStub(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+bearerOf(r)+" "+strings.TrimSpace(body.String()))
		line := api.SearchResult{ID: "demo-app/runbook.md#rotate", Kind: "doc", Title: "Deploy > Rotate", Snippet: "Rotate the key.",
			Scope: "project:demo-app", Tier: "curated", Source: "0123abc", Date: "2026-12-19", Status: "active"}
		if r.URL.Path == api.SearchGetPath {
			_ = json.NewEncoder(w).Encode(api.GetResponse{SearchResult: api.SearchResult{ID: line.ID, Kind: "doc", Title: line.Title,
				Scope: line.Scope, Tier: "curated", Date: line.Date, Status: "active"}, Body: "Rotate the key.\nThen deploy.", Truncated: true})
			return
		}
		_ = json.NewEncoder(w).Encode(api.SearchResponse{Degraded: api.DegradedNoVector, Scopes: []string{"project:demo-app", "global", "shared:*"},
			Results: []api.SearchResult{line}, Tokens: 40, More: 3})
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestSearchPrintsIndexLines(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	brainBlock(t, home, `{"vector_search": false}`)
	srv, seen := brainStub(t)
	var out bytes.Buffer
	// Flags may sit before, between and after the words of the text.
	args := []string{"--brain", srv.URL, "rotate", "the", "--k", "7", "key", "--project", "demo-app", "--include-stale", "--max-tokens", "900"}
	if err := searchCmd(home, "/nowhere", "search", args, &out); err != nil {
		t.Fatal(err)
	}
	want := `POST /v1/search Bearer ult_agent_test {"text":"rotate the key","project":"demo-app","k":7,"max_tokens":900,"include_stale":true}`
	if len(*seen) != 1 || (*seen)[0] != want {
		t.Errorf("request %q\n   want %q", *seen, want)
	}
	wantOut := "by words (vector search is off) · scopes: project:demo-app, global, shared:*\n" +
		"demo-app/runbook.md#rotate · doc · Deploy > Rotate · Rotate the key. · [curated · 0123abc · 2026-12-19 · active]\n" +
		"(3 more: raise --k or --max-tokens)\n"
	if out.String() != wantOut {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), wantOut)
	}
	// Where nobody turned vectors off, an answer without them is a fault.
	for _, block := range []string{`{"vector_search": true}`, `{}`} {
		brainBlock(t, home, block)
		out.Reset()
		if err := searchCmd(home, "/nowhere", "search", args, &out); err != nil || !strings.HasPrefix(out.String(), "degraded: no-vector · scopes") {
			t.Errorf("%s: %v\n%s", block, err, out.String())
		}
	}
	*seen = (*seen)[:1]

	out.Reset()
	if err := searchCmd(home, "/nowhere", "search", []string{"--brain", srv.URL, "--json", "key"}, &out); err != nil {
		t.Fatal(err)
	}
	var res api.SearchResponse
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Degraded != api.DegradedNoVector || len(res.Results) != 1 {
		t.Errorf("--json: %v %s", err, out.String())
	}

	out.Reset()
	if err := searchCmd(home, "/nowhere", "get", []string{"demo-app/runbook.md#rotate", "--brain", srv.URL, "--project", "demo-app"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := (*seen)[2]; got != `POST /v1/search/get Bearer ult_agent_test {"id":"demo-app/runbook.md#rotate","project":"demo-app"}` {
		t.Errorf("get request %q", got)
	}
	if got := out.String(); !strings.HasPrefix(got, "demo-app/runbook.md#rotate · doc · Deploy > Rotate · [curated · 2026-12-19 · active]\n\n  | Rotate the key.\n  | Then deploy.\n") ||
		!strings.HasSuffix(got, "[cut at 8000 characters]\n") {
		t.Errorf("get output:\n%s", got)
	}

	for _, bad := range [][]string{{"search"}, {"search", "--k", "3"}, {"get"}, {"get", "a", "b"}, {"get", "a", "--k", "3"},
		{"search", "x", "--brain", "http://example.com"}} {
		if err := searchCmd(home, "/nowhere", bad[0], bad[1:], &out); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if len(*seen) != 3 {
		t.Errorf("a refused command reached the brain: %q", (*seen)[3:])
	}
}

// The frame is read before what it frames.
func TestSearchPrintsTheHarvestFrame(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	r := api.SearchResult{ID: "mem_1", Kind: "fact", Title: "Port", Snippet: "5441", Tier: "curated", Source: "harvested", Date: "2026-12-19", Status: "active"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == api.SearchGetPath {
			_ = json.NewEncoder(w).Encode(api.GetResponse{SearchResult: r, Frame: api.HarvestFrame, Quote: "a porta é 5441", Body: "The port."})
			return
		}
		_ = json.NewEncoder(w).Encode(api.SearchResponse{Frame: api.HarvestFrame, Scopes: []string{"global"}, Results: []api.SearchResult{r}})
	}))
	defer srv.Close()
	line := "mem_1 · fact · Port · 5441 · [curated · harvested · 2026-12-19 · active]\n"
	for verb, want := range map[string]string{
		"search": "scopes: global\n" + api.HarvestFrame + "\n" + line,
		"get":    api.HarvestFrame + "\n" + line + "quote: \"a porta é 5441\"\n\n  | The port.\n",
	} {
		var out bytes.Buffer
		if err := searchCmd(home, "/nowhere", verb, []string{"mem_1", "--brain", srv.URL}, &out); err != nil || out.String() != want {
			t.Errorf("%s: %v\n%s\nwant\n%s", verb, err, out.String(), want)
		}
	}
}

// Without --project the project is the cwd's, resolved like the hook does;
// outside every root there is none, and an explicit empty flag means none.
func TestSearchTakesTheProjectFromCwd(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	root := edge.ExpandRoots([]string{t.TempDir()})
	root = root[len(root)-1:]
	work := filepath.Join(root[0], "demo-app", "internal")
	upper := filepath.Join(root[0], "DemoShop")
	for _, d := range []string{work, upper} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	u := config.User{Version: 1, Roots: root, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: "standard"}
	b, _ := json.Marshal(u)
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	srv, seen := brainStub(t)
	for i, tc := range []struct {
		cwd  string
		args []string
		want string
	}{
		{work, nil, `"project":"demo-app"`},
		{t.TempDir(), nil, `{"text":"key"}`},
		{work, []string{"--project", "demo-billing"}, `"project":"demo-billing"`},
		{work, []string{"--project", ""}, `{"text":"key"}`},
		{upper, nil, `"project":"demoshop"`},
		{work, []string{"--project", "Demo-Billing"}, `"project":"demo-billing"`},
	} {
		var out bytes.Buffer
		if err := searchCmd(home, tc.cwd, "search", append([]string{"--brain", srv.URL, "key"}, tc.args...), &out); err != nil {
			t.Fatal(err)
		}
		if got := (*seen)[i]; !strings.Contains(got, tc.want) {
			t.Errorf("cwd %d args %v: request %q, want %s", i, tc.args, got, tc.want)
		}
	}
}

// The block stands before the results, apart from them; --no-now asks the
// brain to leave it out and --json carries it as its own field.
func TestSearchPrintsTheNowBlock(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		body = strings.TrimSpace(b.String())
		_ = json.NewEncoder(w).Encode(api.SearchResponse{Scopes: []string{"global"}, Results: []api.SearchResult{}, Now: &api.SearchNow{Frame: api.NowFrame,
			Runs: &api.NowItems{Items: []api.NowItem{{ID: "DEMO-1", State: "review", Title: "Export"}}, Total: 3},
			Note: &api.NowNote{ID: "mem/now.md", Written: "2026-01-02", OldDays: 20, Text: "STATUS: up"}, Tokens: 40}})
	}))
	t.Cleanup(srv.Close)
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := searchCmd(home, "/nowhere", "search", append([]string{"--brain", srv.URL, "--project", "demo-app", "where"}, args...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	want := api.NowFrame + "\nruns: DEMO-1 (review) \"Export\" · 2 more\nnote: mem/now.md, written 2026-01-02, 20 days ago, it may be out of date: \"STATUS: up\"\n\nscopes: global\n"
	if got := run(); got != want {
		t.Errorf("printed\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(body, "no_now") {
		t.Errorf("an older brain refuses a key it does not know: %s", body)
	}
	if got := run("--json"); !strings.Contains(got, `"now":{"frame":`) {
		t.Errorf("json %s", got)
	}
	if run("--no-now"); !strings.Contains(body, `"no_now":true`) {
		t.Errorf("request %s", body)
	}
}

func TestSearchPrintsItemsAfterTheResults(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	line := func(id, kind string) []api.SearchResult {
		return []api.SearchResult{{ID: id, Kind: kind, Title: "T", Snippet: "s", Tier: "curated", Date: "2026-01-19", Status: "done"}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.SearchResponse{Scopes: []string{"global"}, Results: line("a.md", "doc"), Items: line("DEMO-7", "item"), ItemsFrame: api.ItemFrame, More: 3})
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := searchCmd(home, "/nowhere", "search", []string{"--brain", srv.URL, "--project", "demo-app", "x"}, &out); err != nil {
		t.Fatal(err)
	}
	want := "scopes: global\na.md · doc · T · s · [curated · 2026-01-19 · done]\n(3 more: raise --k or --max-tokens)\n" + api.ItemFrame + "\nDEMO-7 · item · \"T\" · s · [curated · 2026-01-19 · done]\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}

// The titles behind the full lines stand under a line of their own; --json
// marks them.
func TestSearchPrintsTheIndexUnderItsLine(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	r := api.SearchResult{ID: "a.md", Kind: "doc", Title: "T", Snippet: "s", Tier: "curated", Date: "2026-01-19", Status: "active"}
	b, c := r, r
	b.ID, b.Snippet, b.Brief, c.ID, c.Snippet, c.Brief = "b.md#x", "", true, "c.md", "", true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.SearchResponse{Scopes: []string{"global"}, Results: []api.SearchResult{r, b, c}, More: 3})
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := searchCmd(home, "/nowhere", "search", []string{"--brain", srv.URL, "x"}, &out); err != nil {
		t.Fatal(err)
	}
	want := "scopes: global\na.md · doc · T · s · [curated · 2026-01-19 · active]\nmore, titles only\nb.md#x · T\nc.md · T\n(3 more: raise --k or --max-tokens)\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	if err := searchCmd(home, "/nowhere", "search", []string{"--brain", srv.URL, "--json", "x"}, &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), `"brief":true`); n != 2 {
		t.Errorf("--json marks %d of 2: %s", n, out.String())
	}
}
