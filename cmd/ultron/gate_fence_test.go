package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// fencedGate is a gate home whose lane.json holds demo-app, and a stand-in
// for the installed ultron: it hands its fence verb to this test binary.
//
// grants is more of the project's entry in lane.json.
type fencedGate struct{ dir, base, home, ultron, grants string }

func newFencedGate(t *testing.T) fencedGate {
	t.Helper()
	dir, _ := gateRepo(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := fencedGate{dir: dir, base: base, home: filepath.Join(base, "alice"), ultron: filepath.Join(base, "ultron")}
	if err := os.Mkdir(g.home, 0o700); err != nil {
		t.Fatal(err)
	}
	fenceWrite(t, g.ultron, fmt.Sprintf("#!/bin/sh\nshift\nexec %q %s %q \"$@\"\n", os.Args[0], fenceChildArg, g.home))
	if err := os.Chmod(g.ultron, 0o700); err != nil {
		t.Fatal(err)
	}
	return g
}

// lane writes home's lane.json with project in it.
func (g fencedGate) lane(t *testing.T, home, project string) {
	t.Helper()
	body := fmt.Sprintf(`{"root": %q, "projects": {%q: {"repo": %q, "ports": {"first": %d, "count": 10}%s}}}`, filepath.Join(g.base, "lane"), project, g.dir, fencePorts, g.grants)
	if err := os.WriteFile(config.LanePath(home), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// LANE in an argv stands for the gate home's lane file, known only once the
// home is made.
func (g fencedGate) argv(argv ...string) []string {
	return append([]string{g.ultron, "fence", "run", "--lane", "LANE", "--project", "demo-app", "--role", "gate", "--dir", "."}, argv...)
}

func (g fencedGate) run(t *testing.T, project string, argv []string) (int, *gateStub, error) {
	t.Helper()
	home, _ := gateHome(t, g.dir, []string{"/usr/bin/true"}, nil)
	if i := slices.Index(argv, "LANE"); i >= 0 {
		argv = slices.Clone(argv)
		argv[i] = config.LanePath(home)
	}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = fmt.Sprintf("%q", a)
	}
	b, err := os.ReadFile(config.ConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(b, []byte(`["/usr/bin/true"]`)) != 1 {
		t.Fatalf("config %s", b)
	}
	b = bytes.Replace(b, []byte(`["/usr/bin/true"]`), []byte("["+strings.Join(quoted, ",")+"]"), 1)
	if err := os.WriteFile(config.ConfigPath(home), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if project != "" {
		g.lane(t, home, project)
	}
	return runGate(t, home, g.dir)
}

// A project the lane works on holds code nobody read: its check never runs
// outside the fence, whoever forgot it in config.json.
func TestGateRefusesAnUnfencedLaneCheck(t *testing.T) {
	g := newFencedGate(t)
	ran := filepath.Join(g.base, "ran")
	touch := []string{"--", "/usr/bin/touch", ran}
	clone := filepath.Join(g.base, "lane", "demo-app", "clone", "DEMO-1")
	if err := os.MkdirAll(clone, 0o700); err != nil {
		t.Fatal(err)
	}
	edit := func(old, new string) []string {
		a := g.argv(touch...)
		i := slices.Index(a, old)
		if i < 0 {
			t.Fatalf("no %q in %q", old, a)
		}
		a[i] = new
		return a
	}
	cut := func(name string) []string {
		a := g.argv(touch...)
		i := slices.Index(a, name)
		return slices.Delete(a, i, i+2)
	}
	for name, argv := range map[string][]string{
		"a bare command":       {"/usr/bin/touch", ran},
		"behind a shell":       {"/bin/sh", "-c", strings.Join(g.argv(touch...), " ")},
		"another role":         edit("gate", "writer"),
		"no role":              cut("--role"),
		"another project":      edit("demo-app", "other-app"),
		"another lane file":    edit("LANE", filepath.Join(g.base, "lane.json")),
		"no lane file":         cut("--lane"),
		"print, not run":       edit("run", "print"),
		"another verb":         edit("fence", "gate"),
		"another program":      edit(g.ultron, "/usr/bin/touch"),
		"the role given twice": slices.Insert(g.argv(touch...), 9, "--role", "writer"),
		"the role too late":    append(cut("--role"), "--role", "gate"),
		"no command":           g.argv(),
		// The gate makes a checkout of the commit and starts the check in it:
		// another folder is a worker's tree, not the commit.
		"another folder":         edit(".", clone),
		"the folder given twice": slices.Insert(g.argv(touch...), 11, "--dir", clone),
	} {
		code, stub, err := g.run(t, "demo-app", argv)
		if code != gateExitError || err == nil || !strings.Contains(err.Error(), "is in lane.json: its check must be `ultron fence run") {
			t.Errorf("%s: exit %d, %v", name, code, err)
		}
		if len(stub.posts) != 0 {
			t.Errorf("%s: posted %+v", name, stub.posts)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a check ran")
	}

	// The main gate takes the same way.
	home, _ := gateHome(t, g.dir, []string{"/usr/bin/touch", ran}, nil)
	g.lane(t, home, "demo-app")
	stub := &gateStub{}
	srv := stub.serve(t)
	code, err := gateCmd(context.Background(), home, g.dir, []string{"--main", "demo-app", "--brain", srv.URL}, io.Discard, io.Discard)
	if code != gateExitError || err == nil || !strings.Contains(err.Error(), "is in lane.json") {
		t.Errorf("--main: exit %d, %v", code, err)
	}
	// A file that cannot be read says nothing about who is in it.
	if err := os.Chmod(config.LanePath(home), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stub, err := runGate(t, home, g.dir); code != gateExitError || err == nil || !strings.Contains(err.Error(), "is too open") || len(stub.posts) != 0 {
		t.Errorf("a loose lane.json: exit %d, %v, %+v", code, err, stub.posts)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a check ran")
	}

	// A project the lane does not work on keeps its bare command.
	if code, _, err := g.run(t, "other-app", []string{"/usr/bin/true"}); code != gateExitGreen || err != nil {
		t.Errorf("another project in lane.json: exit %d, %v", code, err)
	}
}

// 125 is the fence's word for "nothing was started", which proves nothing
// about a commit. The check cannot say it: its own 125 is a red.
func TestGateReads125(t *testing.T) {
	needFence(t)
	g := newFencedGate(t)
	sh := func(script string) []string { return g.argv("--", "/bin/sh", "-c", script) }
	noPackages := slices.Insert(sh("exit 0"), 11, "--npm-ci") // nothing to install from
	for _, tc := range []struct {
		name, project string
		argv          []string
		code          int
		outcome       string
		exit          int
	}{
		{"green in the fence", "demo-app", sh("test -f README.md"), gateExitGreen, "green", 0},
		{"red in the fence", "demo-app", sh("exit 7"), gateExitRed, "red", 7},
		{"the check says 125", "demo-app", sh("exit 125"), gateExitRed, "red", 1},
		{"the fence says 125", "demo-app", noPackages, gateExitNotRun, "not_run", 0},
		{"a bare check says 125", "", []string{"/bin/sh", "-c", "exit 125"}, gateExitRed, "red", 125},
	} {
		code, stub, err := g.run(t, tc.project, tc.argv)
		if err != nil || code != tc.code || len(stub.posts) != 1 {
			t.Errorf("%s: exit %d, %v, posts %+v", tc.name, code, err, stub.posts)
			continue
		}
		p := stub.posts[0]
		if p.Outcome != tc.outcome || p.ExitCode != tc.exit {
			t.Errorf("%s: posted %s, exit %d, tail %q", tc.name, p.Outcome, p.ExitCode, p.Tail)
		}
		if tail := strings.Join(p.Tail, "\n"); tc.outcome == "not_run" && !strings.Contains(tail, "npm ci ended with ") {
			t.Errorf("%s: the tail does not say why: %q", tc.name, tail)
		}
	}
}

// TestGateReadsNpm is the real npm in the gate's fence. Files it refuses are
// a red with its one line at the end, where the lane's reason is cut from; a
// registry it cannot reach (the fence's test resolver has no public address)
// says nothing about the commit.
func TestGateReadsNpm(t *testing.T) {
	needFence(t)
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	const locked = `{"name":"demo","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"demo","version":"1.0.0","dependencies":{"clsx":"2.1.1"}},` +
		`"node_modules/clsx":{"version":"2.1.1","resolved":"https://registry.npmjs.org/clsx/-/clsx-2.1.1.tgz","integrity":"sha512-eA=="}}}`
	const noLock = `{"name":"demo","version":"1.0.0","lockfileVersion":3,"packages":[1]}` // one out of step would ask the registry first
	for _, tc := range []struct {
		name, needs, npmrc string
		lock               string
		code               int
		outcome, says      string
	}{
		{"a lock that is none", `"clsx":"2.1.1"`, "", noLock, gateExitRed, "red", "the command was not started: npm error code EUSAGE The `npm ci` command can only install with"},
		{"npm told to be silent", `"clsx":"2.1.1"`, "loglevel=silent\n", noLock, gateExitRed, "red", "npm error code EUSAGE"},
		{"another prefix", `"clsx":"2.1.1"`, "heading=evil\n", noLock, gateExitRed, "red", "npm error code EUSAGE"},
		{"colours", `"clsx":"2.1.1"`, "color=always\n", noLock, gateExitRed, "red", "npm error code EUSAGE"},
		{"only the page of help", `"clsx":"2.1.1"`, "usage=true\n", noLock, gateExitRed, "red", "npm error code EUSAGE"},
		{"an address", `"clsx":"https://registry.npmjs.org/evil/-/evil-2.1.1.tgz"`, "", locked, gateExitRed, "red", "npm error code EALLOWREMOTE"},
		{"no way to the registry", `"clsx":"2.1.1"`, "fetch-retries=0\n", locked, gateExitNotRun, "not_run", "npm ci ended with 1: the command was not started"},
	} {
		g := newFencedGate(t)
		bin := filepath.Dir(npm)
		g.grants = fmt.Sprintf(`, "tools": [%q], "path": [%q]`, filepath.Dir(bin), bin)
		for file, text := range map[string]string{"package.json": `{"name":"demo","version":"1.0.0","dependencies":{` + tc.needs + `}}`, "package-lock.json": tc.lock, ".npmrc": tc.npmrc} {
			fenceWrite(t, filepath.Join(g.dir, file), text)
		}
		gitIn(t, g.dir, "add", "-A")
		gitIn(t, g.dir, "commit", "-q", "-m", "packages")
		code, stub, err := g.run(t, "demo-app", slices.Insert(g.argv("--", "/usr/bin/true"), 11, "--npm-ci"))
		if err != nil || code != tc.code || len(stub.posts) != 1 {
			t.Errorf("%s: exit %d, %v, posts %+v", tc.name, code, err, stub.posts)
			continue
		}
		p := stub.posts[0]
		last := p.Tail[len(p.Tail)-1]
		if tc.outcome == "not_run" { // the gate's own word comes after
			last = strings.Join(p.Tail, "\n")
		}
		if p.Outcome != tc.outcome || !strings.Contains(last, tc.says) || len(last) > 340 && tc.outcome == "red" {
			t.Errorf("%s: posted %s, exit %d, tail\n%s", tc.name, p.Outcome, p.ExitCode, strings.Join(p.Tail, "\n"))
		}
	}
}
