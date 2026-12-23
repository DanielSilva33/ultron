package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func TestLaneLogin(t *testing.T) {
	canary := "sk-ant-" + "oat01-" + strings.Repeat("a1", 12)
	for _, c := range []struct{ name, in, want string }{
		{"stored", "  " + canary + "\n", ""},
		{"empty", "\n", "does not hold one token"},
		{"two lines", canary + "\n" + canary + "\n", "does not hold one token"},
		{"another service's token", "ghp" + "_" + strings.Repeat("a1", 18), "does not hold one token"},
		{"an API key, which is billed apart", "sk-ant-" + "api03-" + strings.Repeat("a1", 24), "does not hold one token"},
		{"the kind alone", "sk-ant-" + "oat01-", "does not hold one token"},
		{"a sentence", "Your token is " + canary, "does not hold one token"},
	} {
		home := t.TempDir()
		src := filepath.Join(t.TempDir(), "in")
		if err := os.WriteFile(src, []byte(c.in), 0o600); err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err = laneLogin(home, nil, in, &out)
		in.Close()
		got, _ := config.ReadSecret(config.LaneLoginPath(home))
		if c.want == "" {
			if err != nil || got != canary {
				t.Errorf("%s: stored %v (%v)", c.name, got == canary, err)
			}
			if fi, err := os.Stat(config.LaneLoginPath(home)); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: mode %v (%v), want 0600", c.name, fi, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) || got != "" {
			t.Errorf("%s: got %v, stored %v; want %q and nothing stored", c.name, err, got != "", c.want)
		}
		if secret := strings.TrimSpace(c.in); secret != "" && (err != nil && strings.Contains(err.Error(), secret) || strings.Contains(out.String(), secret)) {
			t.Errorf("%s: the token was printed", c.name)
		}
	}
	null, err := os.Open(os.DevNull) // a character device, as a terminal is
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if err := laneLogin(t.TempDir(), nil, null, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "is a terminal") {
		t.Errorf("a terminal: got %v", err)
	}
	if err := laneLogin(t.TempDir(), []string{canary}, null, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "takes no argument") || strings.Contains(err.Error(), canary) {
		t.Errorf("an argument: got %v", err)
	}
}
