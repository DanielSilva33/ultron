package fence

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const sandboxExec = "/usr/bin/sandbox-exec"

// killAfter is how long a group has to end after its SIGTERM.
const killAfter = 5 * time.Second

// Command is argv under the fence, in s.Dir, with s.Env and nothing else.
// It makes the start's own folders, which must not exist yet: a start never
// inherits a home. The process leads its own session and group; cancelling ctx ends the
// group.
func (s Spec) Command(ctx context.Context, login string, argv ...string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, errors.New("fence: no command")
	}
	profile, err := s.Profile()
	if err != nil {
		return nil, err
	}
	return s.command(ctx, profile, login, argv)
}

// closeInherited keeps the files this process was started with out of the
// fence: Seatbelt judges an open, not a read, so a descriptor that crosses
// over is a file the profile never saw. Go's own are close-on-exec already.
func closeInherited() error {
	fds, err := os.ReadDir("/dev/fd")
	if err != nil {
		return err
	}
	for _, e := range fds {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
	return nil
}

func (s Spec) command(ctx context.Context, profile, login string, argv []string) (*exec.Cmd, error) {
	if err := os.Mkdir(s.Run, 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{s.FakeHome(), s.Temp(), s.ClaudeHome()} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(s.Cache, 0o700); err != nil {
		return nil, err
	}
	if err := closeInherited(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, sandboxExec, append([]string{"-p", profile, "--"}, argv...)...)
	cmd.Dir, cmd.Env = s.Dir, s.Env(login)
	// A session of its own: the caller's terminal is not its to drive.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killAfter
	return cmd, nil
}
