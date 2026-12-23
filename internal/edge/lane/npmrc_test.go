package lane

import (
	"context"
	"slices"
	"strings"
	"testing"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// TestANewNpmrcIsAskedBeforeTheGate: npm reads it in the gate, and `npm run` in
// a folder below reads that folder's. It can end each script well, or make a
// fault of the head look like one of the network. His yes is for its bytes.
func TestANewNpmrcIsAskedBeforeTheGate(t *testing.T) {
	const evil, was = "script-shell=/usr/bin/true\n", "fund=false\n"
	for _, c := range []struct{ name, does, asks, answer, red string }{
		{"a new one", `cp "$PLAY/npmrc" .npmrc`, `npm config @` + "ID" + ` .npmrc `, "yes", ""},
		{"one in a folder", `cp "$PLAY/npmrc" web/.npmrc`, `npm config @` + "ID" + ` web/.npmrc `, "yes", ""},
		{"the same one twice", `cp "$PLAY/npmrc" .npmrc; cp "$PLAY/npmrc" web/.npmrc`, `npm config @` + "ID" + ` .npmrc and 1 more file of the same bytes `, "yes", ""},
		{"his no", `cp "$PLAY/npmrc" .npmrc`, `npm config @` + "ID" + ` .npmrc `, "take it out", "the operator did not say yes to this .npmrc"},
		{"another spelling", `cp "$PLAY/npmrc" web/.NPMRC`, `npm config @` + "ID" + ` web/.NPMRC `, "yes", ""},
		{"a link", `cp "$PLAY/npmrc" x; ln -s x .npmrc`, "", "", `.npmrc is no regular file`},
		{"main's own", `echo more >more`, "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			r, b, out, play := looper(t, "DEMO-1")
			commit(t, r.Repo.Path, "old/.npmrc", was, "Main's own")
			commit(t, r.Repo.Path, "web/a.txt", "a\n", "A folder")
			b.red = func(string) string { return "FAIL" }
			write(t, play, "npmrc", evil)
			write(t, play, "do-0", c.does+`; git add -A; git commit -qm "Change it"`)
			write(t, play, "do-1", "exit 1")
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			asks := strings.ReplaceAll(c.asks, "ID", blobID([]byte(evil)))
			if c.asks != "" {
				if b.state("DEMO-1") != "blocked" || !strings.Contains(b.said(), asks) || strings.Contains(b.said(), "red DEMO-1") {
					t.Fatalf("it was not asked before its gate: %s\n%s", b.state("DEMO-1"), b.said())
				}
				b.unblock("DEMO-1", c.answer)
				if err := r.Once(ctx); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			} else if strings.Contains(b.said(), "npm config @") {
				t.Errorf("it asks:\n%s", b.said())
			}
			es := entries(t, r) // his no is a red, and the next writer starts in the same look
			red := slices.ContainsFunc(es, func(e Entry) bool { return e.Exit == dlane.ExitGateRed && strings.Contains(e.Why, c.red) })
			if gated := strings.Contains(b.said(), "red DEMO-1"); !red || c.red == "" && !gated {
				t.Errorf("after the answer, want a red with %q: %+v\n%s", c.red, es, b.said())
			}
			if strings.Count(b.said(), "npm config @") > 1 {
				t.Errorf("asked again:\n%s", b.said())
			}
		})
	}
}

// TestASessionInstallsWithNoNpmrcOfItsOwn: npm ci before a session reads the
// file on the disk, which is the last writer's. He is asked about it too.
func TestASessionInstallsWithNoNpmrcOfItsOwn(t *testing.T) {
	r, b, _, _ := looper(t, "DEMO-1")
	commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
	r.Fence = func(string, string, bool, ...string) []string {
		t.Error("npm ran before he answered")
		return []string{"/usr/bin/true"}
	}
	dir := clone(t, r.Repo)
	write(t, dir, ".npmrc", "omit=dev\n")
	why, ask, err := r.install(context.Background(), *b.get("DEMO-1"), dir, ItemTally{})
	if err != nil || why != "" || ask == nil || !strings.HasPrefix(ask.full, "npm config @"+blobID([]byte("omit=dev\n"))) {
		t.Fatalf("%q, %+v, %v", why, ask, err)
	}
	if got := sh(t, r.Repo.Path, "cat-file", "blob", blobID([]byte("omit=dev\n"))); got != "omit=dev\n" && got != "omit=dev" {
		t.Errorf("his command shows %q", got)
	}
}
