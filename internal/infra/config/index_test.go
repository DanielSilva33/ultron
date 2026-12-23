package config

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

const indexBlock = `{"roots":[
	{"name":"notes","root":"/Users/alice/notes","scope":"global"},
	{"name":"demo-app","root":"/Users/alice/code/demo-app","scope":"project:demo-app","paths":["docs","README.md"]}]}`

func TestIndexConfigValidates(t *testing.T) {
	x, err := User{Index: json.RawMessage(indexBlock)}.IndexConfig()
	if err != nil || len(x.Roots) != 2 || x.Scopes()["demo-app"] != "project:demo-app" {
		t.Fatal(x, err)
	}
	x, err = User{Index: json.RawMessage(`{"roots":[],"discover":{"claude":"/Users/alice/.claude","repos":true,"enable":["*"]},"deny":["acme"]}`)}.IndexConfig()
	if err != nil || !x.Discover.Enabled("mem-demo-app") || (&Discover{Enable: []string{"Vault"}}).Enabled("vault-x") || (*Discover)(nil).Enabled("vault") {
		t.Fatal(x, err)
	}
	if _, err := (User{}).IndexConfig(); err == nil {
		t.Fatal("no index block accepted")
	}
	for name, raw := range map[string]string{
		"relative root":  `{"roots":[{"name":"a","root":"code/a","scope":"global"}]}`,
		"unclean root":   `{"roots":[{"name":"a","root":"/Users/alice/../bob","scope":"global"}]}`,
		"bad name":       `{"roots":[{"name":"a/b","root":"/x","scope":"global"}]}`,
		"fold dup":       `{"roots":[{"name":"a","root":"/x","scope":"global"},{"name":"A","root":"/y","scope":"global"}]}`,
		"bad scope":      `{"roots":[{"name":"a","root":"/x","scope":"all"}]}`,
		"escape path":    `{"roots":[{"name":"a","root":"/x","scope":"global","paths":["../etc"]}]}`,
		"unknown field":  `{"roots":[{"name":"a","root":"/x","scope":"global","tier":"full"}]}`,
		"relative vault": `{"roots":[],"discover":{"vault":"notes"}}`,
		"deny path":      `{"roots":[],"deny":["a/b"]}`,
		"bad class":      `{"roots":[{"name":"a","root":"/x","scope":"global","class":"book"}]}`,
		"bad enable":     `{"roots":[],"discover":{"enable":["a b"]}}`,
		"unknown key":    `{"roots":[],"discover":{"watch":true}}`,
	} {
		if _, err := (User{Index: json.RawMessage(raw)}).IndexConfig(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The brain reads only the roots file: no file is no roots, a full
// config.json (or any key beyond the roots) is refused, and so is a file
// others can read.
func TestLoadIndexScopes(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "roots.json")
	if m, err := LoadIndexScopes(f); err != nil || len(m) != 0 {
		t.Fatal(m, err)
	}
	write := func(s string) {
		t.Helper()
		if err := WriteSecret(f, []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	write(indexBlock)
	if m, err := LoadIndexScopes(f); err != nil || len(m) != 2 || m["notes"] != "global" {
		t.Fatal(m, err)
	}
	for name, raw := range map[string]string{
		"config.json": `{"version":1,"providers":{"x":{}},"index":` + indexBlock + `}`,
		"extra key":   `{"roots":[],"backup":{"host":"mac-1"}}`,
		"root key":    `{"roots":[{"name":"a","root":"/x","scope":"global","tier":"full"}]}`,
		"bad scope":   `{"roots":[{"name":"a","root":"/x","scope":"all"}]}`,
	} {
		write(raw)
		if _, err := LoadIndexScopes(f); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	write(indexBlock)
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIndexScopes(f); err == nil {
		t.Fatal("a world-readable file was read")
	}
}

// ultron index writes the roots, 0600, and says when the brain needs a
// restart; the file carries nothing but the roots.
func TestWriteIndexRoots(t *testing.T) {
	f := IndexRootsPath(t.TempDir())
	x, err := User{Index: json.RawMessage(indexBlock)}.IndexConfig()
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := WriteIndexRoots(f, x); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	if m, err := LoadIndexScopes(f); err != nil || len(m) != 2 {
		t.Fatal(m, err)
	}
	var top map[string]json.RawMessage
	if b, err := os.ReadFile(f); err != nil || json.Unmarshal(b, &top) != nil || len(top) != 1 || top["roots"] == nil {
		t.Fatalf("file keys %v", top)
	}
	if changed, err := WriteIndexRoots(f, x); err != nil || changed {
		t.Fatal("unchanged roots reported as changed", err)
	}
	x.Roots[0].Scope = "shared:notes"
	if changed, err := WriteIndexRoots(f, x); err != nil || !changed {
		t.Fatal("a scope change went unnoticed", err)
	}
}

func TestLoadBrainIndexFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_CONFIG_FILE": "/tmp/c.json"}
	get := func(k string) string { return env[k] }
	if b, err := LoadBrain(get); err != nil || b.IndexFile != IndexRootsPath(home) {
		t.Fatal(b.IndexFile, err)
	}
	env["ULTRON_INDEX_FILE"] = "/run/ultron-index/roots.json"
	if b, err := LoadBrain(get); err != nil || b.IndexFile != "/run/ultron-index/roots.json" {
		t.Fatal(b.IndexFile, err)
	}
}

// The brain follows the roots file: a rewrite is seen on the next call, a
// broken file keeps the last good roots, a removed file is no roots. Each
// problem is reported once, not once per search.
func TestIndexScopesFollowsTheFile(t *testing.T) {
	f := IndexRootsPath(t.TempDir())
	var errs []string
	s := &IndexScopes{Path: f, OnError: func(err error) { errs = append(errs, err.Error()) }}
	expect := func(what string, want domain.DocRoots, nerr int, last string) {
		t.Helper()
		for range 3 {
			if m := s.Get(); m == nil || !maps.Equal(m, want) {
				t.Fatalf("%s: %v, want %v", what, m, want)
			}
		}
		if len(errs) != nerr || nerr > 0 && !strings.Contains(errs[nerr-1], last) {
			t.Fatalf("%s: reported %q, want %d, the last with %q", what, errs, nerr, last)
		}
	}
	write := func(x Index) {
		t.Helper()
		if _, err := WriteIndexRoots(f, x); err != nil {
			t.Fatal(err)
		}
	}
	expect("no file", domain.DocRoots{}, 1, "every doc is hidden")
	write(Index{Roots: []IndexRoot{{Name: "notes", Root: "/Users/alice/notes", Scope: "global"}}})
	expect("first write", domain.DocRoots{"notes": {Scope: "global"}}, 1, "")
	// Two roots, one with a class: a file may mix both shapes.
	x := Index{Roots: []IndexRoot{{Name: "notes", Root: "/Users/alice/notes", Scope: "project:demo-app", Class: "notes", Quarantine: true},
		{Name: "code", Root: "/Users/alice/code", Scope: "global"}}}
	two := domain.DocRoots{"notes": {Scope: "project:demo-app", Class: "notes", Quarantine: true}, "code": {Scope: "global"}}
	write(x)
	expect("rewrite", two, 1, "")
	if err := WriteSecret(f, []byte(`{"roots":[{"name":"x","bogus":1}]}`)); err != nil {
		t.Fatal(err)
	}
	expect("broken file", two, 2, "bogus")
	write(x)
	expect("repaired file", two, 2, "")
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	expect("removed file", domain.DocRoots{}, 3, "every doc is hidden")
}

// One failed read must not pin the old roots: `ultron index` leaves an equal
// file alone, so nothing would ever change the file's size or time again. A
// file gone between the Stat and the read is such a failure, not "no roots".
func TestIndexScopesTriesAFailedReadAgain(t *testing.T) {
	for name, fail := range map[string]error{"transient": errors.New("input/output error"), "gone since the stat": fs.ErrNotExist} {
		f := IndexRootsPath(t.TempDir())
		errs := 0
		var broken error
		s := &IndexScopes{Path: f, OnError: func(error) { errs++ }, read: func(p string) ([]byte, error) {
			if broken != nil {
				return nil, broken
			}
			return readSecret(p)
		}}
		write := func(scope string) {
			t.Helper()
			if _, err := WriteIndexRoots(f, Index{Roots: []IndexRoot{{Name: "notes", Root: "/Users/alice/notes", Scope: scope}}}); err != nil {
				t.Fatal(err)
			}
		}
		write("global")
		s.Get()
		write("project:demo-app")
		broken = fail
		if m := s.Get(); m["notes"].Scope != "global" || errs != 1 {
			t.Errorf("%s: %v and %d errors, want the last good roots and one", name, m, errs)
		}
		broken = nil
		if m := s.Get(); m["notes"].Scope != "project:demo-app" {
			t.Errorf("%s: the file is fine again and the roots are still %v", name, m)
		}
	}
}

func TestIndexStateKey(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{"roots":[],"state":{"demo-app":"mem-demo/now.md"}}`:   true,
		`{"roots":[],"state":{"demo-app":"now.md"}}`:            false,
		`{"roots":[],"state":{"demo-app":"mem-demo/../x.md"}}`:  false,
		`{"roots":[],"state":{"demo-app":"mem-demo/now.txt"}}`:  false,
		`{"roots":[],"state":{"Demo App":"mem-demo/now.md"}}`:   false,
		`{"roots":[],"state":{"demo-app":["mem-demo/now.md"]}}`: false,
	} {
		if _, err := decodeIndex([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v, want ok %v", raw, err, ok)
		}
	}
	// An older brain refuses a key it does not know in the roots file.
	path := filepath.Join(t.TempDir(), "index", "roots.json")
	if _, err := WriteIndexRoots(path, Index{Roots: []IndexRoot{}, State: map[string]string{"demo-app": "mem-demo/now.md"}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "state") {
		t.Errorf("roots file %s, %v", b, err)
	}
}
