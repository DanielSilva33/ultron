package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func indexHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "u")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[{"name":"notes","root":"` + t.TempDir() + `","scope":"global"}]}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("ULTRON_BRAIN_URL", "")
	return home
}

func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// memoryDir is where Claude Code keeps the memory of code/project.
func memoryDir(code, project string) string {
	enc := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(filepath.Join(code, project), "-")
	return "projects/" + enc + "/memory"
}

// A run writes the brain's roots file and goes on (here to the missing
// edge token): the brain follows the file. A dry run writes nothing, and a
// run that finds another one active exits.
func TestIndexWritesTheRootsFileFirst(t *testing.T) {
	home := indexHome(t)
	if err := indexCmd([]string{"--dry-run"}); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(config.IndexRootsPath(home))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a dry run wrote under the index folder: %v", err)
	}
	if err := indexCmd(nil); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("first run: %v", err)
	}
	if m, err := config.LoadIndexScopes(config.IndexRootsPath(home)); err != nil || m["notes"] != "global" {
		t.Fatal(m, err)
	}
	unlock, err := lockIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := indexCmd(nil); !errors.Is(err, errIndexBusy) {
		t.Fatalf("a second run beside an active one: %v", err)
	}
	unlock()
	if err := indexCmd(nil); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("after the lock is gone: %v", err)
	}
}

// The edge bearer never goes to a plain-http brain off this host.
func TestIndexRefusesACleartextBrain(t *testing.T) {
	indexHome(t)
	if err := indexCmd([]string{"--brain", "http://10.0.0.5:7730"}); err == nil || !strings.Contains(err.Error(), errBrainElsewhere.Error()) {
		t.Fatalf("flag: %v", err)
	}
	t.Setenv("ULTRON_BRAIN_URL", "http://brain.example.com")
	if err := indexCmd(nil); !errors.Is(err, brainclient.ErrCleartextURL) {
		t.Fatalf("env: %v", err)
	}
}

// Discovery: an enabled root joins every run's roots file, which keeps the
// shape the brain decodes strictly; a disabled one never does; --discover
// without a discover block is an error.
func TestIndexDiscoverWritesOnlyEnabledRoots(t *testing.T) {
	home := indexHome(t)
	if err := indexCmd([]string{"--discover", "--dry-run"}); err == nil || !strings.Contains(err.Error(), "index.discover") {
		t.Fatalf("--discover without a block: %v", err)
	}
	code, claude := realDir(t), realDir(t)
	mem := memoryDir(code, "demo-app")
	for _, f := range []string{"CLAUDE.md", mem + "/m.md"} {
		p := filepath.Join(claude, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# M\ntext\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notes := t.TempDir()
	cfg := func(deny string) string {
		return `{"version":1,"roots":["` + code + `"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[{"name":"notes","root":"` + notes + `","scope":"global"}],
  "discover":{"claude":"` + claude + `","enable":["mem-demo-app"]}` + deny + `}}`
	}
	setup := func(deny string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg(deny)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// No index.deny: an enabled root and --discover both refuse, before the
	// roots file is written.
	setup("")
	for _, args := range [][]string{nil, {"--dry-run"}, {"--discover", "--dry-run"}} {
		if err := indexCmd(args); !errors.Is(err, config.ErrNoDeny) {
			t.Errorf("%v without index.deny: %v", args, err)
		}
	}
	if _, err := os.Stat(config.IndexRootsPath(home)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a refused run wrote the roots file: %v", err)
	}
	setup(`,"deny":[]`)
	if err := indexCmd([]string{"--root", "claude-global"}); err == nil || !strings.Contains(err.Error(), "--root") {
		t.Fatalf("a real run took a disabled root: %v", err)
	}
	if err := indexCmd(nil); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("run: %v", err)
	}
	m, err := config.LoadIndexScopes(config.IndexRootsPath(home))
	if err != nil || len(m) != 2 || m["notes"] != "global" || m["mem-demo-app"] != "project:demo-app" {
		t.Fatal(m, err)
	}
	// The class reaches the brain's file for the discovered root only, so a
	// config without one keeps the shape an older brain reads.
	b, err := os.ReadFile(config.IndexRootsPath(home))
	if err != nil || strings.Count(string(b), `"class"`) != 1 || !strings.Contains(string(b), `"class": "memory"`) ||
		strings.Count(string(b), `"quarantine": true`) != 1 {
		t.Fatalf("%v\n%s", err, b)
	}
	if err := indexCmd([]string{"--accept-deletes", "claude-global"}); err == nil || !strings.Contains(err.Error(), "--accept-deletes") {
		t.Fatalf("a root outside the run was accepted: %v", err)
	}
	if err := indexCmd([]string{"--accept-deletes", "mem-demo-app"}); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("a root of the run was refused: %v", err)
	}
	if err := indexCmd([]string{"--discover", "--dry-run", "--root", "claude-global"}); err == nil || !strings.Contains(err.Error(), "edge token") {
		t.Fatalf("a --discover dry run refused a disabled root: %v", err)
	}
}

// A --discover dry run names every root with its file count before it needs
// the token or the brain, and a root that lost its name fails it.
func TestIndexDiscoverListsRootsOffline(t *testing.T) {
	home := indexHome(t)
	code, claude := realDir(t), realDir(t)
	mem := memoryDir(code, "demo-app")
	for _, f := range []string{"CLAUDE.md", mem + "/m.md", mem + "/n.md"} {
		p := filepath.Join(claude, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# M\ntext\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string) (string, error) {
		t.Helper()
		cfg := `{"version":1,"roots":["` + code + `"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[{"name":"` + name + `","root":"` + t.TempDir() + `","scope":"global"}],"discover":{"claude":"` + claude + `"},"deny":[]}}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return captureStdout(t, func() error { return indexCmd([]string{"--discover", "--dry-run"}) })
	}
	out, err := run("notes")
	if err == nil || !strings.Contains(err.Error(), "edge token") || strings.Contains(err.Error(), "dropped") {
		t.Errorf("no token: %v", err)
	}
	for _, l := range []string{
		"found: root=claude-global scope=global class=pushed files=1 covered=0 enabled=no\n",
		"found: root=mem-demo-app scope=project:demo-app class=memory files=2 covered=0 enabled=no\n",
	} {
		if !strings.Contains(out, l) {
			t.Errorf("no line %q in:\n%s", l, out)
		}
	}
	if out, err = run("claude-global"); err == nil || !strings.Contains(err.Error(), "1 discovered roots dropped") || !strings.Contains(out, "root name claude-global is taken") {
		t.Errorf("a taken name: %v\n%s", err, out)
	}
}

// m7: a run takes the lock before it reads the config, so one that waited
// never writes an older config's roots back. L4: a real run fails when an
// enabled root lost its name to another folder.
func TestIndexLocksFirstAndFailsOnALostName(t *testing.T) {
	home := indexHome(t)
	unlock, err := lockIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(home, "config.json")
	good, err := os.ReadFile(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := indexCmd(nil); !errors.Is(err, errIndexBusy) {
		t.Errorf("the config was read before the lock: %v", err)
	}
	unlock()

	code := t.TempDir()
	for _, d := range []string{"a b", "a-b", "c"} {
		if err := os.MkdirAll(filepath.Join(code, d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for enable, want := range map[string]bool{"docs-a-b": true, "docs-c": false} {
		cfg := strings.Replace(strings.Replace(string(good), `"/Users/alice/code"`, `"`+code+`"`, 1), `"index":{`,
			`"index":{"deny":[],"discover":{"repos":true,"enable":["`+enable+`"]},`, 1)
		if err := os.WriteFile(cfgFile, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error { return indexCmd(nil) })
		if err == nil || !strings.Contains(err.Error(), "edge token") || strings.Contains(err.Error(), "1 discovered roots dropped") != want {
			t.Errorf("%s: %v\n%s", enable, err, out)
		}
	}
}

// captureStdout runs f with stdout on a file and returns what it printed.
func captureStdout(t *testing.T, f func() error) (string, error) {
	t.Helper()
	tmp, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	old := os.Stdout
	os.Stdout = tmp
	defer func() { os.Stdout = old }()
	ferr := f()
	b, err := os.ReadFile(tmp.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), ferr
}
