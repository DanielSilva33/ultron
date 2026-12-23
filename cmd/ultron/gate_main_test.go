package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

type mainStub struct {
	status api.MainGateStatus
	answer api.MainGateResponse // Outcome is filled from the post
	fail   int                  // the status of every post, 0: it is taken
	posts  []api.MainGateRequest
	query  string
	onRead func()
}

func (s *mainStub) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.MainGatePath || bearerOf(r) != "Bearer "+"ult_edge_test" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			s.query = r.URL.Query().Get("project") + " " + r.URL.Query().Get("sha")
			_ = json.NewEncoder(w).Encode(s.status)
			if s.onRead != nil {
				s.onRead()
			}
			return
		}
		if s.fail != 0 {
			w.WriteHeader(s.fail)
			return
		}
		var req api.MainGateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.posts = append(s.posts, req)
		a := s.answer
		a.Outcome, a.Fresh = req.Outcome, s.status.Outcomes[req.Check] == ""
		_ = json.NewEncoder(w).Encode(a)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// mainHome writes a config whose demo-app has the check "check".
func mainHome(t *testing.T, repo map[string]any, script string) (home, mark string) {
	t.Helper()
	home, mark = t.TempDir(), filepath.Join(t.TempDir(), "ran")
	gate, _ := json.Marshal(map[string]any{"lock": filepath.Join(home, "the.lock"), "lock_wait": "10s",
		"checks": map[string]any{"demo-app": map[string]any{"check": map[string]any{"argv": []string{"/bin/sh", "-c", script}, "env": map[string]string{"MARK": mark}}}},
		"repos":  map[string]any{"demo-app": repo}})
	if err := os.WriteFile(config.ConfigPath(home), []byte(strings.TrimSuffix(goodConfig, "}")+`,"gate":`+string(gate)+"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ULTRON_HOME", home)
	return home, mark
}

func runMainGate(t *testing.T, home, cwd, brain string, args ...string) (int, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out bytes.Buffer
	code, err := gateCmd(ctx, home, cwd, append([]string{"--main", "demo-app", "--brain", brain}, args...), &out, io.Discard)
	return code, out.String(), err
}

// ULT-A1e point 4: `ultron gate --main` runs the check on main's tip, not on
// what the main work tree holds: that one is dirty and on another branch.
func TestGateMainCmd(t *testing.T) {
	known := []string{"check", "gate"}
	for _, c := range []struct {
		name, script string
		status       api.MainGateStatus
		answer       api.MainGateResponse
		args         []string
		code         int
		outcome, has string
		stored       bool // posted again without a run
		errHas       string
	}{
		{name: "green", script: `touch "$MARK"; test ! -e README.md && test ! -e scratch.txt`, code: 0, outcome: "green", has: ": green\n"},
		{name: "red, filed", script: `touch "$MARK"; echo broke; exit 4`, answer: api.MainGateResponse{Count: 1, Item: "DEMO-4", Filed: true}, code: 1, outcome: "red", has: ": red; red at 1 commit(s) of main, filed DEMO-4\n"},
		{name: "red, open", script: `touch "$MARK"; exit 4`, answer: api.MainGateResponse{Count: 3, Item: "DEMO-4", Held: domain.HeldOpen}, code: 1, outcome: "red", has: "red at 3 commit(s) of main, DEMO-4 is open\n"},
		{name: "red, held", script: `touch "$MARK"; exit 4`, answer: api.MainGateResponse{Count: 1, Held: domain.HeldQuota}, code: 1, outcome: "red", has: "no item filed: quota\n"},
		{name: "a commit already red", status: api.MainGateStatus{Checks: known, Outcomes: map[string]string{"check": "red"}}, code: 1, outcome: "red", stored: true, has: ": red (the verdict this commit already had)\n"},
		{name: "a commit already red, filed now", status: api.MainGateStatus{Checks: known, Outcomes: map[string]string{"check": "red"}}, answer: api.MainGateResponse{Count: 2, Item: "DEMO-4", Filed: true}, code: 1, outcome: "red", stored: true, has: "already had); red at 2 commit(s) of main, filed DEMO-4\n"},
		{name: "a commit already green", status: api.MainGateStatus{Checks: known, Outcomes: map[string]string{"check": "green"}}, code: 0, has: ": green (the verdict"},
		{name: "a name the brain refuses", status: api.MainGateStatus{Checks: []string{"gate"}}, code: 3, errHas: `takes no main gate "check"`},
		{name: "a check config lacks", args: []string{"--check", "lint"}, code: 3, errHas: `no check "lint" for project demo-app`},
		{name: "an item beside it", args: []string{"DEMO-1"}, code: 3, errHas: "usage: ultron gate"},
		{name: "a work tree beside it", args: []string{"--worktree", "/tmp"}, code: 3, errHas: "usage: ultron gate"},
	} {
		dir, _ := gateRepo(t)
		tip := gitIn(t, dir, "rev-parse", "main")
		if err := os.WriteFile(filepath.Join(dir, "scratch.txt"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		script := c.script
		if script == "" {
			script = `touch "$MARK"`
		}
		home, mark := mainHome(t, map[string]any{"path": dir}, script)
		stub := &mainStub{status: c.status, answer: c.answer}
		if stub.status.Checks == nil {
			stub.status.Checks = known
		}
		code, out, err := runMainGate(t, home, dir, stub.serve(t), c.args...)
		if code != c.code || (c.errHas == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.errHas) {
			t.Errorf("%s: exit %d, %v; want %d and an error holding %q", c.name, code, err, c.code, c.errHas)
		}
		if c.errHas == "" && (!strings.HasPrefix(out, "gate main demo-app check @"+tip) || !strings.Contains(out, c.has) || stub.query != "demo-app "+tip) {
			t.Errorf("%s: printed %q, asked %q; want main's tip %s and %q", c.name, out, stub.query, tip, c.has)
		}
		if _, err := os.Stat(mark); (err == nil) != (c.outcome != "" && !c.stored) {
			t.Errorf("%s: the check ran = %v", c.name, err == nil)
		}
		if c.outcome == "" {
			if len(stub.posts) != 0 {
				t.Errorf("%s: posted %+v, want nothing", c.name, stub.posts)
			}
			continue
		}
		if len(stub.posts) != 1 || stub.posts[0].SHA != tip || stub.posts[0].Outcome != c.outcome || stub.posts[0].Check != "check" || stub.posts[0].Project != "demo-app" {
			t.Errorf("%s: posted %+v; want one %s at %s", c.name, stub.posts, c.outcome, tip)
		}
	}
}

// Main that moves during the wait for the lock is not the commit asked
// about: nothing runs, and "did not run" is posted for the old one.
func TestGateMainMovesWhileWaiting(t *testing.T) {
	dir, _ := gateRepo(t)
	tip := gitIn(t, dir, "rev-parse", "main")
	home, mark := mainHome(t, map[string]any{"path": dir}, `touch "$MARK"`)
	unlock, err := gaterun.Lock(context.Background(), filepath.Join(home, "the.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	stub := &mainStub{status: api.MainGateStatus{Checks: []string{"gate", "check"}}, onRead: func() {
		gitIn(t, dir, "branch", "-f", "main", "item")
		unlock()
	}}
	code, out, err := runMainGate(t, home, dir, stub.serve(t))
	if code != gateExitNotRun || err != nil || !strings.Contains(out, "not_run: main moved while waiting for the lock") {
		t.Errorf("exit %d, %v, printed %q", code, err, out)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the check ran on a commit main left")
	}
	if len(stub.posts) != 1 || stub.posts[0].SHA != tip || stub.posts[0].Outcome != "not_run" {
		t.Errorf("posted %+v; want not_run at %s", stub.posts, tip)
	}
}

// A verdict the brain did not take is kept and posted at the same commit
// with no second run; one the brain refuses is not kept.
func TestGateMainKeepsAVerdict(t *testing.T) {
	waits := gatePostWaits
	gatePostWaits = nil
	defer func() { gatePostWaits = waits }()
	dir, _ := gateRepo(t)
	home, mark := mainHome(t, map[string]any{"path": dir}, `echo x >> "$MARK"; exit 1`)
	stub := &mainStub{status: api.MainGateStatus{Checks: []string{"check"}}, fail: http.StatusUnprocessableEntity}
	url := stub.serve(t)
	runs := func(want int) {
		t.Helper()
		if b, _ := os.ReadFile(mark); strings.Count(string(b), "x") != want {
			t.Errorf("the check ran %d times, want %d", strings.Count(string(b), "x"), want)
		}
	}
	if code, _, err := runMainGate(t, home, dir, url); code != gateExitError || err == nil || strings.Contains(err.Error(), "it is kept") {
		t.Errorf("a refused post: exit %d, %v; want it not kept", code, err)
	}
	stub.fail = http.StatusBadGateway
	if code, _, err := runMainGate(t, home, dir, url); code != gateExitError || err == nil || !strings.Contains(err.Error(), "it is kept") {
		t.Errorf("a failed post: exit %d, %v; want it kept", code, err)
	}
	runs(2)
	stub.fail = 0
	if code, out, err := runMainGate(t, home, dir, url); code != gateExitRed || err != nil || !strings.Contains(out, "whose post had failed") {
		t.Errorf("the next gate: exit %d, %v, %q; want the kept red", code, err, out)
	}
	runs(2)
	if left, _ := filepath.Glob(filepath.Join(home, "gate", "main.*")); len(stub.posts) != 1 || len(left) != 0 {
		t.Errorf("%d posts, %v left; want one and nothing", len(stub.posts), left)
	}
}
