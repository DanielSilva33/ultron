package lane

import (
	"context"
	"testing"
)

// TestMainsLock: a head brings no lock file of its own when it has main's, or
// the one main had where it left; a package.json that tells npm more is its own.
func TestMainsLock(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	dir := r.Path
	is := func(sha string) bool { return MainsLock(context.Background(), dir, r.Main, sha) }
	bare := commit(t, dir, "b.txt", "b\n", "No lock")
	commit(t, dir, packageJSON, `{"name":"demo-app"}`+"\n", "Manifest")
	old := commit(t, dir, packageLock, `{"packages":{}}`+"\n", "Lock")
	sh(t, dir, "checkout", "-q", "-b", "work")
	same := commit(t, dir, "c.txt", "c\n", "Code alone")
	sh(t, dir, "checkout", "-q", r.Main)
	commit(t, dir, packageLock, `{"packages":{"":{}}}`+"\n", "Another item's lock")
	if !is(old) || !is(same) {
		t.Errorf("main's lock is not main's: at its commit %v, on a branch of it %v", is(old), is(same))
	}
	sh(t, dir, "checkout", "-q", "work")
	asks := commit(t, dir, packageJSON, `{"name":"demo-app","overrides":{"a":"1"}}`+"\n", "Ask npm for more")
	sh(t, dir, "checkout", "-q", "-b", "other", same)
	locks := commit(t, dir, packageLock, `{"packages":{"node_modules/a":{}}}`+"\n", "A lock of its own")
	if is(asks) || is(locks) || is(bare) || is("f00") {
		t.Errorf("a writer's files are main's: package.json %v, the lock %v, none %v, no commit %v", is(asks), is(locks), is(bare), is("f00"))
	}
}
