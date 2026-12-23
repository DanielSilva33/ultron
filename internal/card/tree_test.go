package card

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// landRepo is a repository with one commit on main and a branch "item" two
// commits ahead of it; main is checked out.
func landRepo(t *testing.T) (dir, head string) {
	t.Helper()
	hermetic(t)
	dir = realTemp(t)
	run(t, dir, "init", "-q", "-b", "main")
	commit(t, dir, "README.md", "first")
	run(t, dir, "checkout", "-q", "-b", "item")
	commit(t, dir, "a.txt", "item one")
	commit(t, dir, "b.txt", "item two")
	head = run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "checkout", "-q", "main")
	return dir, head
}

func commit(t *testing.T, dir, file, msg string) string {
	t.Helper()
	write(t, dir, file, msg+"\n")
	run(t, dir, "add", file)
	run(t, dir, "commit", "-q", "-m", msg)
	return run(t, dir, "rev-parse", "HEAD")
}

// ULT-A1 a4: the landing proof. Main holds the head when it is an ancestor
// joined by a merge of the head itself, or when a commit main gained has
// the head's very tree (a squash). Anything else is not landed.
func TestLanded(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		// do merges, or does not, and names the commit Landed must return
		// ("" when it must refuse with want).
		do   func(t *testing.T, dir, head string) string
		main string
		want string
	}{
		{name: "an unmerged head", do: func(t *testing.T, dir, _ string) string {
			commit(t, dir, "c.txt", "other work")
			return ""
		}, want: "holds neither"},
		{name: "a fast-forward", do: func(t *testing.T, dir, head string) string {
			run(t, dir, "merge", "-q", "--ff-only", "item")
			commit(t, dir, "c.txt", "later work")
			return head
		}},
		{name: "main at the head", do: func(t *testing.T, dir, head string) string {
			run(t, dir, "merge", "-q", "--ff-only", "item")
			return head
		}},
		{name: "a merge commit", do: func(t *testing.T, dir, _ string) string {
			commit(t, dir, "c.txt", "other work")
			run(t, dir, "merge", "-q", "--no-ff", "-m", "merge item", "item")
			at := run(t, dir, "rev-parse", "HEAD")
			commit(t, dir, "d.txt", "later work")
			return at
		}},
		{name: "a merge of a later commit of the branch", do: func(t *testing.T, dir, _ string) string {
			run(t, dir, "checkout", "-q", "item")
			commit(t, dir, "e.txt", "not gated")
			run(t, dir, "checkout", "-q", "main")
			commit(t, dir, "c.txt", "other work")
			run(t, dir, "merge", "-q", "--no-ff", "-m", "merge item", "item")
			return ""
		}, want: "merged a later commit of the branch"},
		{name: "a squash with the head's tree", do: func(t *testing.T, dir, _ string) string {
			run(t, dir, "merge", "-q", "--squash", "item")
			run(t, dir, "commit", "-q", "-m", "item, squashed")
			at := run(t, dir, "rev-parse", "HEAD")
			commit(t, dir, "d.txt", "later work")
			return at
		}},
		{name: "a squash onto a main that moved", do: func(t *testing.T, dir, _ string) string {
			commit(t, dir, "c.txt", "other work")
			run(t, dir, "merge", "-q", "--squash", "item")
			run(t, dir, "commit", "-q", "-m", "item, squashed")
			return ""
		}, want: "holds neither"},
		{name: "a squash of part of it", do: func(t *testing.T, dir, _ string) string {
			run(t, dir, "merge", "-q", "--squash", "item~1")
			run(t, dir, "commit", "-q", "-m", "half the item")
			return ""
		}, want: "holds neither"},
		{name: "a branch that is not there", main: "trunk", do: func(t *testing.T, dir, _ string) string {
			run(t, dir, "merge", "-q", "--ff-only", "item")
			return ""
		}, want: `no commit at local branch "trunk"`},
		{name: "another branch than the one merged into", main: "release", do: func(t *testing.T, dir, _ string) string {
			run(t, dir, "branch", "release")
			run(t, dir, "merge", "-q", "--ff-only", "item")
			return ""
		}, want: "holds neither"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, head := landRepo(t)
			want := c.do(t, dir, head)
			main := c.main
			if main == "" {
				main = "main"
			}
			got, err := Repo{Path: dir, Main: main}.Landed(ctx, head)
			if want != "" {
				if err != nil || got != want {
					t.Fatalf("landed %q, %v; want %s", got, err, want)
				}
				return
			}
			if err == nil || got != "" || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("landed %q, %v; want a refusal with %q", got, err, c.want)
			}
			if is := errors.Is(err, ErrNotLanded); is != (c.main != "trunk") {
				t.Errorf("ErrNotLanded: %v for %v", is, err)
			}
		})
	}
	// A head the repository never saw.
	dir, _ := landRepo(t)
	if got, err := (Repo{Path: dir, Main: "main"}).Landed(ctx, strings.Repeat("a", 40)); !errors.Is(err, ErrNotLanded) || got != "" || !strings.Contains(err.Error(), "does not hold aaaaaaaaaaaa") {
		t.Errorf("an unknown head: %q, %v", got, err)
	}
	inside := filepath.Join(dir, "sub")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{t.TempDir(), inside} {
		if _, err := (Repo{Path: p, Main: "main"}).Landed(ctx, strings.Repeat("a", 40)); err == nil || !strings.Contains(err.Error(), "is not the top of a git work tree") {
			t.Errorf("a path that is no repository's top: %v", err)
		}
	}
}

func TestRemotes(t *testing.T) {
	dir, _ := landRepo(t)
	got := func(dir string) string {
		t.Helper()
		names, err := Remotes(context.Background(), dir)
		if err != nil {
			return err.Error()
		}
		return strings.Join(names, " ")
	}
	if s := got(dir); s != "" {
		t.Fatalf("a fresh repository has %q", s)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if s := got(filepath.Join(dir, "sub")); !strings.Contains(s, "not the top of a git work tree") {
		t.Fatalf("a folder inside: %q", s)
	}
	run(t, dir, "remote", "add", "origin", "https://example.com/x.git")
	// One that an included file brings counts too.
	write(t, dir, ".git/more", "[remote \"backup\"]\n\turl = /tmp/x\n")
	run(t, dir, "config", "include.path", "more")
	if s := got(dir); s != "backup origin" {
		t.Fatalf("got %q, want both remotes", s)
	}
}
