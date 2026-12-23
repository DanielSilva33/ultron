// Package card builds the resume card of an agent run: events
// and totals from the brain, git state and the WIP snapshot from the host.
package card

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Commit is one `git log --format='%h %s'` line.
type Commit struct{ SHA, Subject string }

// Git is a worktree's state as the card shows it. Err is set, and nothing
// else, when the cwd is gone or not a repository.
type Git struct {
	Err     string
	Branch  string // the default branch the base came from; empty when none was found
	Base    string // short sha
	Head    string // short sha; empty before the first commit
	Commits []Commit
	Dirty   []string // `git status --porcelain` lines
}

// ReadGit reads the state of dir, a work tree's top as a real path that
// resolveDir confined to l's roots. The
// base is the merge-base of HEAD with the default branch (see
// DefaultBranch); the commits are `git log base..HEAD`.
func ReadGit(ctx context.Context, dir string, l Local) Git {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return Git{Err: "cwd gone"}
	}
	if err := stillTop(ctx, dir, l); err != nil {
		return Git{Err: err.Error()}
	}
	var g Git
	g.Head, _ = git(ctx, dir, nil, "rev-parse", "--short", "-q", "--verify", "HEAD")
	if g.Head != "" {
		if g.Branch = DefaultBranch(ctx, dir); g.Branch != "" {
			g.Base, _ = git(ctx, dir, nil, "merge-base", "--end-of-options", "HEAD", g.Branch)
		}
		if g.Base != "" {
			g.Base, _ = git(ctx, dir, nil, "rev-parse", "--short", "--end-of-options", g.Base)
			log, _ := git(ctx, dir, nil, "log", "--format=%h %s", "--end-of-options", g.Base+"..HEAD")
			for _, l := range lines(log) {
				sha, subj, _ := strings.Cut(l, " ")
				g.Commits = append(g.Commits, Commit{sha, subj})
			}
		}
	}
	st, err := git(ctx, dir, nil, "status", "--porcelain")
	if err != nil {
		return Git{Err: "git status failed"}
	}
	g.Dirty = lines(st)
	return g
}

// DefaultBranch is the branch origin/HEAD names (the local branch of that
// name when it exists, else the remote-tracking one), else a local main,
// else a local master, else "".
func DefaultBranch(ctx context.Context, dir string) string {
	if ref, err := git(ctx, dir, nil, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		if local := strings.TrimPrefix(ref, "origin/"); hasRef(ctx, dir, "refs/heads/"+local) {
			return local
		}
		return ref
	}
	for _, b := range []string{"main", "master"} {
		if hasRef(ctx, dir, "refs/heads/"+b) {
			return b
		}
	}
	return ""
}

var runRefRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

// WIPRef is the local ref a run's snapshot lives under. It is never pushed.
func WIPRef(run string) (string, error) {
	if !runRefRe.MatchString(run) || strings.Contains(run, "..") || strings.HasSuffix(run, ".lock") || strings.HasSuffix(run, ".") {
		return "", fmt.Errorf("run id %q cannot name a ref", run)
	}
	return "refs/wip/" + run, nil
}

// Snapshot commits dir's tracked and untracked files (minus ignored ones)
// to refs/wip/<run> through a temporary index: the real index, the tree and
// HEAD are never written. An unchanged tree on an unchanged HEAD keeps the
// existing commit. dir is as for ReadGit. It returns the
// snapshot's short sha.
func Snapshot(ctx context.Context, dir, run string, l Local) (string, error) {
	ref, err := WIPRef(run)
	if err != nil {
		return "", err
	}
	if err := stillTop(ctx, dir, l); err != nil {
		return "", err
	}
	top := dir
	// A symref wip ref would move its target (main) onto the snapshot.
	if _, err := git(ctx, top, nil, "symbolic-ref", "-q", ref); err == nil {
		return "", fmt.Errorf("refused: %s is a symbolic ref", ref)
	}
	tmp, err := os.MkdirTemp("", "ultron-wip-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	// Seeding from the real index keeps its stat cache, so add only hashes
	// what changed. A missing real index (no commit yet) starts empty.
	if real, err := git(ctx, top, nil, "rev-parse", "--path-format=absolute", "--git-path", "index"); err == nil {
		if err := copyFile(real, index); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := git(ctx, top, env, "add", "-A"); err != nil {
		return "", fmt.Errorf("snapshot add: %w", err)
	}
	tree, err := git(ctx, top, env, "write-tree")
	if err != nil {
		return "", fmt.Errorf("snapshot tree: %w", err)
	}
	head, _ := git(ctx, top, nil, "rev-parse", "-q", "--verify", "HEAD")
	if old, err := git(ctx, top, nil, "rev-parse", "-q", "--verify", ref+"^{commit}"); err == nil {
		oldTree, _ := git(ctx, top, nil, "rev-parse", "--verify", "--end-of-options", old+"^{tree}")
		oldParent, _ := git(ctx, top, nil, "rev-parse", "-q", "--verify", "--end-of-options", old+"^")
		if oldTree == tree && oldParent == head {
			return git(ctx, top, nil, "rev-parse", "--short", old)
		}
	}
	args := []string{"commit-tree", "--no-gpg-sign", tree, "-m", "wip " + run}
	if head != "" {
		args = append(args, "-p", head)
	}
	id := []string{"GIT_AUTHOR_NAME=ultron", "GIT_AUTHOR_EMAIL=ultron@localhost", "GIT_COMMITTER_NAME=ultron", "GIT_COMMITTER_EMAIL=ultron@localhost"}
	commit, err := git(ctx, top, id, args...)
	if err != nil {
		return "", fmt.Errorf("snapshot commit: %w", err)
	}
	if err := stillTop(ctx, top, l); err != nil {
		return "", err
	}
	if _, err := git(ctx, top, nil, "update-ref", "-m", "ultron card", "--no-deref", ref, commit); err != nil {
		return "", fmt.Errorf("snapshot ref: %w", err)
	}
	return git(ctx, top, nil, "rev-parse", "--short", commit)
}

var errMoved = errors.New("refused: the work tree moved")

// stillTop re-checks what resolveDir found: dir is still its work tree's
// top and its git dirs are still confined (see gitDirsConfined). An
// ancestor swapped for a symlink, or a .git file rewritten, since would send
// git into another repository. This narrows the race, it does not close it
// (see docs/operations.md#resume-a-killed-run).
func stillTop(ctx context.Context, dir string, l Local) error {
	out, err := git(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	ls := lines(out)
	if err != nil || len(ls) != 3 {
		return errors.New("not a git repository")
	}
	if real, err := filepath.EvalSymlinks(ls[0]); err != nil || real != dir {
		return errMoved
	}
	return gitDirsConfined(dir, ls[1], ls[2], l)
}

// gitDirsConfined holds top's git dirs to the roots: a .git file can name a
// repository anywhere, and the snapshot writes its objects and ref there.
// A git dir inside the top is its own common dir: git honours a commondir
// file in any git dir, and the agent writes this one. A git dir outside the
// top is a linked worktree's only when it sits in <common>/worktrees and
// its gitdir back-pointer names top/.git; a .git file naming another work
// tree's repository has none.
func gitDirsConfined(top, gitDir, common string, l Local) error {
	var real [2]string
	for i, g := range []string{gitDir, common} {
		r, err := filepath.EvalSymlinks(g)
		if err != nil || !underRoots(r, l) {
			return fmt.Errorf("refused git dir %s: outside the configured roots", g)
		}
		real[i] = r
	}
	notOurs := fmt.Errorf("refused git dir %s: not this work tree's", gitDir)
	if within(real[0], top) {
		if real[1] != real[0] {
			return notOurs
		}
		return nil
	}
	if filepath.Dir(real[0]) != filepath.Join(real[1], "worktrees") {
		return notOurs
	}
	b, err := os.ReadFile(filepath.Join(real[0], "gitdir"))
	back := strings.TrimSuffix(string(b), "\n")
	if err == nil && !filepath.IsAbs(back) {
		back = filepath.Join(real[0], back)
	}
	want, err2 := filepath.EvalSymlinks(filepath.Join(top, ".git"))
	if got, err3 := filepath.EvalSymlinks(back); err != nil || err2 != nil || err3 != nil || got != want {
		return notOurs
	}
	return nil
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// gitBin, when set, is the git the card runs (tests stand in a stub);
// else gitPath, resolved from PATH once per process.
var (
	gitBin  string
	gitPath = sync.OnceValues(lookGit)
)

// lookGit refuses a git that PATH resolves relative to the cwd (a "." or
// relative entry): the cwd may be an agent's work tree.
func lookGit() (string, error) {
	p, err := exec.LookPath("git")
	if err == nil && !filepath.IsAbs(p) {
		err = errors.New("relative path " + p)
	}
	if err != nil {
		return "", fmt.Errorf("no absolute git on PATH: %w", err)
	}
	return p, nil
}

func gitExe() (string, error) {
	if gitBin != "" {
		return gitBin, nil
	}
	return gitPath()
}

// hardened turns off what a repository's own config would run: an
// fsmonitor daemon, hooks (add fires post-index-change, update-ref
// reference-transaction), gpg.program verifying signatures on log (the
// snapshot's commit-tree passes --no-gpg-sign) and, with GIT_NO_LAZY_FETCH,
// a partial clone's lazy fetch of a missing object (core.sshCommand, a
// remote helper). The repo's protocol.<name>.allow outranks
// protocol.allow=never; an empty GIT_ALLOW_PROTOCOL outranks every config.
// --no-optional-locks keeps status from writing the real index.
// Clean/smudge filters still run: see docs/operations.md#resume-a-killed-run.
var hardened = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "log.showSignature=false", "-c", "protocol.allow=never", "--no-optional-locks"}

func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	out, err := gitRaw(ctx, dir, env, args...)
	return strings.TrimRight(string(out), "\n"), err
}

// HeadCommit returns the top of the work tree holding dir and the raw bytes
// of its HEAD commit object: a memory source, whose sha the brain derives.
func HeadCommit(ctx context.Context, dir string) (top string, commit []byte, err error) {
	top, err = git(ctx, dir, []string{"GIT_CEILING_DIRECTORIES="}, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return "", nil, errors.New("not a git work tree")
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", nil, err
	}
	commit, err = gitRaw(ctx, top, nil, "cat-file", "commit", "HEAD")
	if err != nil {
		return "", nil, errors.New("no HEAD commit")
	}
	return top, commit, nil
}

func gitRaw(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	bin, err := gitExe()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, append(hardened[:len(hardened):len(hardened)], args...)...)
	// A child holding stdout (a filter) must not outlive the kill.
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	// No inherited GIT_* reaches git (a git hook exports GIT_DIR, and
	// GIT_CONFIG_*, GIT_NAMESPACE or GIT_ALTERNATE_OBJECT_DIRECTORIES
	// redirect it too): the only ones it sees are ours.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	// dir is a work tree's top (resolveDir): discovery never climbs out of
	// it. env can widen this for the top lookup itself (the last value wins).
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	cmd.Env = append(cmd.Env, env...)
	return cmd.Output()
}

func hasRef(ctx context.Context, dir, ref string) bool {
	_, err := git(ctx, dir, nil, "rev-parse", "-q", "--verify", ref)
	return err == nil
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
