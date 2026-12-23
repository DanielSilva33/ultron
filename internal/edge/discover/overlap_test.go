package discover

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A file a configured root indexes is in no discovered root, however the
// two folders overlap, and the discovered root counts what it left out.
func TestDiscoveredRootsLeaveConfiguredFiles(t *testing.T) {
	code, claude, vault := fixture(t)
	app := filepath.Join(code, "demo-app")
	write(t, app, map[string]string{"docs/b.md": "# B\nx\n", "docs/.hidden/h.md": "# H\nx\n"})
	home := filepath.Dir(code)
	for name, c := range map[string]struct {
		conf    config.IndexRoot
		exclude string
		covered int
	}{
		"same folder, one file": {config.IndexRoot{Name: "demo", Root: app, Paths: []string{"README.md"}}, "CLAUDE.md,README.md", 1},
		"folder under it":       {config.IndexRoot{Name: "demo", Root: filepath.Join(app, "docs")}, "CLAUDE.md,docs/a.md,docs/b.md", 2},
		"path from above":       {config.IndexRoot{Name: "demo", Root: home, Paths: []string{"code/demo-app/docs/a.md"}}, "CLAUDE.md,docs/a.md", 1},
		"other folder":          {config.IndexRoot{Name: "demo", Root: vault}, "CLAUDE.md", 0},
		"missing path":          {config.IndexRoot{Name: "demo", Root: app, Paths: []string{"gone.md"}}, "CLAUDE.md", 0},
	} {
		in := input(code, claude, vault)
		c.conf.Scope = "project:demo-app"
		in.Configured = []config.IndexRoot{c.conf}
		roots, _, _ := find(t, in)
		i := slices.IndexFunc(roots, func(r docindex.SyncRoot) bool { return r.Name == "docs-demo-app" })
		if i < 0 {
			t.Errorf("%s: docs-demo-app is gone", name)
			continue
		}
		if got := strings.Join(roots[i].Exclude, ","); got != c.exclude || roots[i].Covered != c.covered {
			t.Errorf("%s: exclude %q covered %d, want %q %d", name, got, roots[i].Covered, c.exclude, c.covered)
		}
	}

	in := input(code, claude, vault)
	in.Configured = []config.IndexRoot{{Name: "demo", Root: app, Scope: "project:demo-app"}}
	roots, notes, _ := find(t, in)
	if slices.ContainsFunc(roots, func(r docindex.SyncRoot) bool { return r.Root == app }) {
		t.Error("a root with nothing left is still listed")
	}
	if !slices.Contains(notes, "skipped: docs-demo-app (a configured root has its 3 files)") {
		t.Errorf("notes: %q", notes)
	}
}

// A configured root owns only what its walk reaches: not a file behind a
// dot folder or a denied name, unless the root starts there.
func TestOwnedFollowsTheWalk(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{".claude/m/a.md": "x", "node_modules/b.md": "x", "denied/c.md": "x", "docs/d.md": "x"})
	deny := docindex.DenyList([]string{"denied"})
	all := newOwned([]config.IndexRoot{{Name: "all", Root: dir}}, deny)
	in := newOwned([]config.IndexRoot{{Name: "in", Root: dir, Paths: []string{".claude"}}, {Name: "no", Root: filepath.Join(dir, "denied")}}, deny)
	for file, want := range map[string][2]string{
		".claude/m/a.md": {"", "in/.claude/m/a.md"}, "node_modules/b.md": {}, "denied/c.md": {}, "docs/d.md": {"all/docs/d.md"},
	} {
		p := filepath.Join(dir, file)
		a, _ := all.doc(p)
		b, _ := in.doc(p)
		if got := [2]string{a, b}; got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
	// The same folder under another name: a link, or macOS's letter case.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if got, by := newOwned([]config.IndexRoot{{Name: "up", Root: link, Scope: "global"}}, deny).doc(filepath.Join(dir, "docs/d.md")); got != "up/docs/d.md" || by.Scope != "global" {
		t.Errorf("another name for the folder: %q %q", got, by.Scope)
	}
}

func chmod(t *testing.T, p string, m os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o700) })
}
