package discover

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// walked lists every file the roots would send, as root/path.
func walked(t *testing.T, in Input) []string {
	t.Helper()
	roots, _, _ := find(t, in)
	var out []string
	for _, r := range roots {
		docs, err := docindex.Walk(r, docindex.DenyList(in.Deny))
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		for _, d := range docs {
			out = append(out, d.Path)
		}
	}
	return out
}

// everySource holds one file per source for project name, each called
// hidden*.md or in a folder of its own, and one demo-app note.
func everySource(t *testing.T, name string) Input {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	code := filepath.Join(home, "code")
	enc := "claude/projects/" + encode(code) + "-"
	note := func(front string) string { return "---\n" + front + "\n---\n# N\nhidden\n" }
	write(t, home, map[string]string{
		"code/" + name + "/.git/HEAD":                     "ref\n",
		"code/" + name + "/README.md":                     "# R\nhidden\n",
		"code/" + name + "/CLAUDE.md":                     "# C\nhidden\n",
		"code/demo-app/.git/HEAD":                         "ref\n",
		"code/demo-app/README.md":                         "# R\nshown\n",
		enc + encode(name) + "/memory/hidden.md":          "# M\nhidden\n",
		enc + encode(name) + "--worktrees-x/memory/w.md":  "# M\nhidden\n",
		"vault/10-Projects/" + name + "/p.md":             "# P\nhidden\n",
		"vault/50-Sessions/" + name + "/s.md":             "# S\nhidden\n",
		"vault/50-Sessions/" + name + "--worktrees/s.md":  "# S\nhidden\n",
		"vault/50-Sessions/hidden.md":                     note("project: " + name),
		"vault/10-Projects/hidden.md":                     note("project: " + name),
		"vault/10-Projects/demo-app/hidden.md":            note("project: " + name),
		"vault/30-Notes/hidden.md":                        note("project: " + name),
		"vault/30-Notes/hidden-link.md":                   note(`project: "[[` + name + `]]"`),
		"vault/30-Notes/hidden-list.md":                   note("Projects:\n- demo-app\n- " + strings.ToUpper(name)),
		"vault/30-Notes/hidden-inline.md":                 note("project: [demo-app, " + name + "]"),
		"vault/30-Notes/hidden-comment.md":                note("# a comment\nproject: " + name),
		"vault/30-Notes/" + strings.ToLower(name) + ".md": "# N\nhidden\n",
		"vault/30-Notes/" + name + "/n.md":                "# N\nhidden\n",
		"vault/30-Notes/shown.md":                         note("project: demo-app"),
	})
	return input(code, filepath.Join(home, "claude"), filepath.Join(home, "vault"), "*")
}

var shown = []string{"docs-demo-app/README.md", "vault-demo-app/30-Notes/shown.md"}

// H1, M1, M2: a denied project, one with tier off under any letter case, one
// with an ignore file and one reached through an alias give no file, in any
// source and under any root, global included.
func TestExcludedProjectsGiveNoFile(t *testing.T) {
	for what, c := range map[string]struct {
		name string
		set  func(t *testing.T, in *Input)
	}{
		"nothing excluded":   {"Secret-Lab", nil},
		"denied by dash run": {"Hushco-api", func(*testing.T, *Input) {}},
		"tier off":           {"Secret-Lab", func(_ *testing.T, in *Input) { in.Policy.Tiers = map[string]domain.Tier{"Secret-Lab": domain.TierOff} }},
		"tier off, collision": {"Secret-Lab", func(_ *testing.T, in *Input) {
			in.Policy.Tiers = map[string]domain.Tier{"Secret-Lab": domain.TierOff, "secret-lab": domain.TierFull}
		}},
		"tier off, no slug": {"São Lab", func(_ *testing.T, in *Input) {
			in.Policy.Tiers = map[string]domain.Tier{"Sa\u0303o-Lab": domain.TierOff}
		}},
		"off by default": {"Secret-Lab", func(_ *testing.T, in *Input) {
			in.Policy.Default, in.Policy.Tiers = domain.TierOff, map[string]domain.Tier{"Demo-App": domain.TierFull}
		}},
		"ignore file": {"Secret-Lab", func(t *testing.T, in *Input) {
			write(t, filepath.Join(in.Roots[0], "Secret-Lab"), map[string]string{edge.IgnoreFile: ""})
		}},
		"alias of an off project": {"Secret-Lab", func(_ *testing.T, in *Input) {
			in.Policy = domain.Policy{Aliases: map[string]string{"Secret-Lab": "Quiet"}, Tiers: map[string]domain.Tier{"quiet": domain.TierOff}}
		}},
		"alias of a denied name": {"Secret-Lab", func(_ *testing.T, in *Input) { in.Policy.Aliases = map[string]string{"secret-lab": "hushco-app"} }},
	} {
		in := everySource(t, c.name)
		if c.set == nil { // every source is read when nothing says no
			if got := walked(t, in); len(got) != 18 { // all but hidden-comment.md
				t.Errorf("%s: %d files, want 18: %q", what, len(got), got)
			}
			continue
		}
		c.set(t, &in)
		if got := walked(t, in); !slices.Equal(got, shown) {
			t.Errorf("%s: %q, want %q", what, got, shown)
		}
	}
}

// L3: a name that opted out by tier or ignore file is found inside a longer
// one, as a denied name is; one that is only off by default is not.
func TestOptedOutNameIsAWordRun(t *testing.T) {
	off := func(_ *testing.T, in *Input) { in.Policy.Tiers = map[string]domain.Tier{"Secret-Lab": domain.TierOff} }
	for what, c := range map[string]struct {
		set    func(t *testing.T, in *Input)
		hidden bool
	}{
		"tier off": {off, true},
		"ignore file": {func(t *testing.T, in *Input) {
			write(t, filepath.Join(in.Roots[0], "Secret-Lab"), map[string]string{edge.IgnoreFile: ""})
		}, true},
		"alias of an off project": {func(_ *testing.T, in *Input) {
			in.Policy = domain.Policy{Aliases: map[string]string{"Secret-Lab": "Quiet"}, Tiers: map[string]domain.Tier{"quiet": domain.TierOff}}
		}, true},
		"off by default": {func(_ *testing.T, in *Input) {
			in.Policy.Default, in.Policy.Tiers = domain.TierOff, map[string]domain.Tier{"demo-app": domain.TierFull, "my-secret-lab-2": domain.TierFull}
		}, false},
		"nothing excluded": {func(*testing.T, *Input) {}, false},
	} {
		in := everySource(t, "Secret-Lab")
		c.set(t, &in)
		note := func(project string) string { return "---\nproject: " + project + "\n---\n# N\ntext\n" }
		write(t, filepath.Dir(in.Roots[0]), map[string]string{
			"vault/40-References/a.md":              note("Secret-Lab (archived)"),
			"vault/40-References/b.md":              note("Secret-Lab; demo"),
			"vault/40-References/c.md":              note("old_secret lab"),
			"vault/40-References/Secret-Lab old.md": "# N\ntext\n",
			"vault/40-References/d.md":              note("My-Secret-Lab-2"),
			"code/My-Secret-Lab-2/.git/HEAD":        "ref\n",
			"code/My-Secret-Lab-2/README.md":        "# R\ntext\n",
			"vault/40-References/laboratory.md":     "# Secret-Laboratory\ntext\n",
		})
		got := walked(t, in)
		for _, p := range []string{"a.md", "b.md", "c.md", "Secret-Lab old.md", "d.md"} {
			found := slices.ContainsFunc(got, func(g string) bool { return strings.HasSuffix(g, "/40-References/"+p) })
			// Off by default, a name with no tier is excluded whatever its form.
			if want := !c.hidden && (what != "off by default" || p == "d.md" || p == "Secret-Lab old.md"); found != want {
				t.Errorf("%s: %s indexed = %v, want %v", what, p, found, want)
			}
		}
		if found := slices.Contains(got, "docs-my-secret-lab-2/README.md"); found == c.hidden {
			t.Errorf("%s: the longer repository indexed = %v", what, found)
		}
		if !slices.Contains(got, "vault/40-References/laboratory.md") || !slices.Contains(got, shown[0]) {
			t.Errorf("%s: another word went too: %q", what, got)
		}
	}
}

// M3: a memory folder joins a project whose name it only starts with when the
// rest is a folder in it; else it is a project of its own, and one that may
// be part of an opted-out project gives nothing.
func TestPartialNameNeedsASubfolder(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	code := filepath.Join(home, "code")
	want := map[string]string{
		"shop": "shop", "shop-api": "shop", "shop-api-v1": "shop", "shop--worktrees-gone": "shop", "old-shop": "shop",
		"shop-client": "shop-client", "shop-api-v2": "shop-api-v2", "shopfront": "shopfront", "old-shop-x": "old-shop-x",
		"demo--worktrees-x": "demo--worktrees-x", "Quiet-tools": "", "quiet--worktrees-x": "",
	}
	files := map[string]string{"code/shop/api/v1/a.md": "x", "code/shop/.worktrees/keep": "x", "code/demo/a.md": "x"}
	for d := range want {
		files["claude/projects/"+encode(code)+"-"+d+"/memory/m.md"] = "x"
	}
	write(t, home, files)
	roots, _, _ := find(t, Input{All: true, Conf: config.Discover{Claude: filepath.Join(home, "claude")}, Deny: []string{}, Roots: []string{code},
		Policy: domain.Policy{Aliases: map[string]string{"old-shop": "shop"}, Tiers: map[string]domain.Tier{"quiet": domain.TierOff}}})
	got := map[string]string{}
	for _, r := range roots {
		got[strings.TrimPrefix(r.Name, "mem-")] = r.Scope
	}
	for d, slug := range want {
		scope := ""
		if slug != "" {
			scope = "project:" + slug
		}
		if s := got[strings.ToLower(d)]; s != scope {
			t.Errorf("%s: scope %q, want %q", d, s, scope)
		}
	}
}

// A vault that cannot be read whole may hide a note's project, so its roots
// fail their walk instead of sending what was read.
func TestUnreadVaultFailsItsRoots(t *testing.T) {
	in := everySource(t, "Secret-Lab")
	chmod(t, filepath.Join(in.Conf.Vault, "30-Notes", "hidden.md"), 0)
	roots, _, _ := find(t, in)
	n := 0
	for _, r := range roots {
		if r.Root != in.Conf.Vault {
			continue
		}
		n++
		if docs, err := docindex.Walk(r, nil); err == nil || len(docs) != 0 {
			t.Errorf("%s: %d files, %v", r.Name, len(docs), err)
		}
	}
	if n == 0 {
		t.Error("the vault gave no root")
	}
}

// L2: a folder that may hold opt-outs and cannot be read, or is not there,
// fails discovery; a vault without project folders or a Claude folder
// without projects does not.
func TestUnreadableParentFailsTheRun(t *testing.T) {
	for _, c := range []struct {
		dir  string
		gone bool // missing is an error too
	}{{"code", true}, {"vault", true}, {"claude", true}, {"vault/10-Projects", false}, {"claude/projects", false}} {
		in := everySource(t, "Secret-Lab")
		home := filepath.Dir(in.Roots[0])
		write(t, filepath.Join(home, "vault/10-Projects/Secret-Lab"), map[string]string{edge.IgnoreFile: ""})
		dir := filepath.Join(home, c.dir)
		if _, err := Roots(in); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o300); err != nil { // entered, not listed
			t.Fatal(err)
		}
		got, err := Roots(in)
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(err, fs.ErrPermission) || len(got.Roots) != 0 {
			t.Errorf("%s unreadable: %d roots, %v", c.dir, len(got.Roots), err)
		}
		if err := os.Rename(dir, dir+"-away"); err != nil {
			t.Fatal(err)
		}
		if _, err := Roots(in); errors.Is(err, fs.ErrNotExist) != c.gone || !c.gone && err != nil {
			t.Errorf("%s missing: %v", c.dir, err)
		}
	}
}

// A project folder that cannot be opened may hold an ignore file.
func TestClosedProjectFolderIsOptedOut(t *testing.T) {
	in := everySource(t, "Secret-Lab")
	chmod(t, filepath.Join(in.Roots[0], "Secret-Lab"), 0)
	if got := walked(t, in); !slices.Equal(got, shown) {
		t.Errorf("%q, want %q", got, shown)
	}
}

// A configured root's walk leaves out a listed name inside a longer one.
func TestDenyIsADashRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"HushCo api/a.md": "x", "old_hushco.md": "x", "hushcoat.md": "x"})
	docs, err := docindex.Walk(docindex.SyncRoot{IndexRoot: config.IndexRoot{Name: "n", Root: dir, Scope: "global"}}, docindex.DenyList([]string{"hushco"}))
	if err != nil || len(docs) != 1 || docs[0].Path != "n/hushcoat.md" {
		t.Errorf("%v, %v", docs, err)
	}
}

// L1: a note whose frontmatter cannot be read is in no root and a dry run
// lists it, whatever project it names; the forms the reader takes are read.
func TestUnreadFrontmatterExcludesTheNote(t *testing.T) {
	unread := map[string]string{
		"space before the colon": "project : Secret-Lab",
		"quoted key":             `"project": Secret-Lab`,
		"comment before a list":  "project:\n# mine\n- Secret-Lab",
		"no space after colon":   "project:Secret-Lab",
		"flow map":               "{project: Secret-Lab}",
		"refused, no mention":    "title: x\nplain words",
		"indented block":         "  project: Secret-Lab",
		"nested key":             "metadata:\n  project: Secret-Lab",
		"nested flow key":        `meta: {"project": Secret-Lab}`,
		"nested value":           "project:\n  name: Secret-Lab",
		"escape":                 `project: "Secret\u002dLab"`,
		"alias":                  "lab: &p Secret-Lab\nproject: *p",
		"anchor":                 "project: &p Secret-Lab",
		"tag in a list":          "project:\n- !!str Secret-Lab",
		"two lines":              "project: Secret\n  Lab",
		"two lines in a list":    "projects:\n- Secret\n  Lab",
		"block of two lines":     "project: >-\n  Secret\n  Lab",
		"quote in a word":        "project: 'Secret''s Lab'",
	}
	read := map[string]string{
		"value": "project: other", "comment": "project: other # mine", "link": `project: "[[other]]"`, "block": "project: >-\n  other",
		"flow": "projects: [\n  other,\n  'more'\n  ]", "list": "projects:\n  # mine\n  - other\n  - more",
		"no-break space": "project: other\n \u00a0", "form feed": "project: other\n \f", "vertical tab in a list": "projects:\n- other\n \v\n- more",
		"value of another key": "type: project\ndescription: the project, in short\ntags: [project]\nproject_status: open",
	}
	// The off name stands whole in these, so the note is excluded by name.
	named := []string{"anchor", "nested value", "tag in a list"}
	for _, tier := range []domain.Tier{domain.TierOff, domain.TierFull} {
		in := everySource(t, "Secret-Lab")
		in.Policy.Tiers = map[string]domain.Tier{"Secret-Lab": tier}
		note := func(front string) string { return "---\n" + front + "\n---\n# N\ntext\n" }
		files, want := map[string]string{
			"unclosed.md": "---\nproject: Secret-Lab\n", "rule.md": "---\n\nprose\n", "old-mac.md": "---\rproject : Secret-Lab\r---\r",
			"blank-first.md": "\n" + note("project : Secret-Lab"),
		}, []string{}
		for what, front := range unread {
			files[what+".md"] = note(front)
		}
		for f := range files {
			if tier == domain.TierOff && slices.Contains(named, strings.TrimSuffix(f, ".md")) {
				continue
			}
			want = append(want, "excluded: 40-References/"+f+" (its frontmatter cannot be read, so it may name an excluded project)")
		}
		slices.Sort(want)
		for what, front := range read {
			files["read "+what+".md"] = note(front)
		}
		write(t, filepath.Join(in.Conf.Vault, "40-References"), files)
		got, err := Roots(in)
		if err != nil {
			t.Fatal(err)
		}
		lines := slices.DeleteFunc(slices.Clone(got.Unread), func(l string) bool { return !strings.Contains(l, "40-References") })
		if slices.Sort(lines); !slices.Equal(lines, want) {
			t.Errorf("tier %s:\n%s\nwant\n%s", tier, strings.Join(lines, "\n"), strings.Join(want, "\n"))
		}
		var kept []string
		for _, p := range walked(t, in) {
			if strings.Contains(p, "40-References") {
				kept = append(kept, p)
			}
		}
		if len(kept) != len(read) || slices.ContainsFunc(kept, func(p string) bool { return !strings.HasPrefix(p, "vault/40-References/read ") }) {
			t.Errorf("tier %s: kept %q", tier, kept)
		}
	}
}

// M1: no frontmatter may panic the reader: one note would stop every root.
func FuzzFrontmatterReader(f *testing.F) {
	for _, s := range []string{
		"", "---", "---\n---", "---\n---\n", "\ufeff---\r\n\r\n...\r\n", "---\nproject:\n---\n", "---\n-\n- \n---\n",
		"---\nproject: other\n \u00a0\n---\n", "---\nproject: other\n\t\f\n---\n", "---\nprojects:\n- a\n \v\u0085\n---\n",
		"---\nproject: [a,\n  'b'\n  ]\n---\n", "---\nproject: >-\n  \xff\n---\n", "---\nproject: \"\n---\n", "---\nproject: '\n---\n",
	} {
		f.Add(s)
	}
	fi := &finder{in: Input{Policy: domain.Policy{Default: domain.TierFull}}, deny: []string{"hushco"}}
	f.Fuzz(func(t *testing.T, text string) {
		meta, _ := mdchunk.SplitMeta(text)
		fi.slug(meta.Value("project"))
		if excluded, unread := fi.excludedNote("30-Notes/n.md", text); unread && !excluded {
			t.Errorf("an unread note is kept: %q", text)
		}
	})
}
