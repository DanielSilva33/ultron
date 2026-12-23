package lane

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Taken is a session's head and the lane's own writing of it. The clone
// keeps From; everything outside it knows only Head.
type Taken struct {
	Head string // what is gated, reviewed, landed and sent
	From string // the session's commit it was written from
	// Names has the session's id of each commit the lane wrote, both cut to 12.
	Names map[string]string
}

const (
	pathMax  = 4096    // no checkout takes a longer name, and the scan reads one whole
	filesMax = 2 << 30 // bytes of new files one head may bring
)

// step is one commit of a session as the lane reads it: what it writes again.
type step struct {
	from    string
	message []byte
	at      int64 // its committer's clock, 0 for none that reads
	files   []file
	listed  string // them, as git lists the commit
}

type file struct{ mode, id, path string }

// committed is the date of a commit as git writes one. Any other is none.
var committed = regexp.MustCompile(`(?m)^committer [^\n]*> ([0-9]{1,11}) [+-][0-9]{4}$`)

// rebuild writes the steps of tip..head, read in the repository in, again in
// out, and returns the last one with the session's id of every commit it
// wrote. Of a session's commit only its message, its file names, their bytes
// and three modes get there, each through a git of the lane's: no object of
// the session is copied, so what an object may hide beside those stays behind.
// Each step has one parent, the first; a branch merged into it comes as the
// merge's own change.
func (r Repo) rebuild(ctx context.Context, in, out, tip, head string) (string, map[string]string, error) {
	list, err := run(ctx, in, nil, "rev-list", "--first-parent", fmt.Sprintf("--max-count=%d", rangeMax+1), tip+".."+head)
	if err != nil {
		return "", nil, err
	}
	shas := strings.Fields(list)
	if len(shas) == 0 || len(shas) > rangeMax {
		return "", nil, refused("%.12s brings %d commits to %s: want 1 to %d", head, len(shas), r.Main, rangeMax)
	}
	for i, j := 0, len(shas)-1; i < j; i, j = i+1, j-1 {
		shas[i], shas[j] = shas[j], shas[i]
	}
	parent, err := run(ctx, in, nil, "rev-parse", "--verify", "-q", shas[0]+"^1^{commit}")
	if exitCode(err) == 1 {
		return "", nil, refused("the branch does not start from a commit of %s", r.Main)
	}
	if err != nil {
		return "", nil, err
	}
	var steps []step
	if err = rawOf(ctx, in, shas, func(sha string, raw []byte) error {
		headers, message := splitCommit(raw)
		if !plainText(message) {
			return refused("commit %.12s has a message that is not plain text: UTF-8, with no control character and none that shows nothing (message-text)", sha)
		}
		if r.Public != nil {
			if what := tellsGitHub(message); what != "" {
				return refused("commit %.12s has a message GitHub acts on: %s (message-github). Say it in plain words, such as %q", sha, what, plainly)
			}
		}
		s := step{from: sha, message: message}
		if m := committed.FindSubmatch(headers); m != nil {
			s.at, _ = strconv.ParseInt(string(m[1]), 10, 64)
		}
		steps = append(steps, s)
		return nil
	}); err != nil {
		return "", nil, err
	}
	blobs, seen := []string{}, map[string]bool{}
	for i := range steps {
		if steps[i].listed, steps[i].files, err = filesOf(ctx, in, steps[i].from); err != nil {
			return "", nil, err
		}
		for _, f := range steps[i].files {
			if f.mode != "160000" && !seen[f.id] {
				seen[f.id] = true
				blobs = append(blobs, f.id)
			}
		}
	}
	if a, b := oneOnDisk(steps[len(steps)-1].files); a != "" {
		return "", nil, refused("commit %.12s has two names for one file on a Mac's disk: %s and %s (file-name)", head, name(a), name(b))
	}
	if err = carry(ctx, in, out, blobs); err != nil {
		return "", nil, err
	}
	last, err := run(ctx, out, nil, "show", "-s", "--format=%ct", parent)
	if err != nil {
		return "", nil, err
	}
	lo, _ := strconv.ParseInt(last, 10, 64)
	index, was := []string{"GIT_INDEX_FILE=" + filepath.Join(filepath.Dir(out), "index")}, map[string]string{}
	for _, s := range steps {
		if l := credit(string(s.message)); l != "" {
			return "", nil, refused(creditRefused, s.from, l)
		}
		var lines bytes.Buffer
		for _, f := range s.files {
			fmt.Fprintf(&lines, "%s %s\t%s\x00", f.mode, f.id, f.path)
		}
		if err := os.Remove(index[0][len("GIT_INDEX_FILE="):]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", nil, err
		}
		if _, err := feed(ctx, out, index, &lines, "update-index", "-z", "--index-info"); err != nil {
			return "", nil, err
		}
		tree, err := run(ctx, out, index, "write-tree")
		if err != nil {
			return "", nil, err
		}
		// The index leaves out a name it does not take and keeps one of two
		// that are the same: the tree it wrote must list as the one read.
		if listed, err := run(ctx, out, nil, "ls-tree", "-r", "-z", "--full-tree", tree); err != nil {
			return "", nil, err
		} else if listed != s.listed {
			return "", nil, refused("commit %.12s has a file name git does not take: one it keeps for itself, or the same one twice", s.from)
		}
		// A clock the session set: not before its parent, not after now.
		if s.at >= lo && s.at <= time.Now().Unix() {
			lo = s.at
		}
		at := fmt.Sprintf("%d +0000", lo)
		if parent, err = feed(ctx, out, []string{"GIT_AUTHOR_NAME=" + r.Name, "GIT_AUTHOR_EMAIL=" + r.Email, "GIT_AUTHOR_DATE=" + at,
			"GIT_COMMITTER_NAME=" + r.Name, "GIT_COMMITTER_EMAIL=" + r.Email, "GIT_COMMITTER_DATE=" + at},
			bytes.NewReader(r.withCoauthor(s.message)), "commit-tree", "--no-gpg-sign", "-p", parent, "-F", "-", tree); err != nil {
			return "", nil, err
		}
		was[parent] = s.from
	}
	return parent, was, nil
}

// What GitHub does of a message it is sent is done with the operator's login: it closes
// an issue, writes into another repository's, tells people of it.
var (
	mentions   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])@[A-Za-z0-9]`)
	closes     = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)[\s:*_()\[\]]+(?:#|gh-)[0-9]`)
	otherIssue = regexp.MustCompile(`(?i)[A-Za-z0-9._-]#[0-9]|github\.com/[^\s/]+/[^\s/]+/(?:issues|pull|discussions)/[0-9]`)
)

const plainly = "Repair the login of alice, see issue 12"

func tellsGitHub(message []byte) string {
	switch {
	case mentions.Match(message):
		return "it calls somebody with an @ before a name"
	case closes.Match(message):
		return "it closes an issue by its number"
	case otherIssue.Match(message):
		return "it names an issue of a repository"
	}
	return ""
}

// plainText is a message a reader is shown whole: no byte ends it early, turns
// into another letter, moves a terminal's cursor or shows nothing.
func plainText(message []byte) bool {
	return utf8.Valid(message) && bytes.IndexFunc(message, func(r rune) bool {
		return scanner.Control(r) && r != '\n' && r != '\t' || unicode.Is(unicode.Cf, r)
	}) < 0 && !hides(string(message))
}

// filesOf lists a commit's files as git reads its trees: a mode is one of
// four whatever digits the tree holds, and a folder with no file is not there.
func filesOf(ctx context.Context, dir, sha string) (string, []file, error) {
	out, err := run(ctx, dir, nil, "ls-tree", "-r", "-z", "--full-tree", sha)
	if err != nil {
		return "", nil, err
	}
	var all []file
	for l := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		if l == "" {
			continue
		}
		meta, path, _ := strings.Cut(l, "\t")
		f := strings.Fields(meta)
		switch {
		case len(f) != 3 || path == "":
			return "", nil, fmt.Errorf("git ls-tree said %q of commit %.12s", meta, sha)
		case len(path) > pathMax:
			return "", nil, refused("commit %.12s has a file name over %d bytes", sha, pathMax)
		case f[0] != "100644" && f[0] != "100755" && f[0] != "120000" && f[0] != "160000":
			return "", nil, refused("commit %.12s has a file of a kind the lane does not write (%s)", sha, f[0])
		}
		all = append(all, file{mode: f[0], id: f[2], path: path})
	}
	return out, all, nil
}

// oneOnDisk gives two names of which a Mac's disk keeps one: they differ by
// case or by how a letter is written. A gate would find its checkout changed
// and nobody would know why. Two spellings of a folder are one folder, whole.
func oneOnDisk(files []file) (a, b string) {
	names := map[string]string{}
	for _, f := range files {
		d := disk(f.path)
		if was, ok := names[d]; ok && was != f.path { // the very same one is git's to refuse
			return was, f.path
		}
		names[d] = f.path
	}
	for _, f := range files {
		for i, c := range f.path {
			if c != '/' {
				continue
			}
			if was, ok := names[disk(f.path[:i])]; ok {
				return was, f.path[:i]
			}
		}
	}
	return "", ""
}

// carry writes into out the files it lacks, from their bytes in in: its own
// git names and packs them, so a name stands for its bytes and no packed
// stream of a session comes along.
func carry(ctx context.Context, in, out string, blobs []string) error {
	if len(blobs) == 0 {
		return nil
	}
	has, err := feed(ctx, out, nil, strings.NewReader(strings.Join(blobs, "\n")+"\n"), "cat-file", "--batch-check")
	if err != nil {
		return err
	}
	var missing []string
	for l := range strings.SplitSeq(has, "\n") {
		switch f := strings.Fields(l); {
		case len(f) == 2 && f[1] == "missing":
			missing = append(missing, f[0])
		case len(f) != 3 || f[1] != "blob":
			return refused("a commit names as a file what is none")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, gitCall)
	defer cancel()
	src, err := card.PrivateGit(ctx, in, "file", "cat-file", "--batch")
	if err != nil {
		return err
	}
	dst, err := card.PrivateGit(ctx, out, "file", "fast-import", "--quiet")
	if err != nil {
		return err
	}
	var errs tail
	src.Stdin, src.Stderr, dst.Stderr = strings.NewReader(strings.Join(missing, "\n")+"\n"), &errs, &errs
	src.Env = append(src.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(in))
	dst.Env = append(dst.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(out))
	src.Cancel = func() error { return src.Process.Signal(syscall.SIGTERM) }
	dst.Cancel = func() error { return dst.Process.Signal(syscall.SIGTERM) }
	src.WaitDelay, dst.WaitDelay = 2*time.Second, 2*time.Second
	from, err := src.StdoutPipe()
	if err != nil {
		return err
	}
	to, err := dst.StdinPipe()
	if err != nil {
		return err
	}
	if err := src.Start(); err != nil {
		return err
	}
	if err := dst.Start(); err != nil {
		cancel()
		return errors.Join(err, src.Wait())
	}
	err = pour(bufio.NewReader(from), bufio.NewWriter(to), missing)
	if err != nil {
		cancel()
	}
	err = errors.Join(err, to.Close())
	serr, derr := src.Wait(), dst.Wait()
	if err == nil && (serr != nil || derr != nil) {
		err = fmt.Errorf("copying the head's files: %w: %s", errors.Join(serr, derr), errs.String())
	}
	return err
}

// pour turns what cat-file --batch answers for ids into fast-import's blob
// commands. Each file goes by its counted bytes: nothing in it is read.
func pour(r *bufio.Reader, w *bufio.Writer, ids []string) error {
	var total int64
	for _, id := range ids {
		head, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("git cat-file ended before file %.12s: %w", id, err)
		}
		f := strings.Fields(head)
		if len(f) != 3 || f[0] != id || f[1] != "blob" {
			return refused("a commit names as a file what is none")
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return err
		}
		if total += size; total > filesMax {
			return refused("the branch adds over %d MB of files", filesMax>>20)
		}
		fmt.Fprintf(w, "blob\ndata %d\n", size)
		if _, err := io.CopyN(w, r, size); err != nil {
			return err
		}
		if _, err := r.ReadByte(); err != nil { // the line end behind it
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			return err
		}
	}
	return w.Flush()
}
