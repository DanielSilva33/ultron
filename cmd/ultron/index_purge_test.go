package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// --purge empties a root that left the config and one that index.deny
// excludes after it was indexed, and refuses a root that is still enabled.
// The brain decides by the roots file the same command wrote.
func TestIndexPurge(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	home := indexHome(t)
	svc := docs.Service{Store: postgres.Docs{Pool: db.Pool(t, "ultron_app")}, Live: &config.IndexScopes{Path: config.IndexRootsPath(home)}}
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var res any
		var err error
		if r.URL.Path == api.DocRootPath {
			var q api.DocRootRequest
			_ = json.NewDecoder(r.Body).Decode(&q)
			res, err = svc.Root(ctx, q)
		} else {
			var q api.DocRequest
			_ = json.NewDecoder(r.Body).Decode(&q)
			res, err = svc.Upsert(ctx, q)
		}
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			res = map[string]string{"error": err.Error()}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()
	code, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"keep/a.md", "old/a.md", "old/b.md", "acme/a.md"} {
		p := filepath.Join(code, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# "+f+"\nwalrus\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tok := filepath.Join(t.TempDir(), "edge")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(deny string, names []string, args ...string) (string, error) {
		t.Helper()
		var roots []string
		for _, n := range names {
			roots = append(roots, `{"name":"`+n+`","root":"`+filepath.Join(code, n)+`","scope":"global"}`)
		}
		cfg := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[` + strings.Join(roots, ",") + `],"deny":[` + deny + `]}}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return captureStdout(t, func() error { return indexCmd(append([]string{"--brain", srv.URL, "--token-file", tok}, args...)) })
	}
	stored := func(root string) (n int) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT count(*) FROM chunk c JOIN doc d ON d.id = c.doc_id WHERE starts_with(d.path, $1)`, root+"/").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if out, err := run("", []string{"keep", "old", "acme"}); err != nil || stored("old") == 0 || stored("acme") == 0 {
		t.Fatalf("first run: %v\n%s", err, out)
	}
	requests = 0
	if _, err := run("", []string{"keep", "old"}, "--purge", "old"); err == nil || !strings.Contains(err.Error(), "still enabled") || requests != 0 {
		t.Errorf("an enabled root: %v after %d requests", err, requests)
	}
	for _, f := range [][]string{{"--dry-run"}, {"--root", "keep"}, {"--accept-deletes", "keep"}} {
		if _, err := run("", []string{"keep"}, append(f, "--purge", "old")...); err == nil || !strings.Contains(err.Error(), "runs alone") {
			t.Errorf("--purge with %v: %v", f, err)
		}
	}
	keep := stored("keep")
	out, err := run("", []string{"keep"}, "--purge", "old")
	if err != nil || !strings.Contains(out, "purged: root=old docs=2\n") || stored("old") != 0 {
		t.Errorf("a root out of the config: %v, %d left\n%s", err, stored("old"), out)
	}
	if out, err = run("", []string{"keep"}, "--purge", "old"); err != nil || !strings.Contains(out, "purged: root=old docs=0\n") {
		t.Errorf("a second purge: %v\n%s", err, out)
	}
	out, err = run(`"acme"`, []string{"keep", "acme"}, "--purge", "acme")
	if err != nil || !strings.Contains(out, "purged: root=acme docs=1\n") || stored("acme") != 0 {
		t.Errorf("a listed root excluded since: %v, %d left\n%s", err, stored("acme"), out)
	}
	if m, err := config.LoadIndexScopes(config.IndexRootsPath(home)); err != nil || len(m) != 1 || m["keep"] == "" {
		t.Errorf("roots file after the purge: %v, %v", m, err)
	}
	if stored("keep") != keep {
		t.Errorf("the other root lost rows: %d, had %d", stored("keep"), keep)
	}
	// The brain has its own check, whatever a client believes.
	if _, err := svc.Root(ctx, api.DocRootRequest{Root: "keep", Purge: true}); !errors.Is(err, docs.ErrRootEnabled) {
		t.Errorf("the brain purged a listed root: %v", err)
	}
}
