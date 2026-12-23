package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=alice", "GIT_AUTHOR_EMAIL=alice@example.com",
		"GIT_COMMITTER_NAME=alice", "GIT_COMMITTER_EMAIL=alice@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gateRepo is a work tree on a branch one commit ahead of main.
func gateRepo(t *testing.T) (dir, head string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir = t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, dir, "checkout", "-q", "-b", "item")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "README.md")
	gitIn(t, dir, "commit", "-q", "-m", "first")
	return dir, gitIn(t, dir, "rev-parse", "HEAD")
}

type gateStub struct {
	status api.GateStatus
	posts  []api.GateRequest
	auth   map[string]bool
	fail   []int // the statuses the next posts get instead of an answer
	failed int
}

func (s *gateStub) serve(t *testing.T) *httptest.Server {
	s.auth = map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.auth[bearerOf(r)] = true
		if r.URL.Path != "/v1/items/DEMO-1/gate" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(s.status)
			return
		}
		var req api.GateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if s.failed < len(s.fail) {
			w.WriteHeader(s.fail[s.failed])
			s.failed++
			return
		}
		s.posts = append(s.posts, req)
		state, moved := cmp.Or(s.status.State, "running"), false
		if state == "running" && req.Outcome == "green" {
			state, moved = "review", true
		}
		_ = json.NewEncoder(w).Encode(api.GateResponse{Outcome: req.Outcome, Fresh: len(s.status.Outcomes) == 0, State: state, Moved: moved})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ULT-A1 a3: `ultron gate` runs the configured argv, with no shell, in the
// clean work tree at its head, and posts green, red or "did not run".
func TestGateCmd(t *testing.T) {
	sh := func(script string) []string { return []string{"/bin/sh", "-c", script} }
	moves := `git -c user.name=alice -c user.email=alice@example.com commit -q --allow-empty -m moved`
	for _, c := range []struct {
		name     string
		argv     []string
		timeout  string
		args     []string
		status   api.GateStatus
		state    string // the item's, "" is running
		dirty    bool
		locked   bool
		code     int
		outcome  string
		exit     int
		ran      bool
		lastTail string
		errHas   string
	}{
		{name: "exit 0", argv: sh(`touch "$MARK"; echo fine`), code: 0, outcome: "green", ran: true, lastTail: "fine"},
		{name: "exit 4", argv: sh(`touch "$MARK"; echo broke; exit 4`), code: 1, outcome: "red", exit: 4, ran: true, lastTail: "broke"},
		{name: "argv is not a shell line", argv: []string{"/bin/echo", `$(touch "$MARK"); touch $MARK`}, code: 0, outcome: "green", lastTail: `$(touch "$MARK"); touch $MARK`},
		{name: "a dirty tree", argv: sh(`touch "$MARK"`), dirty: true, code: 2, outcome: "not_run", lastTail: "gate did not run: the work tree has uncommitted changes"},
		{name: "a held lock", argv: sh(`touch "$MARK"`), locked: true, code: 2, outcome: "not_run", lastTail: "gate did not run: another gate held the lock for 300ms"},
		{name: "a timeout", argv: []string{"/bin/sleep", "30"}, timeout: "300ms", code: 2, outcome: "not_run", lastTail: "gate did not run: timed out after 300ms"},
		{name: "a head that moves", argv: sh(`touch "$MARK"; ` + moves), code: 2, outcome: "not_run", ran: true, lastTail: "gate did not run: the head moved during the run"},
		{name: "a head already green", argv: sh(`touch "$MARK"; exit 1`), status: api.GateStatus{Outcomes: map[string]string{"check": "green"}}, code: 0, outcome: "green"},
		{name: "a head already red", argv: sh(`touch "$MARK"`), status: api.GateStatus{Outcomes: map[string]string{"check": "red"}}, code: 1, outcome: "red", exit: 1},
		{name: "green with no claim", argv: sh(`touch "$MARK"`), state: "ready", code: 0, outcome: "green", ran: true},
		{name: "red with no claim", argv: sh(`touch "$MARK"; exit 4`), state: "blocked", code: 1, outcome: "red", exit: 4, ran: true},
		{name: "green after the review began", argv: sh(`touch "$MARK"`), state: "review", code: 0, outcome: "green", ran: true},
		{name: "a check the item lacks", argv: sh(`touch "$MARK"`), args: []string{"--check", "lint"}, code: 3, errHas: `"lint" is not one of DEMO-1's checks`},
		{name: "a check config lacks", argv: sh(`touch "$MARK"`), status: api.GateStatus{Checks: []string{"smoke"}}, code: 3, errHas: `no check "smoke" for project demo-app`},
		{name: "two checks, none named", argv: sh(`touch "$MARK"`), status: api.GateStatus{Checks: []string{"check", "smoke"}}, code: 3, errHas: "pass --check"},
	} {
		dir, head := gateRepo(t)
		home, mark := t.TempDir(), filepath.Join(t.TempDir(), "ran")
		lock := filepath.Join(home, "the.lock")
		check := map[string]any{"argv": c.argv, "env": map[string]string{"MARK": mark}}
		if c.timeout != "" {
			check["timeout"] = c.timeout
		}
		gate, _ := json.Marshal(map[string]any{"lock": lock, "lock_wait": "300ms", "checks": map[string]any{"demo-app": map[string]any{"check": check}},
			"repos": map[string]any{"demo-app": map[string]any{"path": dir}}})
		cfg := strings.TrimSuffix(goodConfig, "}") + `,"gate":` + string(gate) + "}"
		if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
			t.Fatal(err)
		}
		if c.dirty {
			if err := os.WriteFile(filepath.Join(dir, "scratch.txt"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.locked {
			unlock, err := gaterun.Lock(context.Background(), lock, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
		}
		stub := &gateStub{status: c.status}
		stub.status.Project, stub.status.State = "demo-app", cmp.Or(c.state, "running")
		if stub.status.Checks == nil {
			stub.status.Checks = []string{"check"}
		}
		srv := stub.serve(t)
		t.Setenv("ULTRON_HOME", home)
		t.Setenv("ULTRON_BRAIN_URL", srv.URL)
		var out bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		code, err := gateCmd(ctx, home, dir, append([]string{"DEMO-1"}, c.args...), &out, io.Discard)
		cancel()
		if code != c.code || (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("%s: exit %d, %v; want %d and an error holding %q", c.name, code, err, c.code, c.errHas)
		}
		if _, err := os.Stat(mark); (err == nil) != c.ran {
			t.Errorf("%s: the check ran = %v, want %v", c.name, err == nil, c.ran)
		}
		if len(stub.auth) != 1 || !stub.auth["Bearer ult_edge_test"] {
			t.Errorf("%s: the brain saw %d bearer value(s); want only the edge token's", c.name, len(stub.auth))
		}
		if c.outcome == "" {
			if len(stub.posts) != 0 {
				t.Errorf("%s: posted %d result(s), want none", c.name, len(stub.posts))
			}
			continue
		}
		if len(stub.posts) != 1 {
			t.Errorf("%s: posted %d result(s), want one", c.name, len(stub.posts))
			continue
		}
		p, last := stub.posts[0], ""
		if len(p.Tail) > 0 {
			last = p.Tail[len(p.Tail)-1]
		}
		if p.SHA != head || p.Check != "check" || p.Outcome != c.outcome || p.ExitCode != c.exit || last != c.lastTail {
			t.Errorf("%s: posted %+v at head %.8s; want %s exit %d, last tail line %q", c.name, p, head, c.outcome, c.exit, c.lastTail)
		}
		// H2: every result names the command of the config and its digest.
		if !slices.Equal(p.Argv, c.argv) || len(p.ConfigDigest) != 64 {
			t.Errorf("%s: posted argv %q, digest %q; want %q and 64 hex digits", c.name, p.Argv, p.ConfigDigest, c.argv)
		}
		if want := "gate DEMO-1 check @" + head + ": " + c.outcome; !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: printed %q, want it to start with %q", c.name, out.String(), want)
		}
		// m2: a red says what the next step is, a run's and a kept one's alike.
		if again := strings.Contains(out.String(), "commit again to gate again"); again != (c.outcome == "red") {
			t.Errorf("%s: printed %q; want the next step on a red only", c.name, out.String())
		}
		claim := "; the item is " + c.state + ", not running: claim it, then gate again"
		if strings.Contains(out.String(), "claim it") != (c.state == "ready" || c.state == "blocked") || c.state != "" && c.state != "review" && !strings.Contains(out.String(), claim) {
			t.Errorf("%s: printed %q; want the claim named when the item has none", c.name, out.String())
		}
	}
}

// Ctrl-C stops the check and stores "did not run", never red.
func TestGateCmdInterrupted(t *testing.T) {
	dir, head := gateRepo(t)
	home := t.TempDir()
	cfg := strings.TrimSuffix(goodConfig, "}") + `,"gate":{"checks":{"demo-app":{"check":{"argv":["/bin/sh","-c","trap 'exit 1' TERM; echo up; sleep 30 & wait"]}}},"repos":{"demo-app":{"path":"` + dir + `"}}}}`
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
		t.Fatal(err)
	}
	stub := &gateStub{status: api.GateStatus{Project: "demo-app", State: "running", Checks: []string{"check"}}}
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	go func() {
		// The check is up: interrupt it.
		buf := make([]byte, 2)
		_, _ = io.ReadFull(pr, buf)
		cancel()
		_, _ = io.Copy(io.Discard, pr)
	}()
	start := time.Now()
	code, err := gateCmd(ctx, home, dir, []string{"DEMO-1"}, io.Discard, pw)
	_ = pw.Close()
	if code != 2 || err != nil || len(stub.posts) != 1 {
		t.Fatalf("exit %d, %v, %d post(s); want 2 and one post", code, err, len(stub.posts))
	}
	p := stub.posts[0]
	if p.Outcome != "not_run" || p.ExitCode != 0 || p.SHA != head || p.Tail[len(p.Tail)-1] != "gate did not run: interrupted" {
		t.Errorf("posted %+v", p)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the interrupt took %s", d)
	}
}

// A tree that moves, or gets dirty, while the gate waits for the lock is not
// the tree the caller asked about: nothing runs and nothing is red.
func TestGateCmdTreeChangesWhileWaitingForTheLock(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"a new commit": func(t *testing.T, dir string) { gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "moved") },
		"an untracked file": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "scratch.txt"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		dir, head := gateRepo(t)
		home, mark := t.TempDir(), filepath.Join(t.TempDir(), "ran")
		lock := filepath.Join(home, "the.lock")
		gate, _ := json.Marshal(map[string]any{"lock": lock, "lock_wait": "20s", "checks": map[string]any{"demo-app": map[string]any{
			"check": map[string]any{"argv": []string{"/bin/sh", "-c", `touch "$MARK"`}, "env": map[string]string{"MARK": mark}}}},
			"repos": map[string]any{"demo-app": map[string]any{"path": dir}}})
		cfg := strings.TrimSuffix(goodConfig, "}") + `,"gate":` + string(gate) + "}"
		if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
			t.Fatal(err)
		}
		unlock, err := gaterun.Lock(context.Background(), lock, 0)
		if err != nil {
			t.Fatal(err)
		}
		// The status read comes after the gate read the head: from then on
		// it is on its way to the lock.
		read, posts := make(chan struct{}, 1), make(chan api.GateRequest, 4)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(api.GateStatus{Project: "demo-app", State: "running", Checks: []string{"check"}})
				read <- struct{}{}
				return
			}
			var req api.GateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			posts <- req
			_ = json.NewEncoder(w).Encode(api.GateResponse{Outcome: req.Outcome, Fresh: true, State: "running"})
		}))
		t.Setenv("ULTRON_HOME", home)
		t.Setenv("ULTRON_BRAIN_URL", srv.URL)
		type result struct {
			code int
			err  error
		}
		done := make(chan result, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		go func() {
			code, err := gateCmd(ctx, home, dir, []string{"DEMO-1"}, io.Discard, io.Discard)
			done <- result{code, err}
		}()
		select {
		case <-read:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the gate never read the item's status", name)
		}
		change(t, dir)
		unlock()
		res := <-done
		cancel()
		srv.Close()
		if res.code != gateExitNotRun || res.err != nil {
			t.Errorf("%s: exit %d, %v; want %d", name, res.code, res.err, gateExitNotRun)
		}
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%s: the check ran on a tree that changed", name)
		}
		if len(posts) != 1 {
			t.Fatalf("%s: posted %d result(s), want one", name, len(posts))
		}
		if p := <-posts; p.SHA != head || p.Outcome != "not_run" || len(p.Tail) == 0 || p.Tail[len(p.Tail)-1] != "gate did not run: the work tree changed while waiting for the lock" {
			t.Errorf("%s: posted %+v; want not_run at %.8s for a tree that changed while waiting", name, p, head)
		}
	}
}
