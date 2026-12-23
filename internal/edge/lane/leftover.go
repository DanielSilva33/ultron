package lane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Sweep kills what a session left behind in a group of its own: every
// process of this user whose current folder is dir or inside it. A child
// that moved to another folder is not found. It ends when a look finds
// nothing, and an error means something may still write there.
func Sweep(ctx context.Context, dir string) (killed int, err error) {
	real, err := filepath.Abs(dir)
	if err == nil {
		real, err = filepath.EvalSymlinks(real)
	}
	if err != nil {
		return 0, err
	}
	for range 10 {
		pids, err := inside(ctx, real)
		if err != nil {
			return killed, fmt.Errorf("sweep: %w", err)
		}
		if len(pids) == 0 {
			return killed, nil
		}
		for _, pid := range pids {
			if pid == os.Getpid() || pid == os.Getppid() {
				return killed, fmt.Errorf("sweep: this command was started from inside %s: run it from another folder", dir)
			}
		}
		for _, pid := range pids {
			if syscall.Kill(pid, syscall.SIGKILL) == nil {
				killed++
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return killed, fmt.Errorf("sweep: processes in %s come back as they are killed", dir)
}

// inside lists this user's processes whose current folder is under real.
func inside(ctx context.Context, real string) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-w", "-a", "-u", strconv.Itoa(os.Getuid()), "-d", "cwd", "-Fpn")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	// It exits 1 when one process could not be read, with the rest listed.
	if ee := (*exec.ExitError)(nil); err != nil && (!errors.As(err, &ee) || ee.ExitCode() != 1 || len(out) == 0) {
		return nil, err
	}
	var pids []int
	pid := 0
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(l, "p"); ok {
			pid, _ = strconv.Atoi(v)
		} else if v, ok := strings.CutPrefix(l, "n"); ok && pid > 1 && strings.HasPrefix(v+"/", real+"/") {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
