package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// gateBin makes the real `ultron gate DEMO-1` in dir against a stub brain.
// posts is what the brain was sent, read once the process is gone: closing
// the server waits for its handlers, which the stub has no lock for.
func gateBin(t *testing.T, bin, home, dir string) (cmd *exec.Cmd, posts func() []api.GateRequest) {
	t.Helper()
	stub := &gateStub{status: api.GateStatus{Project: "demo-app", State: "running", Checks: []string{"check"}}}
	srv := stub.serve(t)
	cmd = exec.Command(bin, "gate", "DEMO-1")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ULTRON_HOME="+home, "ULTRON_BRAIN_URL="+srv.URL)
	return cmd, func() []api.GateRequest {
		srv.Close()
		return stub.posts
	}
}

func waitGone(pid int) bool {
	for wait := time.Now().Add(5 * time.Second); time.Now().Before(wait); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
	}
	return false
}

// Review M2: how the gate process itself ends is the property, so the real
// binary runs. A terminal that closes (SIGHUP) stops the check and stores
// "did not run"; a reader that went away (SIGPIPE) costs the echo and not
// the verdict; and a gate that is killed leaves the lock with its check.
func TestGateBinSignals(t *testing.T) {
	bin := buildUltron(t)

	t.Run("SIGHUP", func(t *testing.T) {
		dir, head := gateRepo(t)
		home, work := gateHome(t, dir, []string{"/bin/sh", "-c", "trap 'exit 1' TERM; echo up; sleep 30 & wait"}, nil)
		cmd, sent := gateBin(t, bin, home, dir)
		errr, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// The check is up: hang up.
		if line, err := bufio.NewReader(errr).ReadString('\n'); err != nil || line != "up\n" {
			t.Fatalf("the check's first line: %q, %v", line, err)
		}
		_ = cmd.Process.Signal(syscall.SIGHUP)
		err = cmd.Wait()
		posts := sent()
		if cmd.ProcessState.ExitCode() != gateExitNotRun || len(posts) != 1 {
			t.Fatalf("%v, exit %d, %d post(s); want exit %d and one post", err, cmd.ProcessState.ExitCode(), len(posts), gateExitNotRun)
		}
		if p := posts[0]; p.Outcome != "not_run" || p.SHA != head || p.Tail[len(p.Tail)-1] != "gate did not run: interrupted" {
			t.Errorf("posted %+v", p)
		}
		if left, err := os.ReadDir(filepath.Join(work, "demo-app")); err != nil || len(left) != 0 {
			t.Errorf("%d checkout(s) left after the hangup (%v)", len(left), err)
		}
	})

	t.Run("SIGPIPE", func(t *testing.T) {
		dir, head := gateRepo(t)
		// The check keeps the default disposition: a writer whose reader
		// left still dies of the signal there (141), as it does by hand.
		home, _ := gateHome(t, dir, []string{"/bin/bash", "-c", `echo one; echo two; yes | head -n 1 > /dev/null; [ "${PIPESTATUS[0]}" -eq 141 ]`}, nil)
		cmd, sent := gateBin(t, bin, home, dir)
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdout, cmd.Stderr = pw, pw
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Nobody reads: every line the gate echoes is a broken pipe.
		_ = pw.Close()
		_ = pr.Close()
		err = cmd.Wait()
		posts := sent()
		if err != nil || len(posts) != 1 {
			t.Fatalf("%v, %d post(s); want exit 0 and one post", err, len(posts))
		}
		if p := posts[0]; p.Outcome != "green" || p.SHA != head || strings.Join(p.Tail, "|") != "one|two" {
			t.Errorf("posted %+v", p)
		}
	})

	t.Run("SIGKILL", func(t *testing.T) {
		dir, _ := gateRepo(t)
		scratch := t.TempDir()
		mark, fast := filepath.Join(scratch, "pid"), filepath.Join(scratch, "fast")
		home, work := gateHome(t, dir, []string{"/bin/sh", "-c", `[ -e "$FAST" ] && exit 0; echo $$ > "$MARK"; exec sleep 30`}, map[string]string{"MARK": mark, "FAST": fast})
		cmd, sent := gateBin(t, bin, home, dir)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := 0
		for wait := time.Now().Add(20 * time.Second); pid == 0 && time.Now().Before(wait); time.Sleep(20 * time.Millisecond) {
			if b, _ := os.ReadFile(mark); strings.HasSuffix(string(b), "\n") {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
		}
		if pid <= 1 {
			_ = cmd.Process.Kill()
			t.Fatal("the check never started")
		}
		defer syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if posts := sent(); len(posts) != 0 {
			t.Errorf("a killed gate posted %+v", posts)
		}
		// The check runs on, in the checkout, and holds the lock: no gate
		// starts beside it.
		lock := filepath.Join(home, "the.lock")
		if _, err := gaterun.Lock(context.Background(), lock, 300*time.Millisecond); !errors.Is(err, gaterun.ErrBusy) {
			t.Fatalf("the lock while the killed gate's check runs: %v, want ErrBusy", err)
		}
		if left, err := os.ReadDir(filepath.Join(work, "demo-app")); err != nil || len(left) != 1 {
			t.Fatalf("%d checkout(s) of the killed gate (%v), want 1", len(left), err)
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		if !waitGone(pid) {
			t.Fatal("the check outlived its SIGKILL")
		}
		// The next gate takes the lock and clears what the dead one left.
		if err := os.WriteFile(fast, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, next, err := runGate(t, home, dir)
		if err != nil || code != gateExitGreen || len(next.posts) != 1 || next.posts[0].Outcome != "green" {
			t.Fatalf("the next gate: exit %d, %v, %+v", code, err, next.posts)
		}
		if left, err := os.ReadDir(filepath.Join(work, "demo-app")); err != nil || len(left) != 0 {
			t.Errorf("%d checkout(s) left after the next gate (%v), want the dead one's gone too", len(left), err)
		}
	})
}
