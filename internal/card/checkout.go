package card

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// privateFlags pin the settings a repository could turn against its reader.
// core.commitGraph: a commit-graph file names each commit's tree and
// parents, and git believes it over the commit object. Only a checked run
// can leave one, or a replace ref, in a repository made here.
var privateFlags = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.commitGraph=false",
	"-c", "core.attributesFile=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "advice.detachedHead=false"}

// gitOpts is what one privateGit call is allowed on top of the pins.
type gitOpts struct {
	protocols  string // what a fetch may use, GIT_ALLOW_PROTOCOL's form; empty allows none
	index      string // GIT_INDEX_FILE
	userConfig bool   // the user's and the system's git config, for a remote's credentials
}

// PrivateGit is git for a repository its caller made itself (this package's
// gate checkout, the installer's), not yet started. The flags above are its
// whole config: no system or global file and no inherited GIT_* reaches it,
// so no filter driver, hook or credential helper is defined. Replace refs
// are off. A fetch may use protocols only (GIT_ALLOW_PROTOCOL's form).
func PrivateGit(ctx context.Context, dir, protocols string, args ...string) (*exec.Cmd, error) {
	return privateCmd(ctx, dir, gitOpts{protocols: protocols}, args...)
}

func privateCmd(ctx context.Context, dir string, o gitOpts, args ...string) (*exec.Cmd, error) {
	bin, err := gitExe()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, append(slices.Clone(privateFlags), args...)...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if !o.userConfig {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	}
	cmd.Env = append(cmd.Env, "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL="+o.protocols)
	if o.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+o.index)
	}
	return cmd, nil
}

// privateGit runs one, never in a repository above dir.
func privateGit(ctx context.Context, dir string, o gitOpts, args ...string) (string, error) {
	cmd, err := privateCmd(ctx, dir, o, args...)
	if err != nil {
		return "", err
	}
	cmd.WaitDelay = time.Second
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		msg, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		err = fmt.Errorf("git %s: %w: %s", args[0], err, msg)
	}
	return strings.TrimRight(string(out), "\n"), err
}

// asCommitted makes git write and compare each file in
// the bytes of its commit: a .gitattributes in the commit could name another
// encoding for one, and status would call it unchanged. This file goes before
// that one.
func asCommitted(gitDir string) error {
	info := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(info, "attributes"), []byte("* !working-tree-encoding\n"), 0o600)
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Checkout makes dst a repository of its own holding one commit, sha,
// fetched from the repository of the work tree at top, and checks it out in
// the commit's own bytes. Whatever dst was is removed first. Nothing the
// writer keeps outside the commit comes along: index flags, excludes, config,
// hooks, filter drivers, replace refs, grafts. The fetch names each object by
// the hash of the bytes it received, so the files are the ones sha names or
// the fetch fails. Submodules are not populated and there is no history
// (depth 1).
func Checkout(ctx context.Context, top, sha, dst string) error {
	if !fullSHA.MatchString(sha) || !filepath.IsAbs(top) || !filepath.IsAbs(dst) {
		return errors.New("checkout: want absolute paths and a full commit id")
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	if _, err := privateGit(ctx, dst, gitOpts{}, "init", "-q", "--template=", "--initial-branch=gate", "."); err != nil {
		return err
	}
	if err := asCommitted(filepath.Join(dst, ".git")); err != nil {
		return err
	}
	for _, step := range []struct {
		protocols string
		args      []string
	}{
		{"file",
			[]string{"fetch", "-q", "--depth=1", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", top, sha}},
		{"", []string{"checkout", "-q", "--detach", sha}},
	} {
		if _, err := privateGit(ctx, dst, gitOpts{protocols: step.protocols}, step.args...); err != nil {
			return err
		}
	}
	if why, err := CheckoutIntact(ctx, top, dst, sha); err != nil || why != "" {
		return fmt.Errorf("checkout of %.12s: %s %v", sha, why, err)
	}
	return nil
}

// Why a checkout is no longer its commit.
const (
	CheckoutHeadMoved = "the head moved during the run"
	CheckoutChanged   = "the checkout changed during the run"
)

// CheckoutIntact reports why the checkout at dst no longer is sha, or "":
// HEAD is sha and every tracked file is as committed. Nothing in dst's own
// git dir is the judge, since the check could write there (a filter driver
// in its config hides an edit from git): the files are read from a second
// repository made here beside dst, which fetches sha from top again and
// holds no config but ours. Files the run added are not looked at.
func CheckoutIntact(ctx context.Context, top, dst, sha string) (string, error) {
	if head, err := privateGit(ctx, dst, gitOpts{}, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil || head != sha {
		return CheckoutHeadMoved, nil
	}
	proof := dst + ".proof"
	defer os.RemoveAll(proof)
	if err := os.RemoveAll(proof); err != nil {
		return "", err
	}
	if err := os.Mkdir(proof, 0o700); err != nil {
		return "", err
	}
	if _, err := privateGit(ctx, proof, gitOpts{}, "init", "-q", "--bare", "--template=", "."); err != nil {
		return "", err
	}
	if err := asCommitted(proof); err != nil {
		return "", err
	}
	if _, err := privateGit(ctx, proof, gitOpts{protocols: "file"}, "fetch", "-q", "--depth=1", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", top, sha); err != nil {
		return "", err
	}
	// status reads the index against HEAD too: an unborn one makes every file new.
	if _, err := privateGit(ctx, proof, gitOpts{}, "update-ref", "--no-deref", "HEAD", sha); err != nil {
		return "", err
	}
	o, at := gitOpts{index: filepath.Join(proof, "index")}, []string{"--git-dir=" + proof, "--work-tree=" + dst}
	if _, err := privateGit(ctx, dst, o, append(slices.Clone(at), "read-tree", sha)...); err != nil {
		return "", err
	}
	st, err := privateGit(ctx, dst, o, append(slices.Clone(at), "status", "--porcelain", "--untracked-files=no")...)
	if err != nil {
		return "", err
	}
	if st != "" {
		return CheckoutChanged, nil
	}
	return "", nil
}
