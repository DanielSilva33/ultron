package install

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// stubMain is a small ultron that keeps the contract Checker asks for,
// except where breakAt says. It is built by the real go build.
const stubMain = `package main

import ("fmt"; "io"; "os"; "path/filepath"; "strings"; "time")

var version, buildTime, dirty string

const breakAt = "BREAK"

func main() {
	args := strings.Join(os.Args[1:], " ")
	if breakAt != "" && strings.HasPrefix(args, breakAt) { fmt.Println("planted failure"); os.Exit(1) }
	switch {
	case args == "version":
		if breakAt == "wrong-version" { version = "0000000" }
		fmt.Println(version + " dirty=" + dirty + " built=" + buildTime)
	case args == "hook":
		b, _ := io.ReadAll(os.Stdin)
		if breakAt == "print-compact" && strings.Contains(string(b), "PostCompact") { fmt.Println("hi") }
		if breakAt == "silent" { return }
		if breakAt == "slow" { time.Sleep(300 * time.Millisecond) }
		ev := "ok"
		if breakAt == "error-line" { ev = "hook_error" }
		dir := filepath.Join(os.Getenv("ULTRON_HOME"), "spool")
		os.MkdirAll(dir, 0o700)
		f, _ := os.OpenFile(filepath.Join(dir, "day.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		fmt.Fprintf(f, "{\"event\":%q}\n", ev)
	}
}
`

type repo struct {
	t   *testing.T
	dir string
}

func (r repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r repo) write(name, text string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644)); err != nil {
		r.t.Fatal(err)
	}
}

// commit lands a build broken at breakAt on main and returns its sha.
func (r repo) commit(breakAt string) string {
	r.write("cmd/ultron/main.go", strings.Replace(stubMain, "BREAK", breakAt, 1))
	r.git("add", "-A")
	r.git("commit", "--allow-empty", "-qm", "build "+breakAt)
	return r.git("rev-parse", "HEAD")
}

func newRepo(t *testing.T) repo {
	t.Helper()
	conf := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", conf)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(conf, "none"))
	r := repo{t, t.TempDir()}
	r.git("init", "-qb", "main")
	r.write("go.mod", "module ultron\n\ngo 1.23\n")
	return r
}

func setup(home string) error {
	pol := edge.FixturePolicy()
	return config.SaveUser(home, config.User{Version: 1, Roots: []string{edge.FixtureRoot},
		Host: config.Host{Name: "bench", Kind: "mac"}, DefaultTier: pol.Default, Tiers: pol.Tiers})
}

func installer(r repo, root string) Installer {
	return Installer{
		Layout: Layout{Root: filepath.Join(root, "share"), Bin: filepath.Join(root, "bin", "ultron")},
		From:   r.dir, Out: io.Discard, Check: Checker{Setup: setup, Out: io.Discard}.Check,
	}
}

func (in Installer) must(t *testing.T) string {
	t.Helper()
	sha, err := in.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// runs returns the version the installed command answers with.
func runs(t *testing.T, bin string) string {
	t.Helper()
	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatalf("the installed command is broken: %v", err)
	}
	return strings.Fields(string(out))[0]
}

func wantLinks(t *testing.T, l Layout, cur, prev string) {
	t.Helper()
	c, err1 := l.Current()
	p, err2 := l.Previous()
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if c != cur || p != prev {
		t.Fatalf("current %q previous %q, want %q and %q", c, p, cur, prev)
	}
}

func TestInstallBuildsMainNotTheCheckout(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	a := r.commit("")
	r.write("cmd/ultron/main.go", "not go") // dirty work tree
	if got := in.must(t); got != a || runs(t, in.Bin) != a {
		t.Fatalf("installed %s, want %s", got, a)
	}
	wantLinks(t, in.Layout, a, "")
	b := r.commit("")
	r.git("checkout", "-q", "--detach", a)
	in.must(t)
	wantLinks(t, in.Layout, b, a)
	in.must(t) // the same commit again keeps previous
	wantLinks(t, in.Layout, b, a)
}

func TestRedCheckLeavesCurrent(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	restarts := 0
	in.Restart = func(context.Context) error { restarts++; return nil }
	good := r.commit("")
	in.must(t)
	for breakAt, want := range map[string]string{
		"doctor --config": "`doctor --config` failed",
		"doctor --canary": "`doctor --canary` failed",
		"version":         "`version` failed",
		"wrong-version":   "not a clean",
		"hook":            "hook SessionStart: exit status 1",
		"print-compact":   "hook PostCompact printed 3 bytes",
		"silent":          "0 spool lines",
		"error-line":      "1 hook errors",
		"\" + 1 + \"":     "build",
	} {
		t.Run(breakAt, func(t *testing.T) {
			bad := r.commit(breakAt)
			_, err := in.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err %v, want %q", err, want)
			}
			wantLinks(t, in.Layout, good, "")
			if runs(t, in.Bin) != good || restarts != 1 {
				t.Fatalf("the installed command or the daemon moved (restarts %d)", restarts)
			}
			if _, err := os.Stat(in.dir(bad)); err == nil {
				t.Fatal("the red build is kept as a version")
			}
		})
	}
}

func TestFirstInstallAdoptsThePlainFile(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	if err := errors.Join(os.MkdirAll(filepath.Dir(in.Bin), 0o755),
		os.WriteFile(in.Bin, []byte("#!/bin/sh\necho by-hand\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	r.commit("doctor --config")
	if _, err := in.Run(t.Context()); err == nil {
		t.Fatal("a red build installed")
	}
	if st, err := os.Lstat(in.Bin); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("a red first install touched the plain file: %v %v", st, err)
	}
	a := r.commit("")
	in.must(t)
	prev, _ := in.Previous()
	if !strings.HasPrefix(prev, "legacy-") || runs(t, in.Binary(prev)) != "by-hand" || runs(t, in.Bin) != a {
		t.Fatalf("previous %q does not hold the old file", prev)
	}
	// A hand copy over the link later is adopted too, and what it replaced
	// stays reachable.
	if err := errors.Join(os.Remove(in.Bin), os.WriteFile(in.Bin, []byte("#!/bin/sh\necho again\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	b := r.commit("")
	in.must(t)
	prev, _ = in.Previous()
	if runs(t, in.Binary(prev)) != "again" || runs(t, in.Bin) != b {
		t.Fatalf("previous %q is not the hand copy", prev)
	}
}

func TestForeignSymlinkIsRefused(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	r.commit("")
	if err := errors.Join(os.MkdirAll(filepath.Dir(in.Bin), 0o755), os.Symlink("/usr/bin/true", in.Bin)); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "move it away first") {
		t.Fatalf("err %v", err)
	}
	if got, _ := os.Readlink(in.Bin); got != "/usr/bin/true" {
		t.Fatalf("the foreign link became %q", got)
	}
}

func TestTwoInstallsAtOnce(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	good := r.commit("")
	inside, resume := make(chan struct{}), make(chan struct{})
	first := in
	first.BeforeSwap = func(context.Context, string) error { close(inside); <-resume; return nil }
	done := make(chan error, 1)
	go func() { _, err := first.Run(context.Background()); done <- err }()
	<-inside
	_, err := in.Run(t.Context())
	if !errors.Is(err, syscall.EWOULDBLOCK) || !strings.Contains(err.Error(), "another ultron install") {
		t.Errorf("second install: %v", err)
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantLinks(t, in.Layout, good, "")
}

func TestAlteredVersion(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	a := r.commit("")
	in.must(t)
	spoil := func(id string) {
		if err := errors.Join(os.Chmod(in.Binary(id), 0o755), os.WriteFile(in.Binary(id), []byte("#!/bin/sh\n"), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	spoil(a)
	if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "it is in use") {
		t.Fatalf("an altered current: %v", err)
	}
	b := r.commit("")
	in.must(t)
	c := r.commit("")
	in.must(t)
	wantLinks(t, in.Layout, c, b)
	spoil(a) // out of use now: rebuilt
	r.git("reset", "-q", "--hard", a)
	in.must(t)
	if runs(t, in.Bin) != a {
		t.Fatal("the altered version was reused")
	}
}

func TestDaemonRestartFailureSaysCurrentMoved(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	a := r.commit("")
	in.Restart = func(context.Context) error { return errors.New("no launchd") }
	if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "still runs the old binary") {
		t.Fatalf("err %v", err)
	}
	wantLinks(t, in.Layout, a, "")
}

const cutEnv = "ULTRON_INSTALL_TEST_CUT"

// TestCutChild is the process TestCutAtEveryStep kills.
func TestCutChild(t *testing.T) {
	at, ok := os.LookupEnv(cutEnv)
	if !ok {
		return
	}
	in := installer(repo{t, os.Getenv("CUT_REPO")}, os.Getenv("CUT_ROOT"))
	cutter(&in.Layout, at)
	if os.Getenv("CUT_VERB") == "rollback" {
		if _, _, err := in.Rollback(t.Context(), Back{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	in.must(t)
}

// cutter kills the process at step n (1-based, "0" for never) and prints
// each step it passes.
func cutter(l *Layout, at string) {
	n := 0
	l.step = func(name string) {
		n++
		_, _ = os.Stderr.WriteString("step " + name + "\n")
		if at == strings.Repeat("x", n) {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			time.Sleep(time.Minute)
		}
	}
}

// cutRun runs verb in a child killed at step at and returns the steps seen.
func cutRun(t *testing.T, r repo, root, verb string, at int) (steps []string, killed bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestCutChild$")
	cmd.Env = append(os.Environ(), cutEnv+"="+strings.Repeat("x", at), "CUT_REPO="+r.dir, "CUT_ROOT="+root, "CUT_VERB="+verb)
	var errb strings.Builder
	cmd.Stderr = &errb
	err := cmd.Run()
	for _, l := range strings.Split(errb.String(), "\n") {
		if s, ok := strings.CutPrefix(l, "step "); ok {
			steps = append(steps, s)
		}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		killed = ee.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL
	}
	if err != nil && !killed {
		t.Fatalf("child: %v\n%s", err, errb.String())
	}
	return steps, killed
}

func TestCutAtEveryStep(t *testing.T) {
	for _, start := range []string{"plain file", "links"} {
		t.Run(start, func(t *testing.T) {
			r := newRepo(t)
			prepare := func() (Installer, string) {
				in := installer(r, t.TempDir())
				if start == "links" {
					return in, in.must(t)
				}
				if err := errors.Join(os.MkdirAll(filepath.Dir(in.Bin), 0o755),
					os.WriteFile(in.Bin, []byte("#!/bin/sh\necho by-hand\n"), 0o755)); err != nil {
					t.Fatal(err)
				}
				return in, "by-hand"
			}
			first := r.commit("")
			at, seen := 1, []string{}
			for ; ; at++ {
				r.git("reset", "-q", "--hard", first)
				in, old := prepare()
				next := r.commit("")
				steps, killed := cutRun(t, r, filepath.Dir(in.Root), "install", at)
				if !killed {
					break
				}
				seen = steps
				if got := runs(t, in.Bin); got != old && got != next {
					t.Fatalf("cut after %s: the command says %q", steps[at-1], got)
				}
				in.must(t)
				if runs(t, in.Bin) != next {
					t.Fatalf("cut after %s: the next install did not finish it", steps[at-1])
				}
			}
			want := []string{"exported", "built", "checked", "sealed", "previous", "current"}
			if start == "plain file" {
				want = []string{"exported", "built", "checked", "sealed", "adopt", "current", "bin", "previous", "current"}
			}
			if !slices.Equal(seen, want) {
				t.Fatalf("cut at steps %v, want %v", seen, want)
			}
		})
	}
}

// A hook that starts while a link moves finds a version every time.
func TestLinkIsNeverMissing(t *testing.T) {
	link := filepath.Join(t.TempDir(), "current")
	if err := setLink(link, "versions/a"); err != nil {
		t.Fatal(err)
	}
	stop, missing := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				missing <- n
				return
			default:
				if _, err := os.Lstat(link); err != nil {
					n++
				}
			}
		}
	}()
	for i := range 300 {
		if err := setLink(link, "versions/"+string(rune('a'+i%2))); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	if n := <-missing; n > 0 {
		t.Fatalf("the link was missing %d times", n)
	}
}
