package lane

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestOnlyTheLanesOwnHeadIsPublished: a commit he names by hand never went
// through the take, and git hides from checkRange what a tree or an author
// line may hold. Where commits are published only the item's own head lands.
func TestOnlyTheLanesOwnHeadIsPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	dir := clone(t, r)
	taken := commit(t, dir, "b.txt", "b\n", "Add")
	taken = fetched(t, r, dir)
	blob := sh(t, r.Path, "rev-parse", "HEAD:a.txt")
	by := func(author string, tree string) string {
		return writeObject(t, r.Path, "commit", []byte("tree "+tree+"\nparent "+tip+"\nauthor "+author+"\ncommitter "+honest+"\n\nAdd\n"))
	}
	heads := map[string]string{
		"digits before a mode": by(honest, writeObject(t, r.Path, "tree", treeLine(t, "0000100644", "a.txt", blob))),
		"blanks in the author": by(strings.Replace(honest, "Alice <", "Alice   <", 1), sh(t, r.Path, "rev-parse", "HEAD^{tree}")),
		"an honest one":        by(honest, sh(t, r.Path, "rev-parse", "HEAD^{tree}")),
	}
	for name, head := range heads {
		if _, err := r.Merge(ctx, item, head); err != nil {
			t.Errorf("%s, and nothing is published: %v", name, err)
		}
	}
	r.Public = NewMachine("/Users/alice", "alice")
	for name, head := range heads {
		if _, err := r.Merge(ctx, item, head); !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), "is not the head the lane wrote for "+item) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := r.Merge(ctx, "DEMO-9", head); !errors.As(err, new(*RefusedError)) {
			t.Errorf("%s, of an item with no head: %v", name, err)
		}
	}
	m, err := r.Merge(ctx, item, taken)
	if err != nil || !m.FF {
		t.Fatalf("its own head: %+v, %v", m, err)
	}
	if err := r.Advance(ctx, m); err != nil {
		t.Fatal(err)
	}
	sh(t, r.Path, "update-ref", "-d", Ref(item))
	if m, err := r.Merge(ctx, item, taken); err != nil || !m.Done {
		t.Errorf("one main has already: %+v, %v", m, err)
	}
}
