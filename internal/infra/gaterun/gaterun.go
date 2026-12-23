// Package gaterun runs one configured check for `ultron gate`: an
// argv list with no shell, a clean environment, one run at a time behind
// the lock file lockf(1) takes, and the whole process group stopped on a
// timeout or an interrupt. A run that did not finish is never red.
package gaterun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Check is one configured command. Hold is the gate lock (Hold's file): the
// check inherits it as descriptor 3, so the lock outlives a gate that dies
// while the check runs on.
type Check struct {
	Argv    []string
	Env     map[string]string
	Timeout time.Duration
	Hold    *os.File
}

// Result is what a run proved. Why says what stopped a run that is not_run.
type Result struct {
	Outcome  domain.GateOutcome
	Exit     int
	Duration time.Duration
	Tail     []string
	Why      string
}

// ErrBusy: another gate held the lock for the whole wait.
var ErrBusy = errors.New("another gate holds the lock")

const (
	lockPoll  = 200 * time.Millisecond
	lineBytes = 4096
	lineRunes = 500
)

// killAfter is how long a stopped check has to exit before SIGKILL.
var killAfter = 5 * time.Second

// Lock is Hold for a caller that starts no check: the func releases it.
func Lock(ctx context.Context, path string, wait time.Duration) (func(), error) {
	f, err := Hold(ctx, path, wait)
	if err != nil {
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// Hold takes path exclusively with flock(2), the lock lockf(1) takes, and
// waits up to wait for it. Closing the file releases the lock once no
// process that inherited it (Check.Hold) is left. A path that is a
// symlink, a FIFO or anything but a regular file is an error, and nothing
// at the path holds Hold past wait or ctx.
func Hold(ctx context.Context, path string, wait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := openLock(path)
		if err != nil {
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		// lockf without -k unlinks the file as it exits: a lock on that
		// inode excludes nobody.
		if err == nil && stillAt(f, path) {
			return f, nil
		}
		_ = f.Close()
		if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, ErrBusy
		}
		poll := lockPoll
		if err == nil {
			poll = time.Millisecond // the file is gone, and with it its holder
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// openLock never blocks (opening a FIFO waits for its other end) and never
// follows a symlink.
func openLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return f, nil
}

// stillAt is a variable so a test can make the path vanish every time.
var stillAt = func(f *os.File, path string) bool {
	a, err := f.Stat()
	if err != nil {
		return false
	}
	b, err := os.Lstat(path)
	return err == nil && os.SameFile(a, b)
}

// passEnv is all a check inherits. No token variable and no ULTRON_* is on
// it; ULTRON_HOME is always a scratch folder, since unset means the live one.
var passEnv = []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "USER", "LOGNAME", "SHELL", "TERM"}

func (c Check) environ(home string) []string {
	var env []string
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.Env)) {
		env = append(env, k+"="+c.Env[k])
	}
	return append(env, "ULTRON_HOME="+home)
}

// Remove deletes a folder a check worked in. A folder the check left without
// write permission (Go's module cache is one) is given it back first. Links
// are not followed.
func Remove(path string) error {
	if os.RemoveAll(path) == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		// WalkDir names a folder before it reads it.
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// Run executes the check in dir and copies its output to echo. Cancelling
// ctx (Ctrl-C) or passing the timeout stops the process group.
func (c Check) Run(ctx context.Context, dir string, echo io.Writer) Result {
	notRun := func(why string, r Result) Result {
		r.Outcome, r.Exit, r.Why = domain.GateNotRun, 0, why
		return r
	}
	home, err := os.MkdirTemp("", "ultron-gate-")
	if err != nil {
		return notRun("no scratch home: "+err.Error(), Result{})
	}
	defer Remove(home)
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	t := &tail{echo: echo}
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir, cmd.Env = dir, c.environ(home)
	cmd.Stdout, cmd.Stderr = t, t
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if c.Hold != nil {
		cmd.ExtraFiles = []*os.File{c.Hold}
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killAfter
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return notRun("the check could not start: "+err.Error(), Result{})
	}
	pgid := cmd.Process.Pid
	_ = cmd.Wait()
	// Whatever the check left in its group goes with it.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	res := Result{Duration: time.Since(start), Tail: t.lines()}
	ps := cmd.ProcessState
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return notRun("timed out after "+c.Timeout.String(), res)
	case ctx.Err() != nil:
		return notRun("interrupted", res)
	case ps == nil || !ps.Exited():
		// Killed by a signal that was not ours: no verdict.
		return notRun("the check was killed", res)
	case ps.ExitCode() == 0:
		res.Outcome = domain.GateGreen
	default:
		res.Outcome, res.Exit = domain.GateRed, ps.ExitCode()
	}
	return res
}

// tail keeps the last lines of the combined output.
type tail struct {
	echo io.Writer
	cur  []byte
	ring []string
}

func (t *tail) Write(p []byte) (int, error) {
	if t.echo != nil {
		_, _ = t.echo.Write(p)
	}
	for _, b := range p {
		if b == '\n' {
			t.flush()
		} else if len(t.cur) < lineBytes {
			t.cur = append(t.cur, b)
		}
	}
	return len(p), nil
}

func (t *tail) flush() {
	t.ring = append(t.ring, Line(string(t.cur)))
	if len(t.ring) > domain.GateTailMax {
		t.ring = t.ring[1:]
	}
	t.cur = t.cur[:0]
}

func (t *tail) lines() []string {
	if len(t.cur) > 0 {
		t.flush()
	}
	return t.ring
}

// Line is one output line as the brain stores it: scanned whole, then one
// line of at most 500 characters.
func Line(s string) string {
	if scanner.Suspicious(s) {
		return domain.GateRedacted
	}
	s = scanner.OneLine(strings.ToValidUTF8(s, "?"), lineBytes)
	// The brain refuses every rune of domain.UnsafeRune, and OneLine spaces
	// the controls only: a zero-width or bidi rune in a test's output must
	// not cost the verdict.
	s = strings.Map(func(r rune) rune {
		if domain.UnsafeRune(r) {
			return ' '
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > lineRunes {
		s = string([]rune(s)[:lineRunes])
	}
	return s
}
