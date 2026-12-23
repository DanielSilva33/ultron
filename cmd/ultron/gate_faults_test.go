package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGateSaysWhoseLockItIs: the fence learns from the gate that the lock
// file is main's, and only then is a package the registry does not give now
// a gate that did not run.
func TestGateSaysWhoseLockItIs(t *testing.T) {
	g := newFencedGate(t)
	said := filepath.Join(g.base, "said")
	fenceWrite(t, g.ultron, "#!/bin/sh\necho \"[$"+mainsLockEnv+"]\" >"+said+"\n")
	add := func(branch, lock string) {
		gitIn(t, g.dir, "checkout", "-q", branch)
		if err := os.WriteFile(filepath.Join(g.dir, "package-lock.json"), []byte(lock), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, g.dir, "add", ".")
		gitIn(t, g.dir, "commit", "-q", "-m", "lock")
	}
	want := func(want string) {
		t.Helper()
		if code, _, err := g.run(t, "demo-app", g.argv("--npm-ci", "--", "/usr/bin/true")); err != nil || code != gateExitGreen {
			t.Fatalf("exit %d, %v", code, err)
		}
		if b, _ := os.ReadFile(said); strings.TrimSpace(string(b)) != want {
			t.Errorf("the fence is told %q, want %q", b, want)
		}
	}
	add("item", `{"packages":{"node_modules/a":{}}}`)
	want("[]")
	add("main", `{"packages":{}}`)
	gitIn(t, g.dir, "checkout", "-q", "-b", "next")
	gitIn(t, g.dir, "commit", "-q", "--allow-empty", "-m", "code")
	want("[1]")

	for code, c := range map[string]struct{ mains, own bool }{"E404": {false, true}, "EINTEGRITY": {false, true}, "EUSAGE": {true, true}, "E401": {}} {
		text := "npm error code " + code + "\nnpm error it\n"
		if mains, own := npmRefused(text, true) != "", npmRefused(text, false) != ""; mains != c.mains || own != c.own {
			t.Errorf("%s is refused %v with main's lock and %v with the head's own, want %v", code, mains, own, c)
		}
	}
}
