package card

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Repo is a project's repository as the operator's config names it.
type Repo struct {
	Path   string // the top of its main work tree
	Main   string // the branch work lands on
	Remote string // where that branch is read; "" reads Path's own
}

// Proof says where a proof about r reads the main branch.
func (r Repo) Proof() string {
	if r.Remote != "" {
		return domain.ProofRemote
	}
	return domain.ProofLocal
}

// proofLimit bounds the fetches of one proof.
const proofLimit = 2 * time.Minute

const proofMain, proofHead = "refs/proof/main", "refs/proof/head"

// top checks that Path is the top of a work tree of its own, not a folder
// inside another repository, and resolves it.
func (r Repo) top(ctx context.Context) (string, error) {
	want, err := filepath.EvalSymlinks(r.Path)
	if err != nil {
		return "", err
	}
	// git() never looks above want.
	if _, err := git(ctx, want, nil, "rev-parse", "--show-toplevel"); err != nil {
		return "", fmt.Errorf("%s is not the top of a git work tree", r.Path)
	}
	return want, nil
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// Holds reports whether the work tree at top belongs to r: the same
// repository, not a clone, a nested one or another project's.
func (r Repo) Holds(ctx context.Context, top string) (bool, error) {
	path, err := r.top(ctx)
	if err != nil {
		return false, err
	}
	var dirs [2]string
	for i, d := range []string{path, top} {
		if dirs[i], err = git(ctx, d, nil, "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
			return false, err
		}
	}
	return sameFile(dirs[0], dirs[1]), nil
}

// prove makes a bare repository of its own, fetches r's main branch and
// head into it, commits only, and calls do there with main's tip. Ancestry
// is read from the commit objects as received, each named by the hash of
// its bytes: no replace ref, graft or commit-graph of the source is in it,
// and a commit whose bytes do not match its name is missing there.
func (r Repo) prove(ctx context.Context, head string, do func(dir, tip string) error) error {
	if !fullSHA.MatchString(head) || r.Main == "" {
		return errors.New("want a main branch and a full commit id")
	}
	ctx, cancel := context.WithTimeout(ctx, proofLimit)
	defer cancel()
	path, err := r.top(ctx)
	if err != nil {
		return err
	}
	bin, err := gitExe()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "ultron-proof-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := privateGit(ctx, dir, gitOpts{}, "init", "-q", "--bare", "--template=", "."); err != nil {
		return err
	}
	local := gitOpts{protocols: "file"}
	// A filtered fetch wants a named remote.
	fetch := func(o gitOpts, name, url, spec string) error {
		if _, err := privateGit(ctx, dir, gitOpts{}, "config", "remote."+name+".url", url); err != nil {
			return err
		}
		args := []string{"fetch", "-q", "--filter=tree:0", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head"}
		if o == local {
			// A source answers a filter only when its config allows it.
			args = append(args, "--upload-pack='"+strings.ReplaceAll(bin, "'", `'\''`)+"' -c uploadpack.allowFilter=true upload-pack")
		}
		_, err := privateGit(ctx, dir, o, append(args, name, spec)...)
		return err
	}
	name, url, o := "path", path, local
	if r.Remote != "" {
		// The user's git config holds the credential helper.
		name, url, o = "remote", r.Remote, gitOpts{protocols: "file:https:ssh", userConfig: true}
	}
	if err := fetch(o, name, url, "+refs/heads/"+r.Main+":"+proofMain); err != nil {
		return fmt.Errorf("no commit at %s branch %q: %w", r.Proof(), r.Main, err)
	}
	if err := fetch(local, "path", path, "+"+head+":"+proofHead); err != nil {
		return fmt.Errorf("%w: the repository does not hold %.12s: %w", ErrNotLanded, head, err)
	}
	tip, err := privateGit(ctx, dir, gitOpts{}, "rev-parse", "--verify", "--quiet", proofMain+"^{commit}")
	if err != nil {
		return err
	}
	return do(dir, tip)
}

// Tip reads the commit r's main branch is at, from where prove reads it.
func (r Repo) Tip(ctx context.Context) (string, error) {
	path, err := r.top(ctx)
	if err != nil {
		return "", err
	}
	ref := "refs/heads/" + r.Main
	if r.Remote == "" {
		tip, err := git(ctx, path, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("no commit at %s branch %q: %w", r.Proof(), r.Main, err)
		}
		return tip, nil
	}
	ctx, cancel := context.WithTimeout(ctx, proofLimit)
	defer cancel()
	// Not in path: its config is the writer's, and names programs to run.
	dir, err := os.MkdirTemp("", "ultron-tip-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	out, err := privateGit(ctx, dir, gitOpts{protocols: "file:https:ssh", userConfig: true}, "ls-remote", "--exit-code", "--", r.Remote, ref)
	if err != nil {
		return "", fmt.Errorf("no commit at %s branch %q: %w", r.Proof(), r.Main, err)
	}
	// A pattern also matches refs that only end in it.
	for _, l := range lines(out) {
		if sha, name, _ := strings.Cut(l, "\t"); name == ref && fullSHA.MatchString(sha) {
			return sha, nil
		}
	}
	return "", fmt.Errorf("no commit at %s branch %q", r.Proof(), r.Main)
}

// Local resolves the top of r's work tree and refuses a sha its repository
// does not hold yet: a checkout is made from there.
func (r Repo) Local(ctx context.Context, sha string) (string, error) {
	path, err := r.top(ctx)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, path, nil, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return "", fmt.Errorf("%s does not hold %s's tip %.12s: fetch it first", r.Path, r.Main, sha)
	}
	return path, nil
}

// Commit resolves the top of r's work tree and refuses a sha that is not a
// commit its repository holds; a tag's own id is not one.
func (r Repo) Commit(ctx context.Context, sha string) (string, error) {
	path, err := r.top(ctx)
	if err != nil {
		return "", err
	}
	if got, err := git(ctx, path, nil, "rev-parse", "-q", "--verify", "--end-of-options", sha+"^{commit}"); err != nil || got != sha {
		return "", fmt.Errorf("%s holds no commit %s", r.Path, sha)
	}
	return path, nil
}

// OnMain reports whether r's main branch already holds head.
func (r Repo) OnMain(ctx context.Context, head string) (on bool, err error) {
	err = r.prove(ctx, head, func(dir, tip string) error {
		on, err = isAncestor(ctx, dir, head, tip)
		return err
	})
	return on, err
}

// Landed proves that r's main branch holds head and returns the commit of
// main that brought it in: head itself when it sits on main's first-parent
// line, else the merge commit. A squash counts only when a commit main
// gained since the fork has the very tree of head; that commit is returned.
func (r Repo) Landed(ctx context.Context, head string) (landed string, err error) {
	err = r.prove(ctx, head, func(dir, tip string) error {
		landed, err = landedAt(ctx, dir, head, tip)
		if errors.Is(err, ErrNotLanded) {
			err = fmt.Errorf("%w (%s %s)", err, r.Proof(), r.Main)
		}
		return err
	})
	return landed, err
}
