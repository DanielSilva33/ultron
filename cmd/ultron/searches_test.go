package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func TestSearchesVerb(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	var seen []string
	groups := `{"groups":[{"project":"demo-app","query":"where is it?","searches":3,"missed":2,"last":"2026-12-22T09:00:00Z","opened":["a.md#x"]},` +
		`{"project":"demo-app","query":"aws-key","flagged":true,"searches":1,"missed":1,"last":"2026-12-22T08:00:00Z","opened":[]},` +
		`{"project":"demo-app","query":"senha gato123","searches":1,"missed":1,"last":"2026-12-22T07:00:00Z","opened":[]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+strings.TrimPrefix(bearerOf(r), "Bearer "))
		body := map[string]string{
			api.SearchLogPath: `{"searches":[{"at":"2026-12-22T09:00:00Z","project":"demo-app","caller":"agent","query":"key\u001b[2J rotation","k":5,"latency_ms":12.4,` +
				`"results":[{"id":"a","class":"doc"},{"id":"b","class":"doc"}],"opened":[{"id":"b","rank":2},{"id":"z","rank":0}],"state":"opened"}]}`,
			api.SearchLogGroupsPath:  groups,
			api.SearchLogSummaryPath: `{"searches":5,"opened":3,"missed":1,"waiting":1,"opened_share":0.75,"median_rank":1.5,"top_missed":[],"dropped":2}`,
			api.SearchLogPurgePath:   `{"searches":4,"gets":2}`,
		}[r.URL.Path]
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	run := func(home string, args ...string) (string, error) {
		seen = nil
		var out bytes.Buffer
		err := searchesCmd(home, append([]string{"--brain", srv.URL}, args...), now, &out)
		return out.String(), err
	}
	const since = "since=2026-12-15T12%3A00%3A00Z"
	for _, c := range []struct {
		args     []string
		req, out string
	}{
		{[]string{"--project", "Demo-App"}, "GET /v1/searches?project=demo-app&" + since + " ult_agent_test", "agent · 2 results · 12 ms · opened #2,unlisted · key"},
		{[]string{"--project", "demo-app", "--misses", "--since", "24h"}, "GET /v1/searches/groups?missed=1&project=demo-app&since=2026-12-21T12%3A00%3A00Z ult_agent_test", "demo-app · [aws-key]"},
		{[]string{"--project", "demo-app", "--summary"}, "GET /v1/searches/summary?project=demo-app&" + since + " ult_agent_test", "searches 5 · opened 75% (3) · median rank 1.5 · missed 1 · waiting 1 · aside 0\nnot logged since the brain started: 2 dropped, 0 failed\n"},
		{nil, "GET /v1/searches?" + since + " ult_operator_test", "demo-app"},
		{[]string{"--purge", "demo-app"}, "POST /v1/searches/purge ult_operator_test", "purged 4 searches and 2 gets of demo-app\n"},
	} {
		out, err := run(home, c.args...)
		if err != nil {
			t.Fatal(c.args, err)
		}
		if len(seen) != 1 || seen[0] != c.req || !strings.Contains(out, c.out) || strings.Contains(out, "\x1b") {
			t.Errorf("%v: %q printed %q\n want %q and %q", c.args, seen, out, c.req, c.out)
		}
	}

	out, err := run(home, "--project", "demo-app", "--export-queries")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(home, "eval", "*.json"))
	if len(files) != 1 || !strings.HasPrefix(out, "1 candidate queries: ") {
		t.Fatalf("wrote %v, printed %q", files, out)
	}
	st, _ := os.Stat(files[0])
	b, _ := os.ReadFile(files[0])
	if st.Mode().Perm() != 0o600 || !strings.Contains(string(b), `"query": "where is it?"`) || !strings.Contains(string(b), `"a.md#x"`) || strings.Contains(string(b), "aws-key") || strings.Contains(string(b), "gato123") {
		t.Errorf("mode %v, draft %s", st.Mode(), b)
	}
	if _, err := eval.LoadFile(files[0]); err == nil {
		t.Error("the draft loads as an eval set: an empty expect would be a leak trap")
	}

	repo := t.TempDir()
	inRepo := filepath.Join(repo, "home")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTokens(t, inRepo)
	if _, err := run(inRepo, "--export-queries"); err == nil || !strings.Contains(err.Error(), "git work tree") {
		t.Errorf("exported into a repo: %v", err)
	}

	// The home is outside the repo, its eval folder a link into it.
	linked := t.TempDir()
	writeTokens(t, linked)
	inside := filepath.Join(repo, "sets")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(linked, "eval")); err != nil {
		t.Fatal(err)
	}
	if _, err := run(linked, "--export-queries"); err == nil || !strings.Contains(err.Error(), "git work tree") {
		t.Errorf("exported into a repo through a linked eval folder: %v", err)
	}
	if es, _ := os.ReadDir(inside); len(es) != 0 {
		t.Errorf("the repo holds %v", es)
	}

	lockOperator(t, home)
	for _, args := range [][]string{nil, {"--project", "demo-app", "--export-queries"}, {"--purge", "demo-app"}, {"--misses", "--summary", "--project", "a"}, {"extra"}, {"--since", "x", "--project", "a"}} {
		if _, err := run(home, args...); err == nil || len(seen) != 0 {
			t.Errorf("%v: %v, reached the brain %q", args, err, seen)
		}
	}
}

// A purge takes the project's queries out of the exported drafts too: no
// retention reaches those files.
func TestPurgeReachesTheDrafts(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"searches":4,"gets":2}`)) }))
	t.Cleanup(srv.Close)
	group := func(project string) api.SearchGroup {
		return api.SearchGroup{Project: project, Query: "query of " + project, Searches: 1}
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	mixed, _, err := exportQueries(home, []api.SearchGroup{group("demo-app"), group("demo-billing"), group(domain.OtherProject)}, now)
	if err != nil {
		t.Fatal(err)
	}
	alone, _, err := exportQueries(home, []api.SearchGroup{group("demo-app")}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(home, "eval", "private.json")
	if err := os.WriteFile(private, []byte(`{"queries":"demo-app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	purge := func(project string) error {
		out.Reset()
		return searchesCmd(home, []string{"--brain", srv.URL, "--purge", project}, now, &out)
	}
	if err := purge("Demo-App"); err != nil || !strings.Contains(out.String(), "and 2 queries from the exported drafts\n") {
		t.Errorf("purge: %v, printed %q", err, out.String())
	}
	b, err := os.ReadFile(mixed)
	if err != nil || strings.Contains(string(b), "query of demo-app") || !strings.Contains(string(b), "query of demo-billing") || !strings.Contains(string(b), "query of _other") {
		t.Errorf("mixed draft (%v): %s", err, b)
	}
	if config.Exists(alone) || !config.Exists(private) {
		t.Errorf("empty draft kept %v, private set kept %v; want false, true", config.Exists(alone), config.Exists(private))
	}
	if err := os.WriteFile(alone, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := purge("demo-billing"); err == nil || !strings.Contains(err.Error(), filepath.Base(alone)) {
		t.Errorf("an unreadable draft: %v, want its name", err)
	}
	if b, _ := os.ReadFile(mixed); strings.Contains(string(b), "query of demo-billing") {
		t.Errorf("the readable draft was skipped: %s", b)
	}
}
