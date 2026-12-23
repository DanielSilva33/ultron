package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// gateHome writes a config whose one check for demo-app, the repository at
// dir, is argv, and the edge token. It returns the home and the folder gates make checkouts in.
func gateHome(t *testing.T, dir string, argv []string, env map[string]string) (home, work string) {
	t.Helper()
	home, work = t.TempDir(), filepath.Join(t.TempDir(), "work")
	gate, _ := json.Marshal(map[string]any{"lock": filepath.Join(home, "the.lock"), "lock_wait": "300ms", "work": work,
		"checks": map[string]any{"demo-app": map[string]any{"check": map[string]any{"argv": argv, "env": env}}},
		"repos":  map[string]any{"demo-app": map[string]any{"path": dir}}})
	cfg := strings.TrimSuffix(goodConfig, "}") + `,"gate":` + string(gate) + "}"
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
		t.Fatal(err)
	}
	return home, work
}

func runGate(t *testing.T, home, dir string) (int, *gateStub, error) {
	t.Helper()
	stub := &gateStub{}
	stub.status.Project, stub.status.State, stub.status.Checks = "demo-app", "running", []string{"check"}
	srv := stub.serve(t)
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("ULTRON_BRAIN_URL", srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code, err := gateCmd(ctx, home, dir, []string{"DEMO-1"}, &bytes.Buffer{}, io.Discard)
	return code, stub, err
}

// ULT-A1 H1: the commit fails its check, and the writer's tree hides a
// change that passes it from `git status`. The gate runs the commit, in a
// checkout of its own, so every route ends red.
func TestGateRunsTheCommitNotTheWritersTree(t *testing.T) {
	// Green when probe.txt reads good or zz_pass exists.
	const passes = `test "$(cat probe.txt)" = good || test -e zz_pass`
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		hide func(t *testing.T, dir string)
	}{
		{"skip-worktree", func(t *testing.T, dir string) {
			gitIn(t, dir, "update-index", "--skip-worktree", "probe.txt")
			write(t, filepath.Join(dir, "probe.txt"), "good\n")
		}},
		{"assume-unchanged", func(t *testing.T, dir string) {
			gitIn(t, dir, "update-index", "--assume-unchanged", "probe.txt")
			write(t, filepath.Join(dir, "probe.txt"), "good\n")
		}},
		{"info/exclude and an ignored file", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, ".git", "info", "exclude"), "zz_pass\n")
			write(t, filepath.Join(dir, "zz_pass"), "")
		}},
		{"status.showUntrackedFiles=no", func(t *testing.T, dir string) {
			gitIn(t, dir, "config", "status.showUntrackedFiles", "no")
			write(t, filepath.Join(dir, "zz_pass"), "")
		}},
		{"a clean and smudge filter", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, ".git", "info", "attributes"), "probe.txt filter=hide\n")
			gitIn(t, dir, "config", "filter.hide.clean", "cat >/dev/null; echo bad")
			gitIn(t, dir, "config", "filter.hide.smudge", "cat >/dev/null; echo good")
			write(t, filepath.Join(dir, "probe.txt"), "good\n")
			// The clean filter turns it back into the committed blob.
			gitIn(t, dir, "add", "probe.txt")
		}},
		{"refs/replace", func(t *testing.T, dir string) {
			bad := gitIn(t, dir, "rev-parse", "HEAD")
			write(t, filepath.Join(dir, "probe.txt"), "good\n")
			gitIn(t, dir, "commit", "-q", "-am", "good")
			good := gitIn(t, dir, "rev-parse", "HEAD")
			gitIn(t, dir, "reset", "-q", "--hard", bad)
			gitIn(t, dir, "replace", bad, good)
			gitIn(t, dir, "reset", "-q", "--hard")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := gateRepo(t)
			write(t, filepath.Join(dir, "probe.txt"), "bad\n")
			gitIn(t, dir, "add", "probe.txt")
			gitIn(t, dir, "commit", "-q", "-m", "a head that fails the check")
			head := gitIn(t, dir, "rev-parse", "HEAD")
			c.hide(t, dir)

			// The anchor: the writer's tree passes the check, looks clean and
			// is still at the failing commit.
			in := exec.Command("/bin/sh", "-c", passes)
			in.Dir = dir
			if err := in.Run(); err != nil {
				t.Fatalf("the check fails in the writer's tree (%v): the route hides nothing", err)
			}
			if st := gitIn(t, dir, "status", "--porcelain"); st != "" {
				t.Fatalf("git status shows %q: the route hides nothing", st)
			}
			if now := gitIn(t, dir, "rev-parse", "HEAD"); now != head {
				t.Fatalf("HEAD is %.8s, want the failing commit %.8s", now, head)
			}

			home, _ := gateHome(t, dir, []string{"/bin/sh", "-c", passes}, nil)
			code, stub, err := runGate(t, home, dir)
			if err != nil || code != gateExitRed || len(stub.posts) != 1 {
				t.Fatalf("exit %d, %v, %d post(s); want exit 1 and one post", code, err, len(stub.posts))
			}
			if p := stub.posts[0]; p.SHA != head || p.Outcome != "red" {
				t.Errorf("posted %s for %.8s; want red for the failing commit %.8s", p.Outcome, p.SHA, head)
			}
		})
	}
}

// ULT-A1 H1: the check runs in the gate's own folder, which is gone when
// the gate returns, and a check that edits a tracked file gets no verdict.
func TestGateCheckoutIsPrivateAndChecked(t *testing.T) {
	for _, c := range []struct {
		name, script string
		code         int
		outcome      string
		lastTail     string
	}{
		{"an untouched checkout", `pwd -P > "$MARK"`, gateExitGreen, "green", ""},
		{"a run that adds a file", `pwd -P > "$MARK"; touch built.o`, gateExitGreen, "green", ""},
		{"a run that edits a tracked file", `pwd -P > "$MARK"; echo more >> README.md`, gateExitNotRun, "not_run", "gate did not run: the checkout changed during the run"},
		{"a run that deletes a tracked file", `pwd -P > "$MARK"; rm README.md`, gateExitNotRun, "not_run", "gate did not run: the checkout changed during the run"},
		{"a run that hides its edit in the index", `pwd -P > "$MARK"; git update-index --skip-worktree README.md; echo more >> README.md`, gateExitNotRun, "not_run", "gate did not run: the checkout changed during the run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, head := gateRepo(t)
			mark := filepath.Join(t.TempDir(), "where")
			home, work := gateHome(t, dir, []string{"/bin/sh", "-c", c.script}, map[string]string{"MARK": mark})
			real, err := filepath.EvalSymlinks(filepath.Dir(work))
			if err != nil {
				t.Fatal(err)
			}
			// Review M2: a folder of its own per run, under the project's.
			parent := filepath.Join(real, "work", "demo-app")

			code, stub, err := runGate(t, home, dir)
			if err != nil || code != c.code || len(stub.posts) != 1 {
				t.Fatalf("exit %d, %v, %d post(s); want exit %d and one post", code, err, len(stub.posts), c.code)
			}
			p, last := stub.posts[0], ""
			if len(p.Tail) > 0 {
				last = p.Tail[len(p.Tail)-1]
			}
			if p.SHA != head || p.Outcome != c.outcome || last != c.lastTail {
				t.Errorf("posted %s for %.8s, last tail line %q; want %s for %.8s and %q", p.Outcome, p.SHA, last, c.outcome, head, c.lastTail)
			}
			where, _ := os.ReadFile(mark)
			first := strings.TrimSpace(string(where))
			if filepath.Dir(first) != parent || !strings.HasPrefix(filepath.Base(first), "check-") {
				t.Errorf("the check ran in %q, want a checkout of the gate's own in %q", first, parent)
			}
			if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
				t.Errorf("%d folder(s) left in %s after the gate (%v)", len(left), parent, err)
			}
			if _, _, err := runGate(t, home, dir); err != nil {
				t.Fatal(err)
			}
			where, _ = os.ReadFile(mark)
			if again := strings.TrimSpace(string(where)); again == first || filepath.Dir(again) != parent {
				t.Errorf("the second run's checkout %q; want another folder than %q in %s", again, first, parent)
			}
			if st := gitIn(t, dir, "status", "--porcelain"); st != "" {
				t.Errorf("the run changed the writer's tree: %q", st)
			}
		})
	}
}

// ULT-A1 L1: a verdict is about a head of the item's own repository that
// main does not hold yet. Anything else is refused before the check runs
// and before anything is posted, a verdict the head already has included.
func TestGateRefusesAHeadThatIsNotTheItems(t *testing.T) {
	const other = "not a work tree of demo-app's repository"
	for _, c := range []struct {
		name string
		// tree returns the work tree to gate; the config names dir.
		tree    func(t *testing.T, dir, remote string) string
		remote  bool
		project string
		had     string
		errHas  string
	}{
		{name: "a linked work tree", tree: func(t *testing.T, dir, _ string) string {
			wt := filepath.Join(t.TempDir(), "wt")
			gitIn(t, dir, "worktree", "add", "-q", "-b", "other-item", wt, "item")
			return wt
		}},
		{name: "a clone with the same head", tree: func(t *testing.T, dir, _ string) string {
			clone := filepath.Join(t.TempDir(), "clone")
			gitIn(t, dir, "clone", "-q", dir, clone)
			return clone
		}, errHas: other},
		{name: "a nested repository", tree: func(t *testing.T, dir, _ string) string {
			nested := filepath.Join(dir, "nested")
			gitIn(t, dir, "clone", "-q", dir, nested)
			return nested
		}, errHas: other},
		{name: "a project config.json has no repository for", project: "other-app", errHas: "gate.repos has no entry for project other-app"},
		{name: "main's own tip", tree: func(t *testing.T, dir, _ string) string {
			gitIn(t, dir, "checkout", "-q", "main")
			return dir
		}, errHas: "local main already holds"},
		{name: "a head merged before its gate", tree: func(t *testing.T, dir, _ string) string {
			gitIn(t, dir, "checkout", "-q", "main")
			gitIn(t, dir, "merge", "-q", "--no-ff", "-m", "merge", "item")
			gitIn(t, dir, "checkout", "-q", "item")
			return dir
		}, errHas: "local main already holds"},
		{name: "a merged head that was green", had: "green", tree: func(t *testing.T, dir, _ string) string {
			gitIn(t, dir, "branch", "-f", "main", "item")
			return dir
		}, errHas: "local main already holds"},
		{name: "a head the remote's main holds, the local main behind", remote: true, tree: func(t *testing.T, dir, remote string) string {
			gitIn(t, dir, "push", "-q", remote, "item:main")
			return dir
		}, errHas: "remote main already holds"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := gateRepo(t)
			mark := filepath.Join(t.TempDir(), "ran")
			home, _ := gateHome(t, dir, []string{"/bin/sh", "-c", `touch "$MARK"`}, map[string]string{"MARK": mark})
			remote := ""
			if c.remote {
				remote = filepath.Join(t.TempDir(), "origin.git")
				gitIn(t, dir, "clone", "-q", "--bare", dir, remote)
				b, err := os.ReadFile(config.ConfigPath(home))
				if err != nil {
					t.Fatal(err)
				}
				cfg := strings.Replace(string(b), `{"path":`, `{"remote":"`+remote+`","path":`, 1)
				if cfg == string(b) {
					t.Fatal("the fixture config has no repository to give a remote")
				}
				if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.project != "" {
				b, _ := os.ReadFile(config.ConfigPath(home))
				cfg := strings.Replace(string(b), `"checks":{"demo-app"`, `"checks":{"`+c.project+`"`, 1)
				if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tree := dir
			if c.tree != nil {
				tree = c.tree(t, dir, remote)
			}
			stub := &gateStub{}
			stub.status.Project, stub.status.State, stub.status.Checks = or(c.project, "demo-app"), "running", []string{"check"}
			stub.status.Outcomes = map[string]string{"check": c.had}
			t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			code, err := gateCmd(ctx, home, tree, []string{"DEMO-1"}, io.Discard, io.Discard)
			_, ran := os.Stat(mark)
			if c.errHas == "" {
				if code != gateExitGreen || err != nil || len(stub.posts) != 1 || ran != nil {
					t.Errorf("exit %d, %v, %d post(s), ran %v; want a green gate", code, err, len(stub.posts), ran == nil)
				}
				return
			}
			if code != gateExitError || err == nil || !strings.Contains(err.Error(), c.errHas) {
				t.Errorf("exit %d, %v; want %d and an error holding %q", code, err, gateExitError, c.errHas)
			}
			if len(stub.posts) != 0 || ran == nil {
				t.Errorf("posted %d result(s), ran %v; want neither", len(stub.posts), ran == nil)
			}
		})
	}
}

// Review m4: a check that leaves a read-only folder in its checkout stops no
// later gate, whether its own gate removes it or, killed, the next one does.
func TestGateRemovesAReadOnlyCheckout(t *testing.T) {
	dir, _ := gateRepo(t)
	home, work := gateHome(t, dir, []string{"/bin/sh", "-c", "mkdir -p mod/pkg && touch mod/pkg/a.go && chmod 0555 mod/pkg mod"}, nil)
	parent, lock := filepath.Join(work, "demo-app"), filepath.Join(home, "the.lock")
	var said bytes.Buffer
	dead, err := gateTree(parent, "check", lock, &said)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(dead, "mod", "pkg"), 0o700), os.WriteFile(filepath.Join(dead, "mod", "a.go"), nil, 0o444),
		os.Chmod(filepath.Join(dead, "mod"), 0o555)); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if code, stub, err := runGate(t, home, dir); code != gateExitGreen || err != nil || len(stub.posts) != 1 {
			t.Fatalf("gate %d: exit %d, %v, %d post(s); want green", i+1, code, err, len(stub.posts))
		}
		if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
			t.Fatalf("gate %d left %v in %s (%v)", i+1, left, parent, err)
		}
	}
	if said.Len() != 0 {
		t.Errorf("said %q", said.String())
	}

	// A checkout that cannot go is named (here its proof cannot be made either).
	home, work = gateHome(t, dir, []string{"/bin/sh", "-c", "chmod 0500 .."}, nil)
	parent = filepath.Join(work, "demo-app")
	defer os.Chmod(parent, 0o700)
	stub := &gateStub{status: api.GateStatus{Project: "demo-app", State: "running", Checks: []string{"check"}}}
	t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
	code, err := gateCmd(t.Context(), home, dir, []string{"DEMO-1"}, io.Discard, &said)
	if code != gateExitNotRun || err != nil || !strings.Contains(said.String(), "the checkout "+parent+"/check-") || !strings.Contains(said.String(), "is left behind: ") {
		t.Errorf("exit %d, %v, said %q; want the folder named", code, err, said.String())
	}
}
