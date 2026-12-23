package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// `ultron mark` is a no-op: exit 0, no output, no brain, no files, even
// with an unusable ULTRON_HOME.
func TestMarkBinaryIsANoOp(t *testing.T) {
	bin := buildUltron(t)
	home := filepath.Join(t.TempDir(), "home")
	for _, args := range [][]string{{"mark", "step done | next: test"}, {"mark"}, {"mark", "--bogus", "x", "y"}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=http://127.0.0.1:1"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil || stdout.Len()+stderr.Len() > 0 {
			t.Errorf("%v: err=%v out=%q err=%q", args, err, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("mark created ULTRON_HOME: %v", err)
	}
}

func TestCardCmdReadsRunAndPrintsCard(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	lockOperator(t, home)
	seen := time.Now().UTC().Add(-time.Minute)
	host, _ := os.Hostname() // no config.json: the card falls back to it
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, bearerOf(r)
		_ = json.NewEncoder(w).Encode(api.RunDetail{Run: api.AgentRun{ID: "agent-1", ProjectSlug: "demo-app", HostID: host, Agent: "backend-dev",
			Status: "killed", StartedAt: seen, LastSeen: seen}, Events: []api.RunEvent{}})
	}))
	defer srv.Close()
	var out bytes.Buffer
	gone := filepath.Join(t.TempDir(), "gone")
	if err := cardCmd(home, []string{"agent-1", "--brain", srv.URL, "--cwd", gone}, &out); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/runs/agent-1" || auth != "Bearer ult_agent_test" {
		t.Errorf("request %s %q", path, auth)
	}
	if s := out.String(); !strings.Contains(s, "run agent-1 · project demo-app") || !strings.Contains(s, "git: cwd gone") {
		t.Errorf("card:\n%s", s)
	}
	for _, args := range [][]string{{}, {"--brain", srv.URL}, {"agent-1", "extra"}} {
		if err := cardCmd(home, args, &out); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// `card prune` is its own subcommand: --older-than takes a Go duration or
// whole days, and a bad one or a stray argument stops before the brain.
func TestCardPruneFlags(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parseAge(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0d", "-1h", "7", "7dd", "d", "1.5d", "07d"} {
		if _, err := parseAge(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	home := t.TempDir()
	var out bytes.Buffer
	for args, want := range map[string]string{"prune --older-than 1w": "--older-than", "prune extra": "usage: ultron card prune"} {
		if err := cardCmd(home, strings.Fields(args), &out); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", args, err)
		}
	}
}
