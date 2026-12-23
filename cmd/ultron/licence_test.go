package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// portedFrom is the first line of a file that came from another project.
var portedFrom = regexp.MustCompile(`(?m)^(?://|/\*|#|--) Ported from ([A-Za-z0-9._/-]+) `)

// The licence is MIT, and each project code came from is in THIRD_PARTY.md
// with the text of its licence.
func TestLicences(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const grant = "Permission is hereby granted, free of charge, to any person obtaining a copy"
	if s := read("LICENSE"); !strings.HasPrefix(s, "MIT License\n\nCopyright (c) 2026 ") || !strings.Contains(s, grant) || !strings.Contains(s, "OUT OF OR IN CONNECTION WITH THE SOFTWARE") {
		t.Error("LICENSE is not the MIT text")
	}
	list := read("THIRD_PARTY.md")
	texts := regexp.MustCompile(`\]\((web/THIRD_PARTY/([A-Za-z0-9._-]+)/LICENSE)\)`).FindAllStringSubmatch(list, -1)
	listed := map[string]bool{}
	for _, m := range texts {
		listed[m[2]] = true
		s := read(m[1])
		if mit, font := strings.Contains(s, grant) && strings.Contains(s, "Copyright (c) "), strings.Contains(s, "SIL OPEN FONT LICENSE Version 1.1"); !mit && !font {
			t.Errorf("%s is not a licence text", m[1])
		}
	}
	folders, err := os.ReadDir(filepath.Join("..", "..", "web", "THIRD_PARTY"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range folders {
		if !listed[d.Name()] {
			t.Errorf("web/THIRD_PARTY/%s is not in THIRD_PARTY.md", d.Name())
		}
	}
	var web struct{ Dependencies map[string]string }
	if err := json.Unmarshal([]byte(read("web/package.json")), &web); err != nil || len(web.Dependencies) < 3 {
		t.Fatalf("web/package.json: %+v, %v", web, err)
	}
	for name := range web.Dependencies { // the built panel holds them
		if !strings.Contains(list, "| `"+name+"` |") {
			t.Errorf("THIRD_PARTY.md does not name %s, which the panel ships", name)
		}
	}
	ported := 0
	for _, f := range trackedFiles(t) {
		if strings.HasSuffix(f.name, "_test.go") {
			continue
		}
		for _, m := range portedFrom.FindAllStringSubmatch(f.text, -1) {
			if ported++; !listed[m[1]] {
				t.Errorf("%s came from a project that is not in THIRD_PARTY.md", f.name)
			}
		}
	}
	if ported < 30 {
		t.Errorf("%d ported files seen, there are more", ported)
	}
}
