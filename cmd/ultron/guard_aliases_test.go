package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What it prints goes into a rules file as it is.
func TestGuardAliasesPrintsAKeyOfTheRules(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\n[ \"$1 $2\" = \"-ic alias -L\" ] || exit 9\ncat <<'E'\nwelcome\nalias grhh='git reset --hard'\nalias -g G='| grep'\nalias two='a && b'\nalias odd='KEY=hidden\nE\n"
	if err := os.WriteFile(filepath.Join(bin, "zsh"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	var out, errs bytes.Buffer
	if code := guardMain([]string{"aliases"}, nil, &out, &errs); code != 0 {
		t.Fatal(code, errs.String())
	}
	if said := errs.String(); !strings.Contains(said, "not read: odd.") || strings.Contains(said, "hidden") || strings.Count(said, "\n") != 1 {
		t.Errorf("the name it could not read, and no word of its text: %q", said)
	}
	var got struct{ Aliases map[string]string }
	if err := json.Unmarshal([]byte("{"+out.String()+"}"), &got); err != nil {
		t.Fatal(err, out.String())
	}
	if a := got.Aliases; len(a) != 3 || a["grhh"] != "git reset --hard" || a["-g G"] != "| grep" || a["two"] != "a && b" {
		t.Errorf("%v", got.Aliases)
	}
}
