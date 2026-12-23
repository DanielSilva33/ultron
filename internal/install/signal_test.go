package install

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCtrlCChild goes back while its process group gets the Ctrl-C.
func TestCtrlCChild(t *testing.T) {
	mark := os.Getenv("CTRLC_MARK")
	if mark == "" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	slow := fmt.Sprintf("touch '%s'; sleep 1", mark)
	if os.Getenv("CTRLC_OF") == "edge" {
		w := newWatch(t, "", "")
		old := w.Binary(w.old)
		if err := os.Remove(old); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old, []byte("#!/bin/sh\n"+slow+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := w.goBack(ctx, "planted"); !strings.Contains(err.Error(), w.old+" is current again") {
			t.Fatal(err)
		}
		return
	}
	_, h, b, sha := newBrain(t)
	h.broken[sha] = true
	b.Docker = func(c context.Context, args ...string) (string, error) {
		out, err := h.docker(c, args...)
		if err == nil && slices.Contains(args, "up") {
			if out, err = output(command(c, "/bin/sh", "-c", slow)); err != nil {
				h.down = true
			}
		}
		return out, err
	}
	if _, err := b.Run(ctx); err == nil || !strings.Contains(err.Error(), "runs again") {
		t.Fatal(err)
	}
}

// ULT-C3 L1: an impatient Ctrl-C while the old version is being put back
// leaves the brain up, and the rollback done.
func TestCtrlCDuringAGoBack(t *testing.T) {
	for _, of := range []string{"brain", "edge"} {
		t.Run(of, func(t *testing.T) {
			mark := filepath.Join(t.TempDir(), "mark")
			cmd := exec.Command(os.Args[0], "-test.run", "^TestCtrlCChild$")
			cmd.Env = append(os.Environ(), "CTRLC_MARK="+mark, "CTRLC_OF="+of)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var out strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(mark); err == nil {
					break
				}
				if time.Now().After(end) {
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					t.Fatalf("no go-back began\n%s", out.String())
				}
			}
			for range 2 {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) // Wait says whether it held
				time.Sleep(50 * time.Millisecond)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
		})
	}
}
