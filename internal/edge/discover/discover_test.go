package discover

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

type brain struct {
	docs.Service
	upserts int
}

func (b *brain) UpsertDoc(ctx context.Context, r api.DocRequest) (api.DocResponse, error) {
	b.upserts++
	return b.Upsert(ctx, r)
}

func (b *brain) DocRoot(ctx context.Context, r api.DocRootRequest) (api.DocRootResponse, error) {
	return b.Root(ctx, r)
}

// fixture is a home with one project root, a Claude folder and a vault.
// Every denied or skipped place holds the word "forbidden".
func fixture(t *testing.T) (code, claude, vault string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	code, claude, vault = filepath.Join(home, "code"), filepath.Join(home, "claude"), filepath.Join(home, "vault")
	enc := encode(code)
	files := map[string]string{
		"code/demo-app/.git/HEAD":                                       "ref\n",
		"code/demo-app/README.md":                                       "# Demo\nreadme walrus\n",
		"code/demo-app/CLAUDE.md":                                       "# Rules\nproject heron\n",
		"code/demo-app/docs/a.md":                                       "# A\ndocs otter\n",
		"code/demo-app/vendor/v.md":                                     "# V\nforbidden\n",
		"code/demo-app/testdata/t.md":                                   "# T\nforbidden\n",
		"code/demo-app/prior-art/p.md":                                  "# P\nforbidden\n",
		"code/demo-app/.worktrees/x/.git":                               "gitdir: x\n",
		"code/no-repo/README.md":                                        "# N\nforbidden\n",
		"code/denied/.git/HEAD":                                         "ref\n",
		"code/denied/README.md":                                         "# G\nforbidden\n",
		"code/denied/CLAUDE.md":                                         "# G\nforbidden\n",
		"code/quiet/.git/HEAD":                                          "ref\n",
		"code/quiet/.ultron-ignore":                                     "",
		"code/quiet/README.md":                                          "# Q\nforbidden\n",
		"claude/CLAUDE.md":                                              "# Me\nuser falcon\n",
		"claude/projects/" + enc + "-demo-app/memory/m1.md":             "---\nname: m1\ntype: feedback\n---\nmemory badger\n",
		"claude/projects/" + enc + "-acme-app/memory/m2.md":             "---\nname: m2\n---\nold lynx\n",
		"claude/projects/" + enc + "-demo-app--worktrees-x/memory/w.md": "# W\nworktree stoat\n",
		"claude/projects/" + enc + "-DeniedLab-api/memory/x.md":         "# X\nforbidden\n",
		"claude/projects/" + enc + "-work-hushco/memory/x.md":           "# X\nforbidden\n",
		"claude/projects/" + enc + "-secretco-app/memory/x.md":          "# X\nforbidden\n",
		"claude/projects/" + enc + "-plain/session.md":                  "# S\nforbidden\n", // no memory folder
		"claude/projects/-opt-elsewhere/memory/e.md":                    "# E\nforbidden\n",
		"claude/projects/-private-tmp-run-1/memory/e.md":                "# E\nforbidden\n",
		"claude/projects/-tmp-run-2/memory/e.md":                        "# E\nforbidden\n",
		"claude/projects/" + enc + "-demo-app/notes.md":                 "# N\nforbidden\n",
		"vault/00-Inbox/draft.md":                                       "# D\nforbidden\n",
		"vault/90-Meta/Claude Memory/copy.md":                           "# C\nforbidden\n",
		"vault/05-Profile/me.md":                                        "---\ntitle: Me\n---\n# Me\nprofile zebrafish\n",
		"vault/30-Notes/n1.md":                                          "---\nproject: Demo-App\n---\n# N1\nproject note marmot\n",
		"vault/30-Notes/n2.md":                                          "---\nproject: nowhere\n---\n# N2\nstray note ibis\n",
		"vault/30-Notes/hushco/x.md":                                    "# X\nforbidden\n",
		"vault/30-Notes/SecretCo.md":                                    "# X\nforbidden\n",
		"vault/10-Projects/Demo-App/p.md":                               "# P\nvault project tapir\n",
		"vault/10-Projects/DeniedLab/p.md":                              "# P\nforbidden\n",
		"vault/10-Projects/loose.md":                                    "# L\nloose gecko\n",
		"vault/50-Sessions/demo-app/s.md":                               "# S\nsession quokka\n",
		"vault/50-Sessions/private-tmp-run-1/s.md":                      "# S\nforbidden\n",
		"vault/50-Sessions/private-var-folders-x-T-run/s.md":            "# S\nforbidden\n",
		"vault/50-Sessions/2026-01-01.md":                               "# S\nloose session numbat\n",
	}
	for rel, body := range files {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return code, claude, vault
}

func find(t *testing.T, in Input) (roots []docindex.SyncRoot, notes, dropped []string) {
	t.Helper()
	got, err := Roots(in)
	if err != nil {
		t.Fatal(err)
	}
	return got.Roots, got.Notes, got.Dropped
}

func input(code, claude, vault string, enable ...string) Input {
	return Input{
		Conf:   config.Discover{Claude: claude, Vault: vault, Repos: true, Enable: enable},
		Deny:   []string{"denied", "DeniedLab", "hushco", "SecretCo"},
		All:    true,
		Roots:  []string{code},
		Policy: domain.Policy{Aliases: map[string]string{"acme-app": "demo-app"}},
	}
}

// Every source of the import table gives its root, scope, class and alias;
// the skipped vault folders and every denied name give none.
func TestRootsFollowTheImportTable(t *testing.T) {
	code, claude, vault := fixture(t)
	roots, notes, dropped := find(t, input(code, claude, vault))
	var got []string
	for _, r := range roots {
		if !r.Off {
			t.Errorf("%s is on with an empty enable list", r.Name)
		}
		if !r.Quarantine {
			t.Errorf("%s keeps injected sections in results", r.Name)
		}
		got = append(got, strings.Join([]string{r.Name, r.Scope, r.Class, r.Alias, strings.Join(r.Paths, ","), strings.Join(r.Exclude, ",")}, " | "))
	}
	want := []string{
		"claude-demo-app | project:demo-app | pushed |  | CLAUDE.md | ",
		"claude-global | global | pushed |  | CLAUDE.md | ",
		"docs-demo-app | project:demo-app | docs |  |  | CLAUDE.md",
		"mem-acme-app | project:demo-app | memory | acme-app |  | ",
		"mem-demo-app | project:demo-app | memory |  |  | ",
		"mem-demo-app--worktrees-x | project:demo-app | memory |  |  | ",
		"vault | global | notes |  | 05-Profile,10-Projects/loose.md,30-Notes | 30-Notes/n1.md",
		"vault-demo-app | project:demo-app | notes |  | 10-Projects/Demo-App,30-Notes/n1.md | ",
		"vault-sessions | global | sessions |  | 50-Sessions/2026-01-01.md | ",
		"vault-sessions-demo-app | project:demo-app | sessions |  | 50-Sessions/demo-app | ",
	}
	if !slices.Equal(got, want) {
		t.Errorf("roots:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// One line for the folder nobody can place, one for the four temp ones.
	if len(notes) != 2 || !strings.Contains(notes[0], "-opt-elsewhere/memory (not under a project root)") || notes[1] != "skipped: temp folders=4" || len(dropped) != 0 {
		t.Errorf("notes: %q, dropped: %q", notes, dropped)
	}
	for _, n := range notes {
		for _, d := range []string{"denied", "hushco", "secretco"} {
			if strings.Contains(strings.ToLower(n), d) {
				t.Errorf("a note names a denied folder: %s", n)
			}
		}
	}

	// A configured root on the same folder wins; enable switches by name.
	in := input(code, claude, vault, "MEM-demo-app", "vault")
	in.Configured = []config.IndexRoot{
		{Name: "demo", Root: filepath.Join(code, "demo-app"), Scope: "project:demo-app"},
		{Name: "vault-sessions", Root: "/Users/alice/other", Scope: "global"},
	}
	roots, _, dropped = find(t, in)
	var on, names []string
	for _, r := range roots {
		names = append(names, r.Name)
		if !r.Off {
			on = append(on, r.Name)
		}
	}
	if slices.Contains(names, "docs-demo-app") || slices.Contains(names, "claude-demo-app") || slices.Contains(names, "vault-sessions") {
		t.Errorf("a covered or taken root is still discovered: %v", names)
	}
	if !slices.Equal(on, []string{"mem-demo-app", "vault"}) {
		t.Errorf("enabled: %v", on)
	}
	if len(dropped) != 1 || !strings.Contains(dropped[0], "vault-sessions is taken") {
		t.Errorf("dropped, want the taken name: %q", dropped)
	}
	if roots, _, _ = find(t, input(code, claude, vault, "*")); slices.ContainsFunc(roots, func(r docindex.SyncRoot) bool { return r.Off }) {
		t.Error(`enable "*" left a root off`)
	}
}

// Without index.deny discovery finds nothing and says so; an empty list is an
// answer.
func TestRootsNeedADenylist(t *testing.T) {
	code, claude, vault := fixture(t)
	in := input(code, claude, vault, "*")
	in.Deny = nil
	if got, err := Roots(in); !errors.Is(err, config.ErrNoDeny) || len(got.Roots) != 0 {
		t.Errorf("no list: %d roots, %v", len(got.Roots), err)
	}
	in.Deny = []string{}
	if got, err := Roots(in); err != nil || len(got.Roots) == 0 {
		t.Errorf("an empty list: %d roots, %v", len(got.Roots), err)
	}
}

// Two folders that share their first 64 characters keep two root names, and
// a name is the same on every run.
func TestLongRootNamesStayApart(t *testing.T) {
	code, claude, vault := fixture(t)
	long := strings.Repeat("deep-", 14)
	for _, s := range []string{"one", "two"} {
		dir := filepath.Join(claude, "projects", encode(code)+"-demo-app--worktrees-"+long+s, "memory")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	names := func() (out []string) {
		roots, _, dropped := find(t, input(code, claude, vault))
		if len(dropped) != 0 {
			t.Errorf("dropped: %q", dropped)
		}
		for _, r := range roots {
			if strings.HasPrefix(r.Name, "mem-demo-app--worktrees-deep-") {
				out = append(out, r.Name)
			}
		}
		return out
	}
	got := names()
	if len(got) != 2 || len(got[0]) != 64 || len(got[1]) != 64 || !slices.Equal(got, names()) {
		t.Errorf("names: %q", got)
	}
}

// A project whose name only starts like a temp folder stays a project.
func TestTempFolderNames(t *testing.T) {
	for name, want := range map[string]bool{
		"-private-tmp-x": true, "private-tmp": true, "-tmp-x": true, "-var-folders-ab-T-x": true, "private-var-folders-ab": true,
		"tmp-tools": false, "private-tmpfiles": false, "private-notes": false, "var-lib": false, "demo-private-tmp": false,
	} {
		if tempDir.MatchString(name) != want {
			t.Errorf("%s: temp=%v, want %v", name, !want, want)
		}
	}
}

// Accept (ULT-MA1): mirrored through the real doc service, a vault note is
// found from another project through global, 90-Meta, 00-Inbox and every
// denied name give no doc on any discovery path, a disabled root is walked
// only by a dry run, and a second run sends nothing.
func TestDiscoveredRootsMirror(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	code, claude, vault := fixture(t)
	in := input(code, claude, vault, "*")
	roots, _, _ := find(t, in)
	var x config.Index
	for _, r := range roots {
		x.Roots = append(x.Roots, r.IndexRoot)
	}
	file := config.IndexRootsPath(t.TempDir())
	if _, err := config.WriteIndexRoots(file, x); err != nil {
		t.Fatal(err)
	}
	pool := db.Pool(t, "ultron_app")
	b := &brain{Service: docs.Service{Store: postgres.Docs{Pool: pool}, Search: postgres.Reader{Pool: pool}, Live: &config.IndexScopes{Path: file}}}
	deny := docindex.DenyList(in.Deny)

	off, _, _ := find(t, input(code, claude, vault))
	var out strings.Builder
	lines, err := docindex.Sync(ctx, off, deny, b, true, &out)
	if err != nil || len(lines) != len(roots) || strings.Count(out.String(), " enabled=no\n") != len(roots) {
		t.Fatalf("dry run of disabled roots: %d lines, %v\n%s", len(lines), err, out.String())
	}
	if !strings.Contains(out.String(), "root=mem-acme-app scope=project:demo-app files=1 new=1 changed=0 deleted=0 quarantined=0 too_large=0 alias=acme-app class=memory enabled=no\n") {
		t.Errorf("dry line:\n%s", out.String())
	}
	if lines, err = docindex.Sync(ctx, off, deny, b, false, &out); err != nil || len(lines) != 0 || b.upserts != 0 {
		t.Fatalf("a run walked disabled roots: %v, %d upserts, %v", lines, b.upserts, err)
	}

	if lines, err = docindex.Sync(ctx, roots, deny, b, false, &out); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	files := map[string]int{}
	for _, l := range lines {
		files[l.Root] = l.Files
	}
	want := map[string]int{
		"claude-demo-app": 1, "claude-global": 1, "docs-demo-app": 2, "mem-acme-app": 1, "mem-demo-app": 1,
		"mem-demo-app--worktrees-x": 1, "vault": 3, "vault-demo-app": 2, "vault-sessions": 1, "vault-sessions-demo-app": 1,
	}
	for name, n := range want {
		if files[name] != n {
			t.Errorf("%s: %d files, want %d", name, files[name], n)
		}
	}
	b.upserts = 0
	lines, err = docindex.Sync(ctx, roots, deny, b, false, &out)
	if err != nil || b.upserts != 0 || !strings.Contains(docindex.Total(lines), " created=0 updated=0 deleted=0 ") {
		t.Fatalf("second run: %s, %d upserts, %v", docindex.Total(lines), b.upserts, err)
	}

	find := func(project, word string) []string {
		t.Helper()
		sc, err := domain.SearchScopes(project)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := b.Lexical(ctx, word, sc, 20)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, h := range hits {
			paths = append(paths, h.Path)
		}
		return paths
	}
	if got := find("other-app", "zebrafish"); !slices.Equal(got, []string{"vault/05-Profile/me.md"}) {
		t.Errorf("a global vault note from another project: %v", got)
	}
	if got := find("other-app", "ibis"); !slices.Equal(got, []string{"vault/30-Notes/n2.md"}) {
		t.Errorf("a note of an unknown project is global: %v", got)
	}
	if got := find("other-app", "marmot"); len(got) != 0 {
		t.Errorf("a project's vault note read from another project: %v", got)
	}
	if got := find("demo-app", "marmot"); !slices.Equal(got, []string{"vault-demo-app/30-Notes/n1.md"}) {
		t.Errorf("a project's vault note, once and under its own root: %v", got)
	}
	if got := find("demo-app", "lynx"); !slices.Equal(got, []string{"mem-acme-app/m2.md"}) {
		t.Errorf("the old project name's memory through the alias: %v", got)
	}
	if got := find("demo-app", "heron"); !slices.Equal(got, []string{"claude-demo-app/CLAUDE.md"}) {
		t.Errorf("CLAUDE.md once, under its own root: %v", got)
	}
	if got := find("demo-app", "forbidden"); len(got) != 0 {
		t.Errorf("a skipped or denied place was indexed: %v", got)
	}
}

// An enabled CLAUDE.md root outlives its file, so a run can drop the doc; a
// disabled one goes with the file, and a symlink is never a root.
func TestClaudeFileRootOutlivesItsFile(t *testing.T) {
	code, claude, vault := fixture(t)
	names := func(enable ...string) string {
		roots, _, _ := find(t, input(code, claude, vault, enable...))
		var out []string
		for _, r := range roots {
			if r.Class == domain.RootPushed {
				out = append(out, r.Name)
			}
		}
		return strings.Join(out, " ")
	}
	for _, f := range []string{filepath.Join(code, "demo-app", claudeFile), filepath.Join(claude, claudeFile)} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	if got := names(); got != "" {
		t.Errorf("disabled: %q", got)
	}
	if got := names("claude-demo-app", "claude-global"); got != "claude-demo-app claude-global" {
		t.Errorf("enabled: %q", got)
	}
	if err := os.Symlink("README.md", filepath.Join(code, "demo-app", claudeFile)); err != nil {
		t.Fatal(err)
	}
	if got := names("claude-demo-app"); got != "" {
		t.Errorf("a symlink: %q", got)
	}
}

// m6: a run reads no file of a root it will not send, and lists none.
func TestDisabledRootsAreNotRead(t *testing.T) {
	code, claude, vault := fixture(t)
	var read []string
	walk = func(r docindex.SyncRoot, deny []string) ([]eval.Document, error) {
		read = append(read, r.Name)
		return docindex.Walk(r, deny)
	}
	t.Cleanup(func() { walk = docindex.Walk })
	for _, c := range []struct {
		all    bool
		enable []string
		want   string
	}{
		{false, []string{"mem-demo-app"}, "mem-demo-app"},
		{false, []string{"docs-demo-app"}, "docs-demo-app"},
		{false, []string{"Vault-demo-app"}, "v vault-demo-app"},
		{true, nil, "claude-demo-app claude-global docs-demo-app mem-acme-app mem-demo-app mem-demo-app--worktrees-x v vault vault-demo-app vault-sessions vault-sessions-demo-app"},
	} {
		in := input(code, claude, vault, c.enable...)
		in.All = c.all
		// A configured root elsewhere: every listed root is checked against it.
		in.Configured = []config.IndexRoot{{Name: "elsewhere", Root: t.TempDir(), Scope: "global"}}
		read = nil
		roots, _, _ := find(t, in)
		slices.Sort(read)
		if got := strings.Join(slices.Compact(read), " "); got != c.want {
			t.Errorf("%v: read %q, want %q", c.enable, got, c.want)
		}
		if !c.all && (len(roots) != 1 || roots[0].Off) {
			t.Errorf("%v: %d roots", c.enable, len(roots))
		}
	}
}

// A frontmatter project that matches nothing is named, once per name; a
// matched one and an excluded one are not.
func TestStrayProjectsAreNamed(t *testing.T) {
	code, claude, vault := fixture(t)
	write(t, vault, map[string]string{
		"30-Notes/n3.md": "---\nproject: nowhere\n---\nx\n", "30-Notes/n4.md": "---\nproject: '[[Demo-App]]'\n---\nx\n",
		"30-Notes/n5.md": "---\nprojects:\n- one\n- two\n---\nx\n", "30-Notes/n6.md": "---\nproject: SecretCo app\n---\nx\n",
	})
	got, err := Roots(input(code, claude, vault))
	want := []string{
		`global: no project is named "[[Demo-App]]" (notes=1)`, `global: no project is named "nowhere" (notes=2)`, `global: no project is named "one, two" (notes=1)`,
	}
	if err != nil || !slices.Equal(got.Strays, want) {
		t.Errorf("%v\n%s", err, strings.Join(got.Strays, "\n"))
	}
}
