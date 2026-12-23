// Package lane moves a worker's commits into a project's main branch.
// A worker writes in a clone of its own; what it made comes back
// as a bundle file, and no git here ever runs inside that clone.
package lane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
)

const (
	bundleMax = 512 << 20
	rangeMax  = 200 // commits one item may bring
)

var (
	ErrMoved = errors.New("main moved since the merge was made")
	ErrBusy  = errors.New("the main checkout is not ready")
)

// RefusedError is a head the lane does not take, for what its writer did.
type RefusedError struct {
	Why  string
	List []string // each reason of a send, when there may be several
}

func (e *RefusedError) Error() string { return e.Why }

func refused(format string, args ...any) error {
	return &RefusedError{Why: fmt.Sprintf(format, args...)}
}

// ConflictError is a head that does not merge with main.
type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string { return fmt.Sprintf("conflicts with main in %q", e.Files) }

// Repo is the project's main checkout. Name and Email are its owner's: every
// commit that lands carries them.
type Repo struct {
	Path, Main, Name, Email string
	// Login reads the lane's own Claude token, "" for none: no head may hold
	// it. Nil: there is none to look for.
	Login func() (string, error)
	// Public is set when what lands is published: no head may then name this
	// Mac either. It is judged here, where its writer can still mend it.
	Public *Machine
	// Coauthor is `Name <address>`, "" for none. The lane writes it as the last
	// line of each commit it makes of a session's; no other credit lands.
	Coauthor string
}

const coauthored = "Co-Authored-By: "

// withCoauthor is a session's message with the lane's one trailer.
func (r Repo) withCoauthor(message []byte) []byte {
	if r.Coauthor == "" {
		return message
	}
	return fmt.Appendf(nil, "%s\n\n%s%s\n", bytes.TrimRight(message, "\n"), coauthored, r.Coauthor)
}

// ownWords is a message without the lane's trailer, if that is what ends it.
func (r Repo) ownWords(message string) string {
	if r.Coauthor == "" {
		return message
	}
	return strings.TrimSuffix(strings.TrimRight(message, "\n"), "\n\n"+coauthored+r.Coauthor)
}

// Open resolves the checkout and reads its owner. A repository with a remote
// is refused: a push from it could deploy.
func Open(ctx context.Context, path, main string) (Repo, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Repo{}, err
	}
	r := Repo{Path: real, Main: main}
	if _, err = run(ctx, real, nil, "rev-parse", "--show-toplevel"); err != nil {
		return Repo{}, fmt.Errorf("%s is not the top of a git work tree", path)
	}
	switch out, err := run(ctx, real, nil, "remote"); {
	case err != nil:
		return Repo{}, err
	case out != "":
		return Repo{}, fmt.Errorf("%s has a remote: the lane lands only in a local repository", path)
	}
	for key, dst := range map[string]*string{"user.name": &r.Name, "user.email": &r.Email} {
		if *dst, err = ownerConfig(ctx, real, key); err != nil || *dst == "" {
			return Repo{}, fmt.Errorf("%s: git config has no %s", path, key)
		}
	}
	return r, nil
}

// gitCall bounds one git: a landing that hangs ends, and main has not moved.
var gitCall = 5 * time.Minute

// run is card's private git: no user or system config, no hook, no fsmonitor.
// A path is a name to it, never a pattern: a worker picks some.
func run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return feed(ctx, dir, env, nil, args...)
}

// feed is run with in as what git reads.
func feed(ctx context.Context, dir string, env []string, in io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCall)
	defer cancel()
	cmd, err := card.PrivateGit(ctx, dir, "file", args...)
	if err != nil {
		return "", err
	}
	cmd.Env = append(append(cmd.Env, "GIT_LITERAL_PATHSPECS=1", "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir)), env...)
	cmd.Stdin = in
	return output(ctx, cmd, args)
}

func output(ctx context.Context, cmd *exec.Cmd, args []string) (string, error) {
	// TERM first: git then removes the lock files it holds.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil { // no exit code to read: it was stopped
		return "", fmt.Errorf("git %s was stopped: %w", args[0], ctx.Err())
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		msg, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		err = fmt.Errorf("git %s: %w: %s", args[0], err, msg)
	}
	return strings.TrimRight(string(out), "\n"), err
}

// ownerConfig reads one key with the user's own config, which run leaves out.
func ownerConfig(ctx context.Context, dir, key string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCall)
	defer cancel()
	args := []string{"config", "--get", key}
	cmd, err := card.PrivateGit(ctx, dir, "", args...)
	if err != nil {
		return "", err
	}
	kept := cmd.Env[:0]
	for _, kv := range cmd.Env {
		if !strings.HasPrefix(kv, "GIT_CONFIG_") {
			kept = append(kept, kv)
		}
	}
	cmd.Env = kept
	return output(ctx, cmd, args)
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func (r Repo) tip(ctx context.Context) (string, error) {
	return run(ctx, r.Path, nil, "rev-parse", "--verify", "-q", "refs/heads/"+r.Main+"^{commit}")
}

// Check is the check script on main as a writer runs it: npm ci has no
// registry behind its fence, so the script is told to skip it when it can.
// "" when main has no such script.
func (r Repo) Check(ctx context.Context) (string, error) {
	const path = "scripts/check.sh"
	if at, err := run(ctx, r.Path, nil, "ls-tree", "--name-only", "refs/heads/"+r.Main, "--", path); err != nil || at == "" {
		return "", err
	}
	text, err := run(ctx, r.Path, nil, "show", "refs/heads/"+r.Main+":"+path)
	if strings.Contains(text, "--skip-npm-ci") {
		return path + " --skip-npm-ci", err
	}
	return path, err
}

func ancestor(ctx context.Context, dir, a, b string) (bool, error) {
	_, err := run(ctx, dir, nil, "merge-base", "--is-ancestor", a, b)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func branchOf(item string) string { return "item/" + item }

// Ref is where a fetched head of item waits in the project's repository.
func Ref(item string) string { return "refs/lane/" + item }

// Clone makes dst a repository for one worker: main's history copied, never
// hard-linked, a branch for the item, no remote, the owner's name on commits.
func (r Repo) Clone(ctx context.Context, item, dst string) error {
	if !ident.IsItemID(item) || !filepath.IsAbs(dst) {
		return errors.New("clone: want an item id and an absolute path")
	}
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clone: %s is already there", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if _, err := run(ctx, filepath.Dir(dst), nil, "clone", "-q", "--no-local", "--no-tags", "--single-branch", "--template=",
		"--branch", r.Main, "--", r.Path, dst); err != nil {
		return err
	}
	for _, args := range [][]string{{"checkout", "-q", "-b", branchOf(item)}, {"remote", "remove", "origin"},
		{"config", "user.name", r.Name}, {"config", "user.email", r.Email}, {"config", "commit.gpgSign", "false"}} {
		if _, err := run(ctx, dst, nil, args...); err != nil {
			return err
		}
	}
	return nil
}

// Fetch is Take for a caller that needs only the lane's head.
func (r Repo) Fetch(ctx context.Context, item, bundle string, known ...string) (head string, err error) {
	t, err := r.Take(ctx, item, bundle, known...)
	return t.Head, err
}

// Take reads the item's branch out of a bundle the worker's side wrote,
// writes its commits again (rebuild) and leaves the last at Ref(item). The
// bundle is copied first and read in a throwaway repository, and what the
// lane writes goes to a second one: no object of a session ever enters the
// project's, and neither does a range that is refused. known are addresses a
// head may name whatever they look like; main's are too.
func (r Repo) Take(ctx context.Context, item, bundle string, known ...string) (t Taken, err error) {
	if !ident.IsItemID(item) {
		return t, errors.New("take: want an item id")
	}
	dir, err := os.MkdirTemp("", "ultron-lane-")
	if err != nil {
		return t, err
	}
	defer os.RemoveAll(dir)
	file, in, out := filepath.Join(dir, "in.bundle"), filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err = copyRegular(bundle, file); err != nil {
		return t, fmt.Errorf("bundle: %w", err)
	}
	tip, err := r.tip(ctx)
	if err != nil {
		return t, err
	}
	if err = errors.Join(r.scratch(ctx, in), r.scratch(ctx, out)); err != nil {
		return t, err
	}
	if _, err = run(ctx, in, nil, "fetch", "-q", "--no-tags", "--no-write-fetch-head", file,
		"+refs/heads/"+branchOf(item)+":refs/heads/in"); err != nil {
		return t, err
	}
	if t.From, err = run(ctx, in, nil, "rev-parse", "--verify", "-q", "refs/heads/in^{commit}"); err != nil {
		return t, err
	}
	head, was, err := r.rebuild(ctx, in, out, tip, t.From)
	if err != nil {
		return t, err
	}
	login := ""
	if r.Login != nil {
		if login, err = r.Login(); err != nil {
			return t, fmt.Errorf("the lane's login, which no head may hold: %w", err)
		}
	}
	mains, err := r.spelled(ctx, tip)
	if err != nil {
		return t, err
	}
	hits, err := r.secretIn(ctx, out, tip, head, login, append(mains, known...)...)
	if err != nil {
		return t, err
	}
	if len(hits) > 0 {
		for i := range hits { // the writer knows its own commits, not the lane's
			hits[i].commit = was[hits[i].commit]
		}
		return t, refused("%s", toWriter(hits))
	}
	if _, err = run(ctx, out, nil, "update-ref", "--no-deref", "refs/heads/out", head); err != nil {
		return t, err
	}
	// Between two repositories git checks every object it copies (fsck).
	if _, err = run(ctx, r.Path, nil, "-c", "fetch.fsckObjects=true", "fetch", "-q", "--no-tags", "--no-write-fetch-head",
		"--no-auto-maintenance", out, "+refs/heads/out:"+Ref(item)); err != nil {
		return t, err
	}
	t.Head, t.Names = head, map[string]string{}
	for sha, from := range was {
		t.Names[sha[:nameLen]] = from[:nameLen]
	}
	return t, nil
}

const nameLen = 12

var commitWord = regexp.MustCompile(`\b[0-9a-f]{7,64}\b`)

// inClone is text with the lane's commits under the names their writer's clone
// has: a gate and a reviewer see only the lane's.
func inClone(text string, names map[string]string) string {
	return commitWord.ReplaceAllStringFunc(text, func(w string) string {
		for sha, from := range names {
			if n := min(len(w), nameLen); w[:n] == sha[:n] {
				return from
			}
		}
		return w
	})
}

// scratch makes dst an empty bare repository that reads the project's
// objects: none of its config, refs or hooks.
func (r Repo) scratch(ctx context.Context, dst string) error {
	objects, err := run(ctx, r.Path, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	if _, err = run(ctx, filepath.Dir(dst), nil, "init", "-q", "--bare", "--template=", dst); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(dst, "objects/info"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dst, "objects/info/alternates"), []byte(objects+"\n"), 0o600)
}

// copyRegular copies a plain file. A folder there would make git run in it.
func copyRegular(src, dst string) error {
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(f, bundleMax+1))
	if n > bundleMax {
		err = fmt.Errorf("over %d MB", bundleMax>>20)
	}
	return errors.Join(err, out.Close())
}

// checkRange refuses commits of base..head that are not the owner's alone.
func (r Repo) checkRange(ctx context.Context, dir, base, head string) error {
	list, err := run(ctx, dir, nil, "rev-list", fmt.Sprintf("--max-count=%d", rangeMax+1), base+".."+head)
	if err != nil {
		return err
	}
	shas := strings.Fields(list)
	if len(shas) == 0 || len(shas) > rangeMax {
		return refused("%.12s brings %d commits to %s: want 1 to %d", head, len(shas), r.Main, rangeMax)
	}
	if err := rawCommits(ctx, dir, base+".."+head, func(sha string, raw []byte) error {
		if rule, what := unseen(raw); rule != "" {
			return refused("commit %.12s %s (%s)", sha, what, rule)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, sha := range shas {
		out, err := run(ctx, dir, nil, "show", "-s", "--no-show-signature",
			"--format=%an%x00%ae%x00%cn%x00%ce%x00%B", sha)
		if err != nil {
			return err
		}
		f := strings.SplitN(out, "\x00", 5)
		switch {
		case len(f) != 5:
			return refused("commit %.12s cannot be read", sha)
		case f[0] != r.Name || f[1] != r.Email || f[2] != r.Name || f[3] != r.Email:
			return refused("commit %.12s has another author or committer", sha)
		}
		if l := credit(r.ownWords(f[4])); l != "" {
			return refused(creditRefused, sha, l)
		}
	}
	return nil
}

// Merge is what main would become. Making one changes no branch and no file.
type Merge struct {
	Tip, SHA string
	FF       bool // SHA is the head itself: what was gated is what lands
	Done     bool // main already holds the head
}

// Merge joins head to main's tip in the object store alone, with no work
// tree. The same tip and head make the same commit, so a retry gates nothing
// twice.
func (r Repo) Merge(ctx context.Context, item, head string) (m Merge, err error) {
	if !ident.IsItemID(item) || !domain.IsSHA(head) {
		return m, errors.New("merge: want an item id and a full commit id")
	}
	if _, err = run(ctx, r.Path, nil, "cat-file", "-e", head+"^{commit}"); err != nil {
		return m, fmt.Errorf("%.12s is not a commit of %s", head, r.Path)
	}
	if m.Tip, err = r.tip(ctx); err != nil {
		return m, err
	}
	if m.Done, err = ancestor(ctx, r.Path, head, m.Tip); err != nil || m.Done {
		return m, err
	}
	// Only a head the operator named by hand can fail this: it never went through Take. It
	// is not written again here, for its gate and its review are of this commit.
	// What it may hide passes checkRange too, so where commits are published only
	// the head Take wrote lands.
	if r.Public != nil {
		if own, err := run(ctx, r.Path, nil, "rev-parse", "--verify", "-q", Ref(item)+"^{commit}"); err != nil && exitCode(err) != 1 {
			return m, err
		} else if own != head {
			return m, refused("%.12s is not the head the lane wrote for %s (%s), and this project is published: only that one lands", head, item, Ref(item))
		}
	}
	if err = r.checkRange(ctx, r.Path, m.Tip, head); err != nil {
		return m, err
	}
	if m.FF, err = ancestor(ctx, r.Path, m.Tip, head); err != nil || m.FF {
		m.SHA = head
		return m, err
	}
	out, err := run(ctx, r.Path, nil, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", m.Tip, head)
	parts := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	if exitCode(err) == 1 {
		return m, &ConflictError{Files: parts[1:]}
	}
	if err != nil {
		return m, err
	}
	at, err := run(ctx, r.Path, nil, "show", "-s", "--format=%ct +0000", head)
	if err != nil {
		return m, err
	}
	if m.SHA, err = run(ctx, r.Path, []string{"GIT_AUTHOR_NAME=" + r.Name, "GIT_AUTHOR_EMAIL=" + r.Email, "GIT_AUTHOR_DATE=" + at,
		"GIT_COMMITTER_NAME=" + r.Name, "GIT_COMMITTER_EMAIL=" + r.Email, "GIT_COMMITTER_DATE=" + at},
		"commit-tree", "--no-gpg-sign", "-p", m.Tip, "-p", head, "-m", "Merge "+item, parts[0]); err != nil {
		return m, err
	}
	_, err = run(ctx, r.Path, nil, "update-ref", "--no-deref", "refs/lane-merge/"+item, m.SHA)
	return m, err
}

// mergeOf is the head that Merge joined to main as sha, "" when sha is none of
// its merges: a head that Take wrote has one parent.
func (r Repo) mergeOf(ctx context.Context, item, sha string) (string, error) {
	out, err := run(ctx, r.Path, nil, "show", "-s", "--format=%P %s", sha, "--")
	if exitCode(err) > 0 { // no commit of this repository
		return "", nil
	}
	f := strings.Fields(out)
	if err != nil || len(f) != 4 || f[2]+" "+f[3] != "Merge "+item {
		return "", err
	}
	return f[1], nil
}

// madeHere says whether sha is a merge of the lane's own. As main's tip it
// passed its gate: nothing else moves main to one.
func (r Repo) madeHere(ctx context.Context, sha string) (bool, error) {
	out, err := run(ctx, r.Path, nil, "for-each-ref", "--count=1", "--format=%(refname)", "--points-at", sha, "refs/lane-merge")
	return out != "", err
}

// approvedRef keeps an approved head that went back: Take writes over Ref.
func approvedRef(item string) string { return "refs/lane-approved/" + item }

func (r Repo) keepApproved(ctx context.Context, item, sha string) error {
	_, err := run(ctx, r.Path, nil, "update-ref", "--no-deref", approvedRef(item), sha)
	return err
}

const landedMost = 20

// Landed names what main got since head left it, newest first.
func (r Repo) Landed(ctx context.Context, head string) ([]string, error) {
	base, err := run(ctx, r.Path, nil, "merge-base", "refs/heads/"+r.Main, head)
	if err != nil {
		return nil, err
	}
	since := base + "..refs/heads/" + r.Main
	n, err := run(ctx, r.Path, nil, "rev-list", "--count", since)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, r.Path, nil, "log", "-n", strconv.Itoa(landedMost), "--format=%h %s", since)
	if err != nil || out == "" {
		return nil, err
	}
	all := strings.Split(out, "\n")
	if total, _ := strconv.Atoi(n); total > len(all) {
		all = append(all, fmt.Sprintf("and %d older ones", total-len(all)))
	}
	return all, nil
}

// Advance moves main, its files included, from m.Tip to m.SHA, or nothing.
func (r Repo) Advance(ctx context.Context, m Merge) error {
	if on, err := run(ctx, r.Path, nil, "symbolic-ref", "-q", "HEAD"); err != nil || on != "refs/heads/"+r.Main {
		return fmt.Errorf("%w: it is not on %s", ErrBusy, r.Main)
	}
	if tip, err := r.tip(ctx); err != nil || tip != m.Tip {
		return errors.Join(ErrMoved, err)
	}
	if st, err := run(ctx, r.Path, nil, "status", "--porcelain", "--untracked-files=no"); err != nil || st != "" {
		return errors.Join(fmt.Errorf("%w: it has local edits", ErrBusy), err)
	}
	// An ignored file is the operator's too, and status above does not show it.
	if _, err := run(ctx, r.Path, nil, "merge", "-q", "--ff-only", "--no-autostash", "--no-overwrite-ignore", m.SHA); err != nil {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	if tip, err := r.tip(ctx); err != nil || tip != m.SHA {
		return errors.Join(ErrMoved, err)
	}
	return nil
}
