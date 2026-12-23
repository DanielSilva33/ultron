package card

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// looseObject writes body under sha's name in dir's object store, whatever
// sha the body really has.
func looseObject(t *testing.T, dir, kind, sha, body string) {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	fmt.Fprintf(w, "%s %d\x00%s", kind, len(body), body)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, ".git", "objects", sha[:2], sha[2:])
	_ = os.Remove(p)
	if err := os.WriteFile(p, b.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
}

// forgedCommit is sha's commit with head added to its parents, bytes that
// do not hash to sha.
func forgedCommit(t *testing.T, dir, sha, head string) (forged, real string) {
	t.Helper()
	real = run(t, dir, "cat-file", "commit", sha) + "\n"
	forged = strings.Replace(real, "\nauthor ", "\nparent "+head+"\nauthor ", 1)
	if forged == real {
		t.Fatal("the commit has no author line to forge at")
	}
	return forged, real
}

// ULT-A1 M2: whoever can write the repository can make its git say that
// main holds the head. Each route is believed there (the anchor) and
// refused by the proof.
func TestLandedIsNotFooledByTheRepository(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		forge func(t *testing.T, dir, tip, head string)
		// notLanded: the proof reads main and finds no head in it. The
		// others cannot be read as history at all, which is an error too.
		notLanded bool
	}{
		{"git replace --graft", func(t *testing.T, dir, tip, head string) {
			run(t, dir, "replace", "--graft", tip, tip+"^", head)
		}, true},
		{"info/grafts", func(t *testing.T, dir, tip, head string) {
			write(t, dir, ".git/info/grafts", tip+" "+run(t, dir, "rev-parse", tip+"^")+" "+head+"\n")
		}, true},
		{"a forged commit-graph", func(t *testing.T, dir, tip, head string) {
			forged, real := forgedCommit(t, dir, tip, head)
			looseObject(t, dir, "commit", tip, forged)
			run(t, dir, "commit-graph", "write", "--reachable")
			looseObject(t, dir, "commit", tip, real)
		}, true},
		{"a forged loose object at the tip", func(t *testing.T, dir, tip, head string) {
			forged, _ := forgedCommit(t, dir, tip, head)
			looseObject(t, dir, "commit", tip, forged)
		}, false},
		{"a forged loose object under the tip", func(t *testing.T, dir, tip, head string) {
			forged, _ := forgedCommit(t, dir, tip, head)
			looseObject(t, dir, "commit", tip, forged)
			commit(t, dir, "d.txt", "later work")
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, head := landRepo(t)
			tip := commit(t, dir, "c.txt", "other work")
			if _, err := (Repo{Path: dir, Main: "main"}).Landed(ctx, head); !errors.Is(err, ErrNotLanded) {
				t.Fatalf("before the forgery: %v, want not landed", err)
			}
			c.forge(t, dir, tip, head)
			cmd := exec.Command("git", "merge-base", "--is-ancestor", head, "main")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the repository itself does not believe the forgery: %v %s", err, out)
			}
			got, err := Repo{Path: dir, Main: "main"}.Landed(ctx, head)
			if err == nil || got != "" || errors.Is(err, ErrNotLanded) != c.notLanded {
				t.Fatalf("landed %q, %v; want a refusal, ErrNotLanded %v", got, err, c.notLanded)
			}
		})
	}
}

// ULT-A1 M2: with a remote configured the local main proves nothing, in
// either direction; without one it is what there is, and Proof says so.
func TestLandedReadsTheRemoteWhenThereIsOne(t *testing.T) {
	ctx := context.Background()
	dir, head := landRepo(t)
	remote := filepath.Join(realTemp(t), "origin.git")
	run(t, dir, "clone", "-q", "--bare", dir, remote)
	local, far := Repo{Path: dir, Main: "main"}, Repo{Path: dir, Main: "main", Remote: remote}
	if local.Proof() != "local" || far.Proof() != "remote" {
		t.Errorf("Proof() = %q without a remote, %q with one", local.Proof(), far.Proof())
	}

	// The writer moves the local main onto the head.
	run(t, dir, "merge", "-q", "--ff-only", "item")
	if got, err := local.Landed(ctx, head); err != nil || got != head {
		t.Fatalf("the moved local main: %q, %v; the route moves nothing", got, err)
	}
	if got, err := far.Landed(ctx, head); !errors.Is(err, ErrNotLanded) || got != "" || !strings.Contains(err.Error(), "remote main") {
		t.Errorf("landed %q, %v; want not landed on the remote main", got, err)
	}

	// Merged at the remote, the local main behind.
	run(t, dir, "push", "-q", remote, "item:main")
	run(t, dir, "reset", "-q", "--hard", "HEAD~2")
	if got, err := far.Landed(ctx, head); err != nil || got != head {
		t.Errorf("merged at the remote: %q, %v; want %s", got, err, head)
	}
	// Any other transport than file, https and ssh is off.
	if _, err := (Repo{Path: dir, Main: "main", Remote: "ext::sh -c true"}).Landed(ctx, head); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("an ext:: remote: %v, want transport not allowed", err)
	}
}

// Tip reads main where a proof does: at the remote when there is one,
// whatever the work tree has checked out, and never a ref that only ends in
// the branch's name.
func TestTipOfMain(t *testing.T) {
	ctx := context.Background()
	dir, head := landRepo(t)
	remote := filepath.Join(realTemp(t), "origin.git")
	run(t, dir, "clone", "-q", "--bare", dir, remote)
	was := run(t, dir, "rev-parse", "main")
	run(t, dir, "push", "-q", remote, "item:refs/heads/a/refs/heads/main")
	local, far := Repo{Path: dir, Main: "main"}, Repo{Path: dir, Main: "main", Remote: remote}
	for _, r := range []Repo{local, far} {
		if got, err := r.Tip(ctx); err != nil || got != was {
			t.Errorf("%s tip %q, %v; want %s", r.Proof(), got, err, was)
		}
	}
	run(t, dir, "push", "-q", remote, "item:main")
	if got, err := far.Tip(ctx); err != nil || got != head {
		t.Errorf("remote tip %q, %v; want %s", got, err, head)
	}
	if got, err := local.Tip(ctx); err != nil || got != was {
		t.Errorf("local tip %q, %v; want %s", got, err, was)
	}
	for _, r := range []Repo{{Path: dir, Main: "gone"}, {Path: dir, Main: "gone", Remote: remote}} {
		if got, err := r.Tip(ctx); err == nil || got != "" || !strings.Contains(err.Error(), `branch "gone"`) {
			t.Errorf("%s: %q, %v; want an error naming the branch", r.Proof(), got, err)
		}
	}
	if top, err := local.Local(ctx, head); err != nil || !sameFile(top, dir) {
		t.Errorf("Local: %q, %v", top, err)
	}
	if _, err := local.Local(ctx, strings.Repeat("e", 40)); err == nil || !strings.Contains(err.Error(), "fetch it first") {
		t.Errorf("a sha the repository lacks: %v", err)
	}
}
