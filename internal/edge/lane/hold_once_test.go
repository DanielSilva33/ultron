package lane

import (
	"context"
	"os"
	"testing"
)

// TestAFileIsReadOnce: package.json costs two git calls for a commit, not two
// for each key that is held, and a git that failed is asked again.
func TestAFileIsReadOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	next := commit(t, r.Path, "package.json", `{"scripts":{"test":"true"}}`, "Change it")
	at, away := r.once(), r.Path+".away"
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(r.Path, away)
	if _, err := at.jsonKey(ctx, tip, "package.json", "scripts"); err == nil {
		t.Fatal("it was read with no repository there: this proves nothing")
	}
	move(away, r.Path)
	want := map[string]string{tip: "vitest", next: "true"}
	read := func(when string) {
		t.Helper()
		for rev, script := range want {
			v, err := at.jsonKey(ctx, rev, "package.json", "scripts")
			if got, _ := v.(map[string]any); err != nil || got["test"] != script {
				t.Errorf("%s: %.12s has %v, %v, want %q", when, rev, v, err, script)
			}
			if raw, kind, err := at(ctx, rev, "none.json"); raw != "" || kind != "" || err != nil {
				t.Errorf("%s: a file that is not there: %q %q %v", when, raw, kind, err)
			}
		}
	}
	read("first")
	move(r.Path, away)
	read("with no repository to ask")
}
