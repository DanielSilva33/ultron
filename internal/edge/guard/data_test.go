package guard

import (
	"os"
	"path/filepath"
	"testing"
)

// A word is a command only where something runs it: behind a program known to
// start its words, and as the first word behind one nobody knows.
func TestTheWordsOfAScriptAreData(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "demo-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	api := filepath.Join(root, "demo-api")
	g := newGuard(t, exampleRules(t), root)
	for _, c := range []struct {
		command string
		refused bool
	}{
		{"n() { python3 nc.py \"$@\"; }; n internal/lane.go 'a = 6' ultron docs", false}, {"sub README.md ultron halt", false},
		{"qa-env.sh node bin/qa.mjs run --suite security --tag exports", false}, {"build.sh dist ultron halt", false},
		{"python3 nc.py ultron halt", false}, {"node bin/qa.mjs run --suite security --no-load", false}, {"perl -e 1 make run", false},
		{"mytool --suite security", false}, {"mytool security", false}, {"mytool -v ultron", false}, {"go vet ./... ultron halt", false},

		{"/tmp/t.sh ./cmd/ultron Harvest", false}, {"t ./cmd/ultron/ -run X", false}, {"W=.claude/bin/ultron-env; r $W go vet ./...", false},
		{"r demo-api-env DEMO-1 1 go vet ./...", false}, {"W=.claude/bin/demo-api-env; r $W DEMO-1 1 make run", true}, {"r ultron-env ultron halt", true},

		{"mytool ultron halt", true}, {"mytool security dump-keychain", true}, {"mytool make run", true}, {"wrap.sh make run", true},
		{"mytool -q make run", true}, {"mytool -n 5 make run", true}, {"f() { \"$@\"; }; f make run", true},
		{"arch -arm64 make run", true}, {"flock /tmp/l make run", true}, {"lockf -k -t 5 /tmp/l make run", true}, {"script -q /dev/null make run", true},
		{"watch -n 5 'make run'", true}, {"python3 - <<E | sh\nmake run\nE", true}, {"mytool sh -c 'make run'", true}, {"mytool x eval make run", true},
		{"mytool env X=1 make run", true}, {"if true { timeout 5 make run }", true},
	} {
		if v, err := g.Check(bashCall(c.command, "backend-dev", api)); err != nil || v.Denied() != c.refused {
			t.Errorf("%q: refused %v, want %v: %s %v", c.command, v.Denied(), c.refused, v.Reason, err)
		}
	}
}

// The list of programs whose words are data is the project's to change.
func TestTheRulesNameTheProgramsWhoseWordsAreData(t *testing.T) {
	g := newGuard(t, exampleRules(t), t.TempDir())
	ask := func() bool {
		v, err := g.Check(bashCall("cargo ultron halt; pip ultron halt", "backend-dev", g.Root))
		if err != nil {
			t.Fatal(err)
		}
		return v.Denied()
	}
	if !ask() {
		t.Error("cargo is on no list by default, and was not asked")
	}
	if g.DataPrograms = &[]string{"cargo", "pip"}; ask() {
		t.Error("the words behind a program of the list were asked")
	}
	if g.DataPrograms = &[]string{"cargo"}; !ask() {
		t.Error("the list stands in the place of the default, and pip is not on it")
	}
	// docs/guards.md warns of it.
	for listed, refused := range map[string]bool{"cargo": true, "flock": false} {
		g.DataPrograms = &[]string{listed}
		if v, err := g.Check(bashCall("flock /tmp/l ultron halt", "backend-dev", g.Root)); err != nil || v.Denied() != refused {
			t.Errorf("a starter, with %s on the list: refused %v, %v", listed, v.Denied(), err)
		}
	}
}
