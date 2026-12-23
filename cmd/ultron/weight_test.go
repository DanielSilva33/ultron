package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// What the README promises to stay under is what compose and the bench hold.
func TestWeightBoundsAreTheReadmes(t *testing.T) {
	compose, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	row := func(name string) string {
		_, r, _ := strings.Cut(string(readme), "\n| "+name+" |")
		r, _, _ = strings.Cut(r, "\n")
		return r
	}
	for _, c := range []struct{ service, mb, row string }{ // migrate runs once and ends
		{"ultron-pg", "512", "Postgres, in Docker"},
		{"brain", "128", "The brain and its board, in Docker"},
		{"embedder", "768", "Search by meaning, if you choose it"},
	} {
		if b := composeBlock(t, string(compose), "services", c.service); strings.Count(b, "\n    mem_limit: "+c.mb+"m\n") != 1 {
			t.Errorf("deploy/compose.yaml does not hold %s to %s MB", c.service, c.mb)
		}
		if r := row(c.row); !strings.Contains(r, "at most "+c.mb+" MB") {
			t.Errorf("the README does not promise at most %s MB for %s: %q", c.mb, c.service, r)
		}
	}
	// The gate's hook bench holds the hook to this one.
	if r, want := row("The hook, on each Claude Code event"), fmt.Sprintf("at most %d ms for 95 of 100 events", hookInProcP95Budget.Milliseconds()); !strings.Contains(r, want) {
		t.Errorf("the README does not promise %q: %q", want, r)
	}
}

// Without it the Go from Homebrew ends the README's first `go run`.
func TestReadmeInstallLetsGoFetchItsVersion(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, _ := strings.Cut(string(readme), "\n## Install\n")
	_, block, _ = strings.Cut(block, "```sh\n")
	if !strings.HasPrefix(block, "export GOTOOLCHAIN=auto\ngit clone ") {
		t.Errorf("the Install block begins with %.60q", block)
	}
	if strings.Contains(string(readme), "go env -w") {
		t.Error("the README changes a setting of Go for good")
	}
}
