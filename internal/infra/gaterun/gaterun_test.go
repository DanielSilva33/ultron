package gaterun

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const lockfBin = "/usr/bin/lockf"

// holdWithLockf starts lockf(1) on path and returns once it holds the lock.
func holdWithLockf(t *testing.T, path string, keep bool, hold string) (release func()) {
	t.Helper()
	args := []string{path, "/bin/sh", "-c", "echo held; sleep " + hold}
	if keep {
		args = append([]string{"-k"}, args...)
	}
	cmd := exec.Command(lockfBin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	release = func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }
	t.Cleanup(release)
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
		t.Fatalf("lockf never ran its command: %q", line)
	}
	return release
}

func lockfTry(path string) int {
	err := exec.Command(lockfBin, "-k", "-t", "0", path, "/usr/bin/true").Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// The wrapper serialises gates with lockf(1); `ultron gate` takes the same
// file with flock(2). Each must keep the other out.
func TestLockAndLockfExcludeEachOther(t *testing.T) {
	if _, err := os.Stat(lockfBin); err != nil {
		t.Skip("no " + lockfBin)
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gate.lock")
	release := holdWithLockf(t, path, true, "30")
	start := time.Now()
	if _, err := Lock(ctx, path, 300*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("Lock while lockf holds the file: %v, want ErrBusy", err)
	}
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Errorf("Lock gave up after %s, before its wait", d)
	}
	release()
	unlock, err := Lock(ctx, path, 5*time.Second)
	if err != nil {
		t.Fatalf("Lock after lockf let go: %v", err)
	}
	if code := lockfTry(path); code != 75 {
		t.Errorf("lockf -t 0 while Lock holds the file: exit %d, want 75 (EX_TEMPFAIL)", code)
	}
	unlock()
	if code := lockfTry(path); code != 0 {
		t.Errorf("lockf -t 0 after unlock: exit %d, want 0", code)
	}

	cctx, cancel := context.WithCancel(ctx)
	holdWithLockf(t, path, true, "30")
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := Lock(cctx, path, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("Lock when cancelled while waiting: %v, want context.Canceled", err)
	}
}

// lockf without -k removes the file on exit; a lock on the removed inode
// would exclude nobody.
func TestLockIsOnTheFileAtThePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gate.lock")
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !stillAt(f, path) {
		t.Fatal("stillAt: false for the file just opened")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if stillAt(f, path) {
		t.Error("stillAt: true for a removed file")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if stillAt(f, path) {
		t.Error("stillAt: true for a file replaced at the same path")
	}
	if _, err := os.Stat(lockfBin); err != nil {
		return
	}
	_ = os.Remove(path)
	holdWithLockf(t, path, false, "0.3")
	unlock, err := Lock(context.Background(), path, 10*time.Second)
	if err != nil {
		t.Fatalf("Lock after a lockf that removes its file: %v", err)
	}
	defer unlock()
	if code := lockfTry(path); code != 75 {
		t.Errorf("lockf got the path while Lock held it: exit %d, want 75", code)
	}
}

// ULT-A1 L2: whatever sits at the lock path, Lock returns.
func TestLockNeverHangsOnItsPath(t *testing.T) {
	// lock fails the test when Lock is still running after a while.
	lock := func(t *testing.T, ctx context.Context, path string, wait time.Duration) error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			unlock, err := Lock(ctx, path, wait)
			if err == nil {
				unlock()
			}
			done <- err
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Lock is still running after 5s")
			return nil
		}
	}
	bg := context.Background()
	t.Run("a FIFO", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "gate.lock")
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := lock(t, bg, path, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("%v, want not a regular file", err)
		}
	})
	t.Run("a folder", func(t *testing.T) {
		if err := lock(t, bg, t.TempDir(), 300*time.Millisecond); err == nil || errors.Is(err, ErrBusy) {
			t.Errorf("%v, want an error that is not busy", err)
		}
	})
	t.Run("a symlink", func(t *testing.T) {
		dir := t.TempDir()
		path, target := filepath.Join(dir, "gate.lock"), filepath.Join(dir, "elsewhere")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if err := lock(t, bg, path, 300*time.Millisecond); !errors.Is(err, syscall.ELOOP) {
			t.Errorf("%v, want ELOOP", err)
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Errorf("the symlink's target was created (%v)", err)
		}
	})
	// The file is unlinked after every flock.
	real := stillAt
	t.Cleanup(func() { stillAt = real })
	stillAt = func(*os.File, string) bool { return false }
	t.Run("a path that keeps vanishing", func(t *testing.T) {
		if err := lock(t, bg, filepath.Join(t.TempDir(), "gate.lock"), 300*time.Millisecond); !errors.Is(err, ErrBusy) {
			t.Errorf("%v, want ErrBusy at the deadline", err)
		}
	})
	t.Run("a path that keeps vanishing, interrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(bg)
		time.AfterFunc(200*time.Millisecond, cancel)
		if err := lock(t, ctx, filepath.Join(t.TempDir(), "gate.lock"), time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("%v, want context canceled", err)
		}
	})
}

func sh(script string) []string { return []string{"/bin/sh", "-c", script} }

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// leaves starts a grandchild that ignores SIGTERM, writes its pid, then
// answers SIGTERM with exit 1, as a test runner does.
const leaves = `trap 'exit 1' TERM; (trap "" TERM; exec sleep 30) & echo $! > "$PIDFILE"; echo started; wait`

func TestRunOutcomes(t *testing.T) {
	old := killAfter
	killAfter = 300 * time.Millisecond
	t.Cleanup(func() { killAfter = old })
	for _, c := range []struct {
		name     string
		argv     []string
		timeout  time.Duration
		cancelIn time.Duration
		want     domain.GateOutcome
		exit     int
		why      string
		tail     string
	}{
		{"exit 0", sh("echo ok"), time.Minute, 0, domain.GateGreen, 0, "", "ok"},
		{"exit 3", sh("echo boom >&2; exit 3"), time.Minute, 0, domain.GateRed, 3, "", "boom"},
		{"cannot start", []string{"/nonexistent/check"}, time.Minute, 0, domain.GateNotRun, 0, "could not start", ""},
		{"killed by a signal", sh("kill -9 $$"), time.Minute, 0, domain.GateNotRun, 0, "the check was killed", ""},
		{"timeout", sh(leaves), 400 * time.Millisecond, 0, domain.GateNotRun, 0, "timed out after 400ms", "started"},
		{"interrupt", sh(leaves), time.Minute, 400 * time.Millisecond, domain.GateNotRun, 0, "interrupted", "started"},
	} {
		pidFile := filepath.Join(t.TempDir(), "pid")
		ctx, cancel := context.WithCancel(context.Background())
		if c.cancelIn > 0 {
			time.AfterFunc(c.cancelIn, cancel)
		}
		res := Check{Argv: c.argv, Timeout: c.timeout, Env: map[string]string{"PIDFILE": pidFile}}.Run(ctx, t.TempDir(), nil)
		cancel()
		if res.Outcome != c.want || res.Exit != c.exit || !strings.Contains(res.Why, c.why) || (c.why == "") != (res.Why == "") {
			t.Errorf("%s: outcome %s exit %d why %q, want %s %d %q", c.name, res.Outcome, res.Exit, res.Why, c.want, c.exit, c.why)
		}
		if strings.Join(res.Tail, "|") != c.tail {
			t.Errorf("%s: tail %q, want %q", c.name, res.Tail, c.tail)
		}
		b, err := os.ReadFile(pidFile)
		if (err == nil) != (c.tail == "started") {
			t.Errorf("%s: pid file: %v", c.name, err)
			continue
		}
		if err != nil {
			continue
		}
		// The grandchild ignored SIGTERM: only the group's SIGKILL ends it.
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		for wait := time.Now().Add(3 * time.Second); pid > 1 && alive(pid) && time.Now().Before(wait); {
			time.Sleep(20 * time.Millisecond)
		}
		if pid <= 1 || alive(pid) {
			t.Errorf("%s: the check's grandchild (pid %d) outlived the run", c.name, pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// The check sees a short allowlist, the configured variables and a scratch
// home: no token and nothing of the live home.
func TestRunEnvIsClean(t *testing.T) {
	const live = "/Users/alice/live-home"
	t.Setenv("ULTRON_HOME", live)
	t.Setenv("ULTRON_BRAIN_URL", "http://127.0.0.1:1")
	t.Setenv("GH_TOKEN", "not-for-the-check")
	t.Setenv("LANG", "C")
	t.Setenv("PATH", "/usr/bin:/bin")
	res := Check{Argv: []string{"/usr/bin/env"}, Timeout: time.Minute, Env: map[string]string{"GOFLAGS": "-p=3"}}.Run(context.Background(), t.TempDir(), nil)
	if res.Outcome != domain.GateGreen {
		t.Fatalf("env: %s %q", res.Outcome, res.Why)
	}
	got := map[string]string{}
	for _, l := range res.Tail {
		k, v, _ := strings.Cut(l, "=")
		got[k] = v
		if k != "ULTRON_HOME" && (strings.HasPrefix(k, "ULTRON_") || strings.Contains(k, "TOKEN")) {
			t.Errorf("the check inherited %s", k)
		}
	}
	if got["GOFLAGS"] != "-p=3" || got["LANG"] != "C" || got["PATH"] == "" {
		t.Errorf("configured and allowlisted variables: GOFLAGS %q LANG %q PATH set %v", got["GOFLAGS"], got["LANG"], got["PATH"] != "")
	}
	home := got["ULTRON_HOME"]
	if home == "" || home == live || !filepath.IsAbs(home) {
		t.Fatalf("ULTRON_HOME of the check is %q, want a scratch folder", home)
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scratch home outlived the run: %v", err)
	}
}

func TestTailIsTheLast40LinesScannedAndClipped(t *testing.T) {
	secret := "export GITHUB_TOKEN=" + "ghp_" + strings.Repeat("a1B2c3D4", 5)
	if !scanner.Suspicious(secret) {
		t.Fatal("the fixture line is not flagged by the scanner")
	}
	var echo strings.Builder
	script := `i=1; while [ $i -le 50 ]; do echo "line $i"; i=$((i+1)); done; echo "$SECRET"; l=x; i=0; while [ $i -le 60 ]; do l="$l lorem ipsum"; i=$((i+1)); done; echo "$l"; printf 'no newline'`
	res := Check{Argv: sh(script), Timeout: time.Minute, Env: map[string]string{"SECRET": secret}}.Run(context.Background(), t.TempDir(), &echo)
	if len(res.Tail) != domain.GateTailMax {
		t.Fatalf("tail has %d lines, want %d", len(res.Tail), domain.GateTailMax)
	}
	n := len(res.Tail)
	if res.Tail[0] != "line 14" || res.Tail[n-3] != domain.GateRedacted || len(res.Tail[n-2]) != 500 || res.Tail[n-1] != "no newline" {
		t.Errorf("tail: first %q, then %q, a line of %d, last %q", res.Tail[0], res.Tail[n-3], len(res.Tail[n-2]), res.Tail[n-1])
	}
	if !strings.Contains(echo.String(), "line 1\n") || !strings.HasSuffix(echo.String(), "no newline") {
		t.Error("the echo is not the whole output")
	}
}

// L3: the brain refuses a tail line with any unsafe rune, so the line the
// edge posts holds none, whatever the check printed.
func TestLineIsOneTheBrainTakes(t *testing.T) {
	it := domain.Item{Checks: []string{"check"}}
	for name, in := range map[string]string{
		"an escape sequence":   "\x1b[31mFAIL\x1b[0m pkg",
		"a C1 CSI":             "a\u009b2Jb",
		"a bidi override":      "PASS \u202edeliaf",
		"a zero-width space":   "to\u200bken",
		"a variation selector": "done \u2714\ufe0f",
		"a tag character":      "x\U000e0041y",
		"a line separator":     "a\u2028b",
		"a tab":                "ok  \tpkg\t0.1s",
		"broken UTF-8":         "a\xffb",
		"a long line":          strings.Repeat("\u200bx", 600),
	} {
		l := Line(in)
		g := domain.GateResult{SHA: strings.Repeat("a", 40), CheckName: "check", Outcome: domain.GateRed, Exit: 1, Tail: []string{l},
			Argv: []string{"/bin/true"}, ConfigDigest: strings.Repeat("0", 64)}
		if err := g.Valid(it); err != nil {
			t.Errorf("%s: Line gave %q, which the brain refuses: %v", name, l, err)
		}
		if strings.IndexFunc(l, domain.UnsafeRune) >= 0 || l == "" {
			t.Errorf("%s: Line gave %q", name, l)
		}
	}
	if got := Line("PASS \u202edeliaf"); got != "PASS  deliaf" {
		t.Errorf("a bidi override: %q, want it made a space", got)
	}
}

// Review M2: the check holds the lock too, so a gate that dies while its
// check runs on (SIGKILL) frees nothing: the next gate waits for the check.
func TestTheCheckHoldsTheLockPastItsGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "the.lock")
	held, err := Hold(context.Background(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	// The check's first line is the sync point: Run reads the file's
	// descriptor before the check can print.
	up, dir := &firstWrite{ch: make(chan struct{})}, t.TempDir()
	go func() {
		done <- Check{Argv: sh(`echo up; exec sleep 30`), Timeout: time.Minute, Hold: held}.Run(ctx, dir, up)
	}()
	defer cancel()
	select {
	case <-up.ch:
	case <-time.After(10 * time.Second):
		t.Fatal("the check never started")
	}
	// What a killed gate does to its lock: the kernel closes its descriptor.
	_ = held.Close()
	if _, err := Lock(context.Background(), path, 300*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second gate while the check of a dead one runs: %v, want ErrBusy", err)
	}
	cancel()
	if res := <-done; res.Outcome != domain.GateNotRun {
		t.Errorf("the stopped check: %+v", res)
	}
	unlock, err := Lock(context.Background(), path, 2*time.Second)
	if err != nil {
		t.Fatalf("the lock after the check ended: %v", err)
	}
	unlock()
}

// firstWrite closes ch when the check prints.
type firstWrite struct {
	once sync.Once
	ch   chan struct{}
}

func (w *firstWrite) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ch) })
	return len(p), nil
}

// Review m4: a check that leaves folders nobody may write (Go's module
// cache is 0555) leaves nothing behind, and what cannot go is named.
func TestRemoveTakesReadOnlyFolders(t *testing.T) {
	root := t.TempDir()
	tree, out := filepath.Join(root, "tree"), filepath.Join(root, "outside")
	deep := filepath.Join(tree, "mod", "pkg")
	for _, d := range []string{deep, out} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.WriteFile(filepath.Join(deep, "a.go"), nil, 0o444), os.Symlink(out, filepath.Join(tree, "link")),
		os.Chmod(deep, 0o555), os.Chmod(filepath.Dir(deep), 0o000), os.Chmod(out, 0o500)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tree); err == nil {
		t.Fatal("RemoveAll alone took it: the test proves nothing")
	}
	if err := Remove(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("the tree is still there: %v", err)
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o500 {
		t.Errorf("what a link points at was touched: %v, %v", st, err)
	}

	held := filepath.Join(out, "held")
	if err := errors.Join(os.Chmod(out, 0o700), os.Mkdir(held, 0o700), os.Chmod(out, 0o500)); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(out, 0o700)
	if err := Remove(held); err == nil || !strings.Contains(err.Error(), held) {
		t.Errorf("a folder that cannot go: %v; want an error naming it", err)
	}
}
