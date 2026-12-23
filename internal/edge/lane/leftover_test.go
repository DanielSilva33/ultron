package lane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// TestSweepFindsWhatLeftTheGroup: a child in a session of its own dies, one
// in a folder whose name only starts the same does not.
func TestSweepFindsWhatLeftTheGroup(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("lsof's place is macOS's")
	}
	base := t.TempDir()
	start := func(dir string) *exec.Cmd {
		dir = filepath.Join(base, dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sleep", "60")
		cmd.Dir, cmd.SysProcAttr = dir, &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = cmd.Wait() }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd
	}
	left, spared := start("demo-app/work/DEMO-1"), start("demo-app-2")
	n, err := Sweep(context.Background(), filepath.Join(base, "demo-app"))
	if err != nil || n != 1 || !gone(left.Process.Pid) {
		t.Errorf("killed %d (%v), the leftover is gone: %v; want 1 and gone", n, err, gone(left.Process.Pid))
	}
	if Born(spared.Process.Pid) == "" {
		t.Error("a process of another folder was killed")
	}
	if n, err := Sweep(context.Background(), filepath.Join(base, "demo-app")); n != 0 || err != nil {
		t.Errorf("a second sweep: %d (%v)", n, err)
	}
	t.Chdir(filepath.Join(base, "demo-app"))
	if _, err := Sweep(context.Background(), "."); err == nil || !strings.Contains(err.Error(), "started from inside") {
		t.Errorf("from inside: got %v", err)
	}
}
