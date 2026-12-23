package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A dry run counts what it would send and needs no token or brain.
func TestBackfillDryRun(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	p := filepath.Join(root, "-Users-alice-code-demo-app", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"s-1","cwd":"/Users/alice/code/demo-app","timestamp":"2026-12-01T10:00:00Z"}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := backfillCmd(context.Background(), t.TempDir(), []string{"--root", root, "--dry-run", "--brain", "http://127.0.0.1:1"}, &out)
	if err != nil || !strings.Contains(out.String(), "sessions=1 runs=1 off=0 captured=0 unreadable=0 events=2 ") ||
		!strings.Contains(out.String(), "dry_run=true") {
		t.Errorf("%q %v", out.String(), err)
	}
	if err := backfillCmd(context.Background(), t.TempDir(), []string{"extra"}, &out); err == nil {
		t.Error("a positional argument must fail")
	}
}

// --items asks the brain which runs lack an item, so its dry run needs the
// read token; it needs no edge token and only reads.
func TestBackfillItemsDryRunOnlyReads(t *testing.T) {
	root, home := filepath.Join(t.TempDir(), "projects"), t.TempDir()
	p := filepath.Join(root, "p", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"cwd":"/Users/alice/demo-app","timestamp":"2026-12-01T10:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`[{"id":"s-1","item":"DEMO-1"}]`))
	}))
	defer srv.Close()
	args := []string{"--root", root, "--items", "--dry-run", "--brain", srv.URL, "--read-token-file", filepath.Join(home, "read")}
	var out bytes.Buffer
	if err := backfillCmd(context.Background(), home, args, &out); err == nil || !strings.Contains(err.Error(), "read token") || len(calls) != 0 {
		t.Fatalf("without a read token: %v, calls %v", err, calls)
	}
	if err := os.WriteFile(filepath.Join(home, "read"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := backfillCmd(context.Background(), home, args, &out)
	if want := "sessions=1 runs=1 description=0 worktree=0 none=0 orchestrator=0 labelled=1 unlinked=0 unknown=0 off=0 unreadable=0 sent=0 "; err != nil ||
		!strings.HasPrefix(out.String(), want) || strings.Join(calls, ",") != "GET /v1/runs" {
		t.Errorf("%q, %v, calls %v", out.String(), err, calls)
	}
}
