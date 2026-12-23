package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Installer builds main of the repository at From and makes it current once
// Check passes. Nothing before the swap touches a link.
type Installer struct {
	Layout
	From    string
	Check   func(ctx context.Context, bin, sha string) (hookP95 time.Duration, err error)
	Restart func(ctx context.Context) error // the agent daemon, after a swap
	// BeforeSwap may still refuse sha, with the versions as they stand.
	BeforeSwap func(ctx context.Context, sha string) error
	// Swapped is called when current names the new version, swap lock held.
	Swapped func()
	Out     io.Writer
}

// Run returns the installed sha. On an error before the swap, current is
// untouched; an error after it says so.
func (in Installer) Run(ctx context.Context) (string, error) {
	release, err := in.lock("install.lock", 0)
	if err != nil {
		return "", err
	}
	defer release()
	sha, err := mainSHA(ctx, in.From)
	if err != nil {
		return "", err
	}
	if _, err := in.binPlain(); err != nil {
		return "", err
	}
	for _, d := range []string{in.staging(), in.src()} {
		if err := os.RemoveAll(d); err != nil {
			return "", err
		}
		defer os.RemoveAll(d)
	}
	bin, m, err := in.obtain(ctx, sha)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(in.Out, "checks on %s\n", sha)
	if m.HookP95, err = in.Check(ctx, bin, sha); err != nil {
		return "", fmt.Errorf("%s is not installed: %w", sha, err)
	}
	in.did("checked")
	if in.BeforeSwap != nil {
		if err := in.BeforeSwap(ctx, sha); err != nil {
			return "", fmt.Errorf("%s is not installed: %w", sha, err)
		}
	}
	if err := in.swapTo(m); err != nil {
		return "", err
	}
	if in.Restart != nil {
		if err := in.Restart(ctx); err != nil {
			return sha, fmt.Errorf("%s is current, but the agent daemon still runs the old binary: %w", sha, err)
		}
	}
	return sha, nil
}

// obtain returns the binary to check: the version already on disk, or a
// fresh build in the staging folder, with the manifest that will seal it.
func (in Installer) obtain(ctx context.Context, sha string) (string, *Manifest, error) {
	if _, err := os.Lstat(in.dir(sha)); err == nil {
		broken := in.intact(sha)
		if broken == nil {
			fmt.Fprintf(in.Out, "%s is already built\n", sha)
			if m, err := in.manifest(sha); err == nil && m.Red != "" {
				fmt.Fprintf(in.Out, "a watch took it back before: %s\n", m.Red)
			}
			return in.Binary(sha), &Manifest{ID: sha}, nil
		}
		cur, err := in.Current()
		if err != nil {
			return "", nil, err
		}
		prev, err := in.Previous()
		if err != nil {
			return "", nil, err
		}
		if sha == cur || sha == prev {
			return "", nil, fmt.Errorf("%w, and it is in use: roll back or install another commit", broken)
		}
		if err := os.RemoveAll(in.dir(sha)); err != nil {
			return "", nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", nil, err
	}
	built := time.Now().UTC().Truncate(time.Second)
	if err := in.export(ctx, sha); err != nil {
		return "", nil, err
	}
	if err := os.Mkdir(in.staging(), 0o755); err != nil {
		return "", nil, err
	}
	bin := filepath.Join(in.staging(), binName)
	fmt.Fprintf(in.Out, "building %s\n", sha)
	cmd := goBuild(ctx, "-trimpath", "-buildvcs=false", "-ldflags",
		"-X main.version="+sha+" -X main.buildTime="+built.Format(time.RFC3339)+" -X main.dirty=false", "-o", bin, "./cmd/ultron")
	cmd.Dir = in.src()
	if _, err := output(cmd); err != nil {
		return "", nil, fmt.Errorf("build %s: %w", sha, err)
	}
	// Read-only: a cp onto the installed path must not write through the link
	// into a version.
	if err := os.Chmod(bin, 0o555); err != nil {
		return "", nil, err
	}
	if err := syncPath(bin); err != nil { // current must not name a file a power cut truncates
		return "", nil, err
	}
	sum, err := fileSum(bin)
	if err != nil {
		return "", nil, err
	}
	in.did("built")
	return bin, &Manifest{ID: sha, Built: built, SHA256: sum}, nil
}

func (in Installer) swapTo(m *Manifest) error {
	release, err := in.lock("swap.lock", swapWait)
	if err != nil {
		return err
	}
	defer release()
	if m.SHA256 != "" {
		if err := in.seal(in.staging(), *m); err != nil {
			return err
		}
		in.did("sealed")
	} else if err := in.setRed(m.ID, ""); err != nil { // installed again on purpose, and its checks passed
		return err
	}
	if err := in.promote(m.ID); err != nil {
		return err
	}
	if in.Swapped != nil {
		in.Swapped()
	}
	gone, err := in.prune()
	if err != nil { // the new version is in place: old ones left over fail nothing
		fmt.Fprintf(in.Out, "old versions not removed: %v\n", err)
	}
	for _, id := range gone {
		fmt.Fprintf(in.Out, "removed %s\n", id)
	}
	return nil
}

// export writes the commit's tree to src: no index, no work tree, so an
// edited or dirty checkout cannot reach the build.
func (in Installer) export(ctx context.Context, sha string) error {
	if err := checkout(ctx, in.From, sha, in.src()); err != nil {
		return err
	}
	in.did("exported")
	return nil
}

func mainSHA(ctx context.Context, repo string) (string, error) {
	sha, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/main^{commit}")
	if err != nil {
		return "", fmt.Errorf("no main branch in %s: %w", repo, err)
	}
	return sha, nil
}

// command runs name in a process group of its own: a Ctrl-C in the terminal
// reaches only this process, and never cuts a go-back's child. A cancelled
// ctx kills the whole group.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return grouped(exec.CommandContext(ctx, name, args...))
}

// grouped gives a CommandContext command its own process group.
func grouped(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) { // EPERM: only a zombie is left
		return os.ErrProcessDone
	}
	return err
}

// output runs cmd and returns its trimmed stdout; an error carries the tail
// of what the command printed.
func output(cmd *exec.Cmd) (string, error) {
	var out, all strings.Builder
	cmd.Stdout, cmd.Stderr = io.MultiWriter(&out, &all), &all
	err := cmd.Run()
	if err != nil {
		tail := strings.TrimSpace(all.String())
		if n := len(tail) - 2000; n > 0 {
			tail = "..." + strings.ToValidUTF8(tail[n:], "")
		}
		return "", fmt.Errorf("%s: %w\n%s", filepath.Base(cmd.Path), err, tail)
	}
	return strings.TrimSpace(out.String()), nil
}
