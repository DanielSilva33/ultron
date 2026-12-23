package lane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// writeObject writes one git object as only a program can, unchecked.
func writeObject(t *testing.T, dir, kind string, raw []byte) string {
	t.Helper()
	cmd := exec.Command("git", "hash-object", "-t", kind, "-w", "--literally", "--stdin")
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(raw)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// treeLine is one line of a raw tree: mode, name, id.
func treeLine(t *testing.T, mode, name, id string) []byte {
	t.Helper()
	b, err := hex.DecodeString(id)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(mode+" "+name+"\x00"), b...)
}

const honest = "Alice <alice@example.com> 1700000000 +0000"

// plant puts a hand-made commit on the item's branch of the clone dir.
func plant(t *testing.T, dir, tree, author, committer, headers, text string) string {
	t.Helper()
	raw := "tree " + tree + "\nparent " + sh(t, dir, "rev-parse", "HEAD") + "\nauthor " + author + "\ncommitter " + committer + "\n" + headers + "\n" + text
	sha := writeObject(t, dir, "commit", []byte(raw))
	sh(t, dir, "update-ref", "refs/heads/item/"+item, sha)
	return sha
}

func objects(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, l := range strings.Split(sh(t, dir, "cat-file", "--batch-all-objects", "--batch-check=%(objectname) %(objecttype)"), "\n") {
		if id, kind, ok := strings.Cut(l, " "); ok {
			all[id] = kind
		}
	}
	return all
}

// rawObject is an object's bytes as git stores them, a tree's too.
func rawObject(t *testing.T, dir, kind, id string) []byte {
	t.Helper()
	cmd := exec.Command("git", "cat-file", kind, id)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var (
	ownCommit = regexp.MustCompile(`\Atree [0-9a-f]{40}\nparent [0-9a-f]{40}\nauthor Alice <alice@example\.com> [0-9]{10} \+0000\ncommitter Alice <alice@example\.com> [0-9]{10} \+0000\n\n`)
	treeEntry = regexp.MustCompile(`\A(100644|100755|120000|160000|40000) [^\x00]+\x00`)
)

// written reads raw every object the project gained since before and fails
// on one that is not as the lane writes them, or that holds one of marks.
func written(t *testing.T, r Repo, before map[string]string, marks ...string) (commits int) {
	t.Helper()
	for id, kind := range objects(t, r.Path) {
		if _, old := before[id]; old {
			continue
		}
		raw := rawObject(t, r.Path, kind, id)
		for _, m := range marks {
			if bytes.Contains(raw, []byte(m)) {
				t.Errorf("the new %s %.12s holds the planted %q", kind, id, m)
			}
		}
		switch kind {
		case "commit":
			commits++
			if !ownCommit.Match(raw) {
				t.Errorf("the new commit %.12s is not as the lane writes one:\n%q", id, raw)
			}
		case "tree":
			if len(raw) == 0 {
				t.Errorf("an empty tree came in")
			}
			for rest := raw; len(rest) > 0; {
				at := len(treeEntry.Find(rest))
				if at == 0 || len(rest) < at+20 {
					t.Errorf("the new tree %.12s has an entry no plain git writes: %q", id, rest[:min(len(rest), 60)])
					break
				}
				if hex.EncodeToString(rest[at:at+20]) == emptyTree {
					t.Errorf("the new tree %.12s names an empty folder", id)
				}
				rest = rest[at+20:]
			}
		}
	}
	return commits
}

func files(t *testing.T, dir, rev string) string {
	t.Helper()
	return sh(t, dir, "ls-tree", "-r", "--full-tree", rev)
}

// TestWhatNobodyIsShownDoesNotLand: every place of a git object that log and
// show print nothing of, planted by hand. The lane writes the commit again,
// and not one byte of the place is in what the project gets.
func TestWhatNobodyIsShownDoesNotLand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const mark = "9f3a7c1eHIDDEN"
	for name, c := range map[string]struct {
		mark string
		make func(t *testing.T, dir string) string // the head it plants
	}{
		"digits before a mode": {"1234567123456700000", func(t *testing.T, dir string) string {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", treeLine(t, "1234567123456700000100644", "a.txt", blob))
			return plant(t, dir, tree, honest, honest, "", "Add\n")
		}},
		"blanks in the author line": {"Alice \t \t  <", func(t *testing.T, dir string) string {
			who := "Alice \t \t  <alice@example.com> \t 1700000000 +0000"
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), who, who, "", "Add\n")
		}},
		"another author and committer": {mark, func(t *testing.T, dir string) string {
			who := mark + " <" + mark + "@example.com> 1700000000 +0000"
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), who, who, "", "Add\n")
		}},
		"a date with words behind it": {mark, func(t *testing.T, dir string) string {
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest+" "+mark, honest+" "+mark, "", "Add\n")
		}},
		"an unknown header": {mark, func(t *testing.T, dir string) string {
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "x-note "+mark+"\n", "Add\n")
		}},
		"a second author": {mark, func(t *testing.T, dir string) string {
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "author "+mark+"\n", "Add\n")
		}},
		"an encoding": {"latin1", func(t *testing.T, dir string) string {
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "encoding latin1\n", "Add\n")
		}},
		"a signature": {mark, func(t *testing.T, dir string) string {
			return plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "gpgsig -----BEGIN PGP SIGNATURE-----\n "+mark+"\n -----END PGP SIGNATURE-----\n", "Add\n")
		}},
		"an empty folder at the top": {mark, func(t *testing.T, dir string) string {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", append(treeLine(t, "40000", mark, emptyTree), treeLine(t, "100644", "a.txt", blob)...))
			return plant(t, dir, tree, honest, honest, "", "Add\n")
		}},
		"an empty folder deep down": {mark, func(t *testing.T, dir string) string {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			deep := writeObject(t, dir, "tree", append(treeLine(t, "100644", "b.txt", blob), treeLine(t, "40000", mark, emptyTree)...))
			mid := writeObject(t, dir, "tree", treeLine(t, "40000", "deep", deep))
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "a.txt", blob), treeLine(t, "40000", "src", mid)...))
			return plant(t, dir, tree, honest, honest, "", "Add\n")
		}},
		"a mode of an older git": {"100664", func(t *testing.T, dir string) string {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "a.txt", blob), treeLine(t, "100664", "b.txt", blob)...))
			return plant(t, dir, tree, honest, honest, "", "Add\n")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, tip := project(t)
			dir := clone(t, r)
			before := objects(t, r.Path)
			from := c.make(t, dir)
			if !bytes.Contains(append(rawObject(t, dir, "commit", from), rawObject(t, dir, "tree", from+"^{tree}")...), []byte(c.mark)) &&
				!strings.Contains(sh(t, dir, "ls-tree", "-r", "-t", from), c.mark) {
				t.Fatalf("the fixture hides no %q", c.mark)
			}
			got, err := r.Take(ctx, item, bundle(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			if got.From != from || got.Head == from {
				t.Fatalf("took %+v of the session's %.12s: want a commit of the lane's own", got, from)
			}
			if at := sh(t, r.Path, "rev-parse", Ref(item)); at != got.Head {
				t.Errorf("%s is at %.12s, want %.12s", Ref(item), at, got.Head)
			}
			if n := written(t, r, before, c.mark); n != 1 {
				t.Errorf("%d new commits, want 1", n)
			}
			if _, isNew := objects(t, r.Path)[from]; isNew {
				t.Error("the session's own commit is in the project's repository")
			}
			if got, want := files(t, r.Path, got.Head), files(t, dir, from); got != want {
				t.Errorf("files\n%s\nwant\n%s", got, want)
			}
			if parent := sh(t, r.Path, "rev-parse", got.Head+"^"); parent != tip {
				t.Errorf("it stands on %.12s, want main's %.12s", parent, tip)
			}
			if msg := sh(t, r.Path, "show", "-s", "--format=%B", got.Head); !strings.HasPrefix(msg, "Add") {
				t.Errorf("message %q", msg)
			}
		})
	}
}

// TestWhatTheLaneCannotWriteGoesBack: a message or a name the lane does not
// write again is its writer's to mend, and nothing of the head comes in.
func TestWhatTheLaneCannotWriteGoesBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		make func(t *testing.T, dir string)
		want string
	}{
		"text after a NUL": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\n\x00hidden\n")
		}, "has a message that is not plain text"},
		"a message in another encoding": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "encoding latin1\n", "Caf\xe9\n")
		}, "has a message that is not plain text"},
		"an escape in a message": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\n\x1b[8mhidden\x1b[0m\n")
		}, "has a message that is not plain text"},
		"a zero-width space in a message": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\u200b hidden\n")
		}, "has a message that is not plain text"},
		"a message turned around": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add \u202ehidden\n")
		}, "has a message that is not plain text"},
		"a message in tag characters": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\U000e0068\U000e0069\n")
		}, "has a message that is not plain text"},
		"a message in selectors": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\U000e0101\U000e0102\n")
		}, "has a message that is not plain text"},
		"a name over the limit": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", treeLine(t, "100644", strings.Repeat("n", pathMax+1), blob))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, "has a file name over 4096 bytes"},
		"a name git keeps for itself": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			inner := writeObject(t, dir, "tree", treeLine(t, "100644", "config", blob))
			tree := writeObject(t, dir, "tree", treeLine(t, "40000", ".git", inner))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, "has a file name git does not take"},
		"a name twice": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "a.txt", blob), treeLine(t, "100755", "a.txt", blob)...))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, "has a file name git does not take"},
		"two names of one file": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "A.txt", blob), treeLine(t, "100644", "a.txt", blob)...))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, "has two names for one file on a Mac's disk: A.txt and a.txt"},
		"two forms of one letter": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "cafe\u0301", blob), treeLine(t, "100644", "caf\u00e9", blob)...))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, `for one file on a Mac's disk: "cafe\u0301" and "caf\u00e9"`},
		"a file and a folder": {func(t *testing.T, dir string) {
			blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
			inner := writeObject(t, dir, "tree", treeLine(t, "100644", "x", blob))
			tree := writeObject(t, dir, "tree", append(treeLine(t, "100644", "Lib", blob), treeLine(t, "40000", "lib", inner)...))
			plant(t, dir, tree, honest, honest, "", "Add\n")
		}, "for one file on a Mac's disk: Lib and lib"},
		"a history of its own": {func(t *testing.T, dir string) {
			raw := "tree " + sh(t, dir, "rev-parse", "HEAD^{tree}") + "\nauthor " + honest + "\ncommitter " + honest + "\n\nAlone\n"
			sh(t, dir, "update-ref", "refs/heads/item/"+item, writeObject(t, dir, "commit", []byte(raw)))
		}, "does not start from a commit of main"},
		"a trailer": {func(t *testing.T, dir string) {
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), honest, honest, "", "Add\n\nReviewed-by: Bob <bob@example.com>\n")
		}, "carries a trailer or an attribution line"},
	} {
		t.Run(name, func(t *testing.T) {
			r, tip := project(t)
			dir := clone(t, r)
			before := objects(t, r.Path)
			c.make(t, dir)
			_, err := r.Take(ctx, item, bundle(t, dir))
			var no *RefusedError
			if !errors.As(err, &no) || !strings.Contains(no.Why, c.want) {
				t.Fatalf("got %v, want a refusal with %q", err, c.want)
			}
			if strings.Contains(no.Why, "hidden") {
				t.Errorf("the refusal repeats what it refuses: %s", no.Why)
			}
			if now := objects(t, r.Path); len(now) != len(before) {
				t.Errorf("the project gained %d objects of a refused head", len(now)-len(before))
			}
			mainAt(t, r, tip)
		})
	}
}

// TestAnHonestRangeComesInAsItWas: the same files, modes and messages, one
// commit for each, in order, on one line of parents, the owner's and plain.
func TestAnHonestRangeComesInAsItWas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	dir := clone(t, r)
	before := objects(t, r.Path)

	write(t, dir, "bin/run.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(dir, "bin/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-qm", "Add a program and a link\n\nWith a body.\n\n  And a line that starts with blanks.")
	// names that read like an option, and ones git quotes
	for _, name := range []string{"--help", "-z", "src/--exec=x", "t\tab", "caf\u00e9/\"q\".txt", "line\nbreak"} {
		write(t, dir, name, name)
	}
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-qm", "Add odd names")
	// a rename that changes only the case, which this disk cannot tell apart
	blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
	sh(t, dir, "update-index", "--force-remove", "a.txt")
	sh(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+blob+",A.txt")
	sh(t, dir, "commit", "-qm", "Rename a.txt")
	sh(t, dir, "commit", "-q", "--allow-empty", "-m", "Say why, with no file")
	// a large file that does not shrink
	big, sum := make([]byte, 0, 3<<20), sha256.Sum256([]byte("seed"))
	for len(big) < 3<<20 {
		big = append(big, sum[:]...)
		sum = sha256.Sum256(sum[:])
	}
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, dir, "add", "big.bin")
	sh(t, dir, "commit", "-qm", "Add a large file")
	// a branch of the worker's own, merged: its steps come in as the merge
	sh(t, dir, "checkout", "-q", "-b", "side", "HEAD~1")
	commit(t, dir, "side.txt", "side\n", "On the side")
	sh(t, dir, "checkout", "-q", "item/"+item)
	sh(t, dir, "merge", "-q", "--no-ff", "-m", "Merge the side", "side")
	from := commit(t, dir, "last.txt", "last\n", "Last")

	got, err := r.Take(ctx, item, bundle(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if n := written(t, r, before); n != 7 {
		t.Errorf("%d new commits, want 7", n)
	}
	const steps = "--format=%s%n%b%x00%T"
	want := strings.Split(sh(t, dir, "log", "--first-parent", steps, "main.."+from), "\x00")
	have := strings.Split(sh(t, r.Path, "log", steps, tip+".."+got.Head), "\x00")
	if len(want) != 8 || strings.Join(have, "|") != strings.Join(want, "|") { // 7 and the end
		t.Errorf("messages and trees\n%q\nwant\n%q", have, want)
	}
	if merges := sh(t, r.Path, "rev-list", "--merges", tip+".."+got.Head); merges != "" {
		t.Errorf("a commit of the lane has two parents: %s", merges)
	}
	if got, want := files(t, r.Path, got.Head), files(t, dir, from); got != want || !strings.Contains(got, "100755 blob") || !strings.Contains(got, "120000 blob") || !strings.Contains(got, "\tA.txt") || strings.Contains(got, "\ta.txt") {
		t.Errorf("files\n%s\nwant\n%s", got, want)
	}
	if !bytes.Equal(rawObject(t, r.Path, "blob", got.Head+":big.bin"), big) {
		t.Error("the large file is not what it was")
	}
	dates := strings.Fields(sh(t, r.Path, "log", "--format=%at %ct", tip+".."+got.Head))
	if want := strings.Fields(sh(t, dir, "log", "--first-parent", "--format=%ct %ct", "main.."+from)); strings.Join(dates, " ") != strings.Join(want, " ") {
		t.Errorf("dates %v, want the session's own %v", dates, want)
	}
}

// TestADateOutOfBoundsIsItsParents: a clock the session set does not land.
func TestADateOutOfBoundsIsItsParents(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	base := sh(t, r.Path, "show", "-s", "--format=%ct", tip)
	for name, when := range map[string]string{"the past": "1000000000 +0000", "the future": "4000000000 +0000", "no number": "soon"} {
		t.Run(name, func(t *testing.T) {
			dir := clone(t, r)
			who := "Alice <alice@example.com> " + when
			plant(t, dir, sh(t, dir, "rev-parse", "HEAD^{tree}"), who, who, "", "Add\n")
			got, err := r.Take(context.Background(), item, bundle(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			if at := sh(t, r.Path, "show", "-s", "--format=%at %ct", got.Head); at != base+" "+base {
				t.Errorf("dated %s, want its parent's %s", at, base)
			}
		})
	}
}

// TestRoundsRestartsAndAMovedMain: the clone keeps its own commits, and the
// lane writes the same ones for them every time it reads them.
func TestRoundsRestartsAndAMovedMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	dir := clone(t, r)
	commit(t, dir, "b.txt", "two\n", "Add b")
	file := bundle(t, dir)
	first, err := r.Take(ctx, item, file)
	if err != nil {
		t.Fatal(err)
	}
	// a restart in the middle: the same bundle, read again
	if again, err := r.Take(ctx, item, file); err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("a second reading took %+v, %v: want %+v", again, err, first)
	}
	// main moves under it
	moved := commit(t, r.Path, "c.txt", "three\n", "His own")
	// a second round: one more commit on what the clone has
	from := commit(t, dir, "b.txt", "two, mended\n", "Mend b")
	second, err := r.Take(ctx, item, bundle(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if second.From != from || second.Head == first.Head {
		t.Fatalf("took %+v", second)
	}
	if parent := sh(t, r.Path, "rev-parse", second.Head+"^"); parent != first.Head {
		t.Errorf("the second round stands on %.12s, want the first round's %.12s", parent, first.Head)
	}
	if n := sh(t, r.Path, "rev-list", "--count", moved+".."+second.Head); n != "2" {
		t.Errorf("%s commits to land, want 2", n)
	}
	m, err := r.Merge(ctx, item, second.Head)
	if err != nil || m.FF || m.Tip != moved {
		t.Fatalf("merge %+v, %v", m, err)
	}
	if err := r.Advance(ctx, m); err != nil {
		t.Fatal(err)
	}
	if got := files(t, r.Path, "main"); !strings.Contains(got, "\tb.txt") || !strings.Contains(got, "\tc.txt") {
		t.Errorf("main has\n%s", got)
	}
	// the session rebased on the moved main: what lands is what was gated
	sh(t, dir, "fetch", "-q", r.Path, "main")
	sh(t, dir, "rebase", "-q", "FETCH_HEAD")
	commit(t, dir, "d.txt", "four\n", "Add d")
	third, err := r.Take(ctx, item, bundle(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if m, err := r.Merge(ctx, item, third.Head); err != nil || !m.FF {
		t.Fatalf("merge %+v, %v", m, err)
	}
}

// TestAFolderIsNoFile: git's own bundle refuses a tree that names a folder as
// a file, and a bundle made by hand is read the same.
func TestAFolderIsNoFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	out := filepath.Join(t.TempDir(), "out")
	sh(t, filepath.Dir(out), "init", "-q", "--bare", out)
	var no *RefusedError
	if err := carry(ctx, r.Path, out, []string{sh(t, r.Path, "rev-parse", tip+"^{tree}")}); !errors.As(err, &no) || !strings.Contains(no.Why, "names as a file what is none") {
		t.Errorf("a folder: %v", err)
	}
	if err := carry(ctx, r.Path, out, []string{sh(t, r.Path, "rev-parse", tip+":a.txt")}); err != nil {
		t.Errorf("a file: %v", err)
	}
	if got := sh(t, out, "cat-file", "-p", sh(t, r.Path, "rev-parse", tip+":a.txt")); got != "one" {
		t.Errorf("the file came as %q", got)
	}
}

// TestTwoSpellingsOfAFolderComeIn: a Mac's disk puts them into one, whole. And
// two names of one file that a later commit parts are no fault of the head.
func TestTwoSpellingsOfAFolderComeIn(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	dir := clone(t, r)
	blob := sh(t, dir, "rev-parse", "HEAD:a.txt")
	pair := writeObject(t, dir, "tree", append(treeLine(t, "100644", "A.txt", blob), treeLine(t, "100644", "a.txt", blob)...))
	plant(t, dir, pair, honest, honest, "", "Add\n")
	one, two := writeObject(t, dir, "tree", treeLine(t, "100644", "x", blob)), writeObject(t, dir, "tree", treeLine(t, "100644", "y", blob))
	tree := writeObject(t, dir, "tree", append(treeLine(t, "40000", "Lib", one), treeLine(t, "40000", "lib", two)...))
	plant(t, dir, tree, honest, honest, "", "Part them\n")
	if got := files(t, r.Path, fetched(t, r, dir)); !strings.Contains(got, "Lib/x") || !strings.Contains(got, "lib/y") {
		t.Errorf("the head has %q", got)
	}
}
