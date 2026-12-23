package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A Mac before an install and after an uninstall is the same Mac, but for
// what the uninstall says it keeps. The binary is built and checked for real.
func TestInstallThenUninstallLeavesNothing(t *testing.T) {
	repo, _ := checkoutCopy(t)
	installHome(t) // keeps the Go caches out of the next home
	m, j, e := newMac(t), newJobs(t), &engine{}
	noDocker(t, e.docker)
	putFile(t, m.settings(), "{\n    \"hooks\": {\n        \"Stop\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"say done\"}]}],\n        \"PreToolUse\": []\n    },\n    \"model\": \"opus\"\n}", 0o644)
	m.blocks(t)
	if err := os.Remove(m.layout().Bin); err != nil { // newMac's stand-in
		t.Fatal(err)
	}
	for _, d := range []string{"Library/LaunchAgents", "Library/Logs", ".local/share"} { // a Mac in use has them
		if err := os.MkdirAll(filepath.Join(m.user, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	before := tree(t, m.user)

	answer(t, true)
	var out bytes.Buffer
	for range 2 {
		if err := installCmd(t.Context(), []string{"--from", repo}, j.ctl, 0, &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
	}
	t.Logf("the install:\n%s", out.String())
	if n := strings.Count(m.settingsText(t), "bin/ultron"); n != 12 || len(j.loaded) != 3 {
		t.Fatalf("%d entries, jobs %v", n, j.loaded)
	}
	if said, err := m.doctor(t); err != nil {
		t.Fatalf("the doctor after an install: %v\n%s", err, said)
	}
	for _, l := range []string{"agent", "index", "backup"} { // as the jobs write them
		putFile(t, filepath.Join(m.user, "Library", "Logs", "ultron-"+l+".log"), "x", 0o600)
	}

	said, err := m.uninstall(t, j)
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	t.Logf("the uninstall:\n%s", said)
	var copies []string
	for _, p := range differ(before, tree(t, m.user)) {
		if p == "Library/Application Support" || strings.HasPrefix(p, "Library/Application Support/go") {
			continue // Go's own, any `go build` makes it
		}
		if !strings.HasPrefix(p, ".claude/settings.json.ultron-") || !strings.Contains(said, filepath.Base(p)) {
			t.Errorf("%s is not as it was, and the uninstall did not say so\n%s", p, said)
			continue
		}
		copies = append(copies, p)
	}
	if len(copies) != 2 || len(j.loaded) != 0 {
		t.Errorf("copies %q, jobs %v", copies, j.loaded)
	}
	if b, err := os.ReadFile(filepath.Join(m.user, slices.Min(copies))); err != nil || m.settingsText(t) != string(b) {
		t.Error(errors.Join(err, errors.New("the first copy is not the file he had")))
	}
}
