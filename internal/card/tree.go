package card

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// TreeHead reads the work tree holding dir: its top, the commit HEAD is at
// and whether status shows anything uncommitted (untracked files count).
func TreeHead(ctx context.Context, dir string) (top, sha string, dirty bool, err error) {
	top, err = git(ctx, dir, []string{"GIT_CEILING_DIRECTORIES="}, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return "", "", false, errors.New("not a git work tree")
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", "", false, err
	}
	if sha, err = git(ctx, top, nil, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"); err != nil {
		return "", "", false, errors.New("no HEAD commit")
	}
	st, err := git(ctx, top, nil, "status", "--porcelain")
	return top, sha, st != "", err
}

// ErrNotLanded: main holds neither the head nor a squash of it.
var ErrNotLanded = errors.New("not landed")

func exitCode(err error) int {
	var e *exec.ExitError
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

// proofGit reads the bare repository prove made.
func proofGit(ctx context.Context, dir string, args ...string) (string, error) {
	return privateGit(ctx, dir, gitOpts{}, args...)
}

func isAncestor(ctx context.Context, dir, head, tip string) (bool, error) {
	_, err := proofGit(ctx, dir, "merge-base", "--is-ancestor", head, tip)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// landedAt is Repo.Landed inside the proof repository.
func landedAt(ctx context.Context, dir, head, tip string) (string, error) {
	switch on, err := isAncestor(ctx, dir, head, tip); {
	case err != nil:
		return "", err
	case on:
		return mergedAt(ctx, dir, head, tip)
	}
	// The trees themselves were not fetched: read the commit's own line.
	out, err := proofGit(ctx, dir, "rev-list", "-n", "1", "--format=%T", head)
	if err != nil {
		return "", err
	}
	_, tree, _ := strings.Cut(out, "\n")
	base, err := proofGit(ctx, dir, "merge-base", head, tip)
	if err != nil && exitCode(err) != 1 {
		return "", err
	}
	if err == nil {
		// Each commit is two lines: "commit <sha>", then its tree.
		out, err := proofGit(ctx, dir, "rev-list", "--first-parent", "--reverse", "--format=%T", base+".."+tip)
		if err != nil {
			return "", err
		}
		ls := lines(out)
		for i := 0; i+1 < len(ls); i += 2 {
			if ls[i+1] == tree {
				return strings.TrimPrefix(ls[i], "commit "), nil
			}
		}
	}
	return "", fmt.Errorf("%w: main at %.12s holds neither %.12s nor a commit with its tree", ErrNotLanded, tip, head)
}

// mergedAt finds where head, an ancestor of tip, joined tip's first-parent
// line. The merge must be of head itself: one of a later commit of the
// branch brings in work no gate or review saw.
func mergedAt(ctx context.Context, dir, head, tip string) (string, error) {
	line, err := proofGit(ctx, dir, "rev-list", "--first-parent", head+".."+tip)
	if err != nil {
		return "", err
	}
	after, err := proofGit(ctx, dir, "rev-list", "--ancestry-path", head+".."+tip)
	if err != nil {
		return "", err
	}
	desc := map[string]bool{}
	for _, c := range lines(after) {
		desc[c] = true
	}
	at := ""
	// Newest first: the last descendant of head on the line is the oldest.
	for _, c := range lines(line) {
		if desc[c] {
			at = c
		}
	}
	if at == "" {
		return head, nil // tip is head
	}
	out, err := proofGit(ctx, dir, "rev-list", "--parents", "-n", "1", at)
	ps := strings.Fields(out)
	if err != nil || len(ps) < 2 {
		return "", fmt.Errorf("parents of %.12s: %v", at, err)
	}
	switch ps = ps[1:]; {
	case ps[0] == head:
		return head, nil // head sits on the line: a fast-forward
	case slices.Contains(ps, head):
		return at, nil
	}
	return "", fmt.Errorf("%w: %.12s merged a later commit of the branch than %.12s", ErrNotLanded, at, head)
}

// Remotes names the remotes of the repository whose work tree has its top
// at dir.
func Remotes(ctx context.Context, dir string) ([]string, error) {
	top, err := Repo{Path: dir}.top(ctx)
	if err != nil {
		return nil, err
	}
	out, err := git(ctx, top, nil, "remote")
	return lines(out), err
}
