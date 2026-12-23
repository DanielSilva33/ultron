package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A git that fails says nothing about the file. Read as "not there" on both
// sides, a change of a held key would be no change at all; read as a change,
// it would be a question about nothing.
func TestAFailedReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	head := commit(t, r.Path, "package.json", `{"scripts": {"a": "b"}}`+"\n", "Add")
	m, hold := Merge{Tip: tip, SHA: head}, []string{"**/package.json#scripts"}
	if held, err := r.Held(ctx, m, hold); err != nil || len(held) != 1 {
		t.Fatalf("anchor: %+v %v", held, err)
	}
	if v, err := r.jsonKey(ctx, tip, "none.json", "scripts"); v != nil || err != nil {
		t.Errorf("a file that is not there: %v %v", v, err)
	}
	sub := []string{"update-index", "--add", "--cacheinfo", "160000," + tip + ",sub/package.json"}
	sh(t, r.Path, sub...)
	sh(t, r.Path, "commit", "-qm", "A submodule")
	if v, err := r.jsonKey(ctx, "HEAD", "sub/package.json", "scripts"); err != nil || v == nil {
		t.Errorf("a submodule under that name: %v %v, want a value that equals nothing", v, err)
	}
	blob := sh(t, r.Path, "rev-parse", head+":package.json")
	if err := os.Remove(filepath.Join(r.Path, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := r.jsonKey(ctx, head, "package.json", "scripts"); err == nil || !strings.Contains(err.Error(), "git cat-file") {
		t.Errorf("a file git cannot read: %v", err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.jsonKey(gone, tip, "package.json", "scripts"); err == nil {
		t.Error("a list git cannot read is no error")
	}
}

// TestAPathIsNoPattern: git reads a leading colon as magic, and would look for
// another file than the one that changed.
func TestAPathIsNoPattern(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	dst := clone(t, r)
	paths := []string{":x/package.json", ":(top)y/package.json", "[z]/package.json"}
	for _, p := range paths {
		commit(t, dst, p, `{"scripts": {"a": "b"}}`+"\n", "Add")
	}
	head, err := r.Fetch(context.Background(), item, bundle(t, dst))
	if err != nil {
		t.Fatal(err)
	}
	held, err := r.Held(context.Background(), Merge{Tip: tip, SHA: head}, []string{"**/package.json#scripts"})
	if err != nil || len(held) != len(paths) {
		t.Errorf("held %+v, %v: want all of %q", held, err, paths)
	}
}
