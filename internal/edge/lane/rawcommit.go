package lane

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
)

// commitMax bounds what is held of one commit: its message, not its files.
const commitMax = 1 << 20

// emptyTree is git's id of a folder with nothing in it.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// emptyFolders gives the commits revs names that add an empty folder. git
// takes one from a program, and log -p, show and a checkout say nothing of it,
// so its name could carry anything out.
func emptyFolders(ctx context.Context, dir, revs string) ([]string, error) {
	out, err := run(ctx, dir, nil, "log", "--raw", "-t", "--no-abbrev", "--no-renames", "--no-color", "--diff-merges=first-parent", "--format=%x00%H", revs)
	if err != nil {
		return nil, err
	}
	var in []string
	for c := range strings.SplitSeq(out, "\x00") {
		sha, entries, _ := strings.Cut(c, "\n")
		for l := range strings.SplitSeq(entries, "\n") {
			// :oldmode newmode oldid newid status
			if f := strings.Fields(l); len(f) > 3 && strings.HasPrefix(l, ":") && f[3] == emptyTree {
				in = append(in, sha)
				break
			}
		}
	}
	return in, nil
}

// rawCommits gives each the commits revs names as git stores them. log and
// show leave out a header they do not know and all that follows a NUL, and
// so nobody who reads those sees what is in there.
func rawCommits(ctx context.Context, dir, revs string, each func(sha string, raw []byte) error) error {
	list, err := run(ctx, dir, nil, "rev-list", revs)
	if err != nil || list == "" {
		return err
	}
	return rawOf(ctx, dir, strings.Fields(list), each)
}

// rawOf is rawCommits of the commits shas, in their order.
func rawOf(ctx context.Context, dir string, shas []string, each func(sha string, raw []byte) error) error {
	ctx, cancel := context.WithTimeout(ctx, gitCall)
	defer cancel()
	cmd, err := card.PrivateGit(ctx, dir, "file", "cat-file", "--batch")
	if err != nil {
		return err
	}
	var errs tail
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	cmd.Stdin, cmd.Stderr = strings.NewReader(strings.Join(shas, "\n")+"\n"), &errs
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err = eachCommit(bufio.NewReader(out), shas, each)
	if err != nil {
		cancel()
	}
	if werr := cmd.Wait(); err == nil && werr != nil {
		err = fmt.Errorf("git cat-file: %w: %s", werr, errs.String())
	}
	return err
}

// eachCommit reads what cat-file --batch answers for shas.
func eachCommit(r *bufio.Reader, shas []string, each func(sha string, raw []byte) error) error {
	for _, sha := range shas {
		head, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("git cat-file ended before commit %.12s: %w", sha, err)
		}
		f := strings.Fields(head)
		if len(f) != 3 || f[0] != sha || f[1] != "commit" {
			return fmt.Errorf("git cat-file has no commit %.12s", sha)
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			return err
		}
		if size > commitMax {
			return refused("commit %.12s is over %d MB without its files", sha, commitMax>>20)
		}
		raw := make([]byte, size+1) // and the line end behind it
		if _, err := io.ReadFull(r, raw); err != nil {
			return err
		}
		if err := each(sha, raw[:size]); err != nil {
			return err
		}
	}
	if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
		return errors.New("git cat-file says more than it was asked")
	}
	return nil
}

// commitHeaders are those git writes and shows, once each and in its order,
// and a signature. Nothing else: a second author, an encoding, a tag taken
// along with a merge.
var commitHeaders = regexp.MustCompile(`\Atree [0-9a-f]{40,64}\n(?:parent [0-9a-f]{40,64}\n)*author [^\n]*\ncommitter [^\n]*\n` +
	`(?:gpgsig [^\n]*\n(?: [^\n]*\n)*)?\z`)

// unseen says what of a raw commit log and show would not show, "" for
// nothing. It never repeats it.
func unseen(raw []byte) (rule, what string) {
	headers, _ := splitCommit(raw)
	switch {
	case bytes.IndexByte(raw, 0) >= 0:
		return "commit-nul", "holds a NUL: git shows nothing of what follows it"
	case !commitHeaders.Match(headers):
		return "commit-header", "holds a header git does not show"
	}
	return "", ""
}

func splitCommit(raw []byte) (headers, message []byte) {
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		return raw[:i+1], raw[i+2:]
	}
	return raw, nil
}

// signature is what of a raw commit's headers a reader does not see: the
// signature, or, when the headers are not as git writes them, all of them.
func signature(raw []byte) string {
	headers, _ := splitCommit(raw)
	if !commitHeaders.Match(headers) {
		return string(headers)
	}
	_, sig, _ := bytes.Cut(headers, []byte("\ngpgsig "))
	return string(sig)
}
