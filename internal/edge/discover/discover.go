// Package discover finds the index roots nobody listed: Claude Code memory
// folders, a notes vault, CLAUDE.md files and the repositories under the
// project roots. It reads folder listings and, in the vault, frontmatter;
// it writes nothing.
package discover

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// Vault layout. Every other top-level folder (00-Inbox: unsorted drafts,
// 90-Meta: a copy of the memory folders) is never a root.
var vaultAreas = []string{"05-Profile", "20-Areas", "30-Notes", "40-References"}

const (
	vaultProjects = "10-Projects"
	vaultSessions = "50-Sessions"
	claudeFile    = "CLAUDE.md"
)

// repoSkip: folders of a repository that hold other people's text or copies.
var repoSkip = []string{"vendor", "prior-art", "testdata"}

// Input is what discovery reads.
type Input struct {
	Conf       config.Discover
	Deny       []string // index.deny; nil when the key is absent
	Configured []config.IndexRoot
	Roots      []string // config.json's project roots
	Policy     domain.Policy
	Known      []config.IndexRoot // the roots file as the last run left it
	Last       []config.IndexRoot // what Found.Gone compares with; nil: nothing
	// All lists the roots Enable does not name too. Without it their files
	// are not read.
	All bool
}

var walk = docindex.Walk

var fold = runtime.GOOS == "darwin"

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// encode is how Claude Code names a project folder after its path.
func encode(p string) string { return nonAlnum.ReplaceAllString(p, "-") }

var nameUnsafe = regexp.MustCompile(`[^a-z0-9._-]+`)

const maxName = 64

// rootName: a name too long for a root keeps its head and gets a hash of
// the whole, so two long names with one head stay apart.
func rootName(prefix, s string) string {
	n := prefix + strings.Trim(nameUnsafe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) > maxName {
		h := sha256.Sum256([]byte(n))
		n = n[:maxName-9] + "-" + hex.EncodeToString(h[:4])
	}
	return n
}

// tempDir matches a folder named after a path under a temp folder: "/tmp"
// or "/var/folders", behind "/private" or not. Without the leading dash
// (the vault drops it) only the long forms are certain.
var tempDir = regexp.MustCompile(`(?i)^(-tmp|-?private-tmp|-?(private-)?var-folders)(-|$)`)

type finder struct {
	in    Input
	deny  []string
	out   []docindex.SyncRoot
	notes []string
	// dropped: roots lost to a name another root holds.
	dropped []string
	lost    []string        // the names of dropped
	temp    int             // folders named after a temp path
	known   map[string]bool // slugs seen as a project somewhere
	strays  map[string]int  // unmatched frontmatter project → notes
	unread  []string        // Found.Unread
	noRoot  []string        // vault notes no root may hold
	optOut
}

// slug maps a folder or frontmatter name to a project slug, "" when it
// cannot be one.
func (f *finder) slug(name string) string {
	s := strings.ToLower(f.in.Policy.Slug(strings.TrimSpace(name), fold))
	s = strings.Join(strings.Fields(s), "-")
	if !domain.ValidScope("project:" + s) {
		return ""
	}
	return s
}

func (f *finder) add(r docindex.SyncRoot, folder string) {
	if s := strings.TrimPrefix(r.Scope, "project:"); s != r.Scope && !strings.EqualFold(folder, s) {
		r.Alias = folder
	}
	f.out = append(f.out, r)
}

func (f *finder) skip(what, why string) { f.notes = append(f.notes, "skipped: "+what+" ("+why+")") }

func isDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

func isFile(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// claudeFile reports a CLAUDE.md root: the file is there, or it is gone and
// the root is enabled, so a run still visits the root and drops its doc.
func (f *finder) claudeFile(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, claudeFile))
	return isFile(filepath.Join(dir, claudeFile)) || errors.Is(err, fs.ErrNotExist) && f.in.Conf.Enabled(name)
}

// dirs lists the real folders (never a symlink) and regular files of p.
func dirs(p string) (folders, files []string) {
	es, _ := os.ReadDir(p)
	for _, e := range es {
		switch {
		case e.IsDir():
			folders = append(folders, e.Name())
		case e.Type().IsRegular():
			files = append(files, e.Name())
		}
	}
	return folders, files
}

// Found is what discovery saw.
type Found struct {
	Roots []docindex.SyncRoot // sorted by name, Off unless the config enables it
	// Notes: one line per folder it refused to place (temp folders share
	// one). A denied name is left out without a note.
	Notes   []string
	Dropped []string // one line per root whose name is taken
	Lost    []string // the name of each
	// Strays: one line per frontmatter project that matches none, so a typo
	// is seen before its note is global.
	Strays []string
	// Unread: one line per vault note left out because its frontmatter may
	// name an excluded project in a form nobody could read.
	Unread []string
	// Missing: names in enable that discovery did not find, a typo or a
	// folder that is gone. Kept: what Known holds of them.
	Missing []string
	Kept    []config.IndexRoot
	// Gone: names of Input.Last that "*" enables, not found now and excluded
	// by nothing. Missing cannot hold them: no name in enable asks for them.
	Gone []string
	// Standing, beside ErrUnreadable only: Known without what is disabled,
	// denied or opted out by now. Missing is then every name in enable that
	// nothing excludes, looked for or not.
	Standing []config.IndexRoot
}

// Roots finds the roots nobody listed; config.ErrNoDeny without a denylist,
// ErrUnreadable when a folder it starts from cannot be read.
func Roots(in Input) (Found, error) {
	if in.Deny == nil {
		return Found{}, config.ErrNoDeny
	}
	f := &finder{in: in, deny: docindex.DenyList(in.Deny), known: map[string]bool{}, strays: map[string]int{}}
	unreadable := f.readable()
	f.optOut = f.readOptOut()
	if unreadable != nil {
		missing, _ := f.missing()
		return Found{Missing: missing, Standing: f.standing()}, unreadable
	}
	for s := range in.Policy.Tiers {
		f.known[strings.ToLower(s)] = true
	}
	for _, s := range in.Policy.Aliases {
		f.known[strings.ToLower(s)] = true
	}
	f.repos()
	if c := in.Conf.Claude; c != "" && !f.barredDir(c) {
		f.claude(c)
	}
	if v := in.Conf.Vault; v != "" && f.wantsVault() && !f.barredDir(v) {
		f.vault(v)
	}
	missing, kept := f.missing()
	gone := f.gone(missing)
	roots := f.finish()
	if f.temp > 0 {
		f.notes = append(f.notes, fmt.Sprintf("skipped: temp folders=%d", f.temp))
	}
	return Found{Roots: roots, Notes: f.notes, Dropped: f.dropped, Lost: f.lost, Strays: f.strayLines(), Unread: f.unread, Missing: missing, Kept: kept, Gone: gone}, nil
}

// wantsVault: the exclusion of a note needs every note's frontmatter, so the
// vault is read whole or, with no vault root enabled, not at all.
func (f *finder) wantsVault() bool {
	return f.in.All || slices.ContainsFunc(f.in.Conf.Enable, func(e string) bool {
		return e == "*" || strings.HasPrefix(strings.ToLower(e), "vault")
	})
}

func (f *finder) strayLines() (out []string) {
	for _, n := range slices.Sorted(maps.Keys(f.strays)) {
		out = append(out, fmt.Sprintf("global: no project is named %q (notes=%d)", scanner.Truncate(n, 80), f.strays[n]))
	}
	return out
}

// repos: each git repository directly under a project root gives a docs
// root and, when it has one, a CLAUDE.md root.
func (f *finder) repos() {
	for _, parent := range f.in.Roots {
		if !filepath.IsAbs(parent) || docindex.Denied(parent, f.deny) {
			continue
		}
		parent = filepath.Clean(parent)
		folders, _ := dirs(parent)
		for _, name := range folders {
			dir := filepath.Join(parent, name)
			if strings.HasPrefix(name, ".") || f.excluded(name, dir) {
				continue
			}
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
				continue
			}
			slug := f.slug(name)
			if slug == "" {
				f.skip(dir, "not a project name")
				continue
			}
			f.known[slug] = true
			if !f.in.Conf.Repos {
				continue
			}
			f.add(docindex.SyncRoot{
				IndexRoot: config.IndexRoot{Name: rootName("docs-", name), Root: dir, Scope: "project:" + slug, Class: domain.RootDocs},
				Exclude:   []string{claudeFile}, SkipDirs: repoSkip,
			}, name)
			if n := rootName("claude-", name); f.claudeFile(dir, n) {
				f.add(docindex.SyncRoot{
					IndexRoot: config.IndexRoot{Name: n, Root: dir, Scope: "project:" + slug, Paths: []string{claudeFile}, Class: domain.RootPushed},
				}, name)
			}
		}
	}
}

// claude: the user-level CLAUDE.md, and one root per projects/<dir>/memory.
func (f *finder) claude(home string) {
	if f.claudeFile(home, "claude-global") {
		f.add(docindex.SyncRoot{
			IndexRoot: config.IndexRoot{Name: "claude-global", Root: home, Scope: "global", Paths: []string{claudeFile}, Class: domain.RootPushed},
		}, "")
	}
	projects := filepath.Join(home, "projects")
	folders, _ := dirs(projects)
	for _, d := range folders {
		mem := filepath.Join(projects, d, "memory")
		if !isDir(mem) || docindex.Denied(d, f.deny) {
			continue
		}
		folder, rest, whole, ok := f.decode(d)
		if !ok {
			if tempDir.MatchString(d) {
				f.temp++
			} else {
				f.skip(mem, "not under a project root")
			}
			continue
		}
		if f.excluded(folder, filepath.Join(projects, d)) || f.barred(rest) || whole && f.offPrefix(rest) {
			continue
		}
		slug := f.slug(folder)
		if slug == "" {
			f.skip(mem, "not a project name")
			continue
		}
		f.known[slug] = true
		f.add(docindex.SyncRoot{
			IndexRoot: config.IndexRoot{Name: rootName("mem-", rest), Root: mem, Scope: "project:" + slug, Class: domain.RootMemory},
		}, folder)
	}
}

// decode finds the project folder an encoded Claude folder name points at:
// the folder or alias with exactly that name, else the longest folder in
// which the rest of the name is a real subfolder. whole: neither, so the
// project is all of the name (it was renamed or removed). "shop-client" is
// never taken for shop because shop-client is gone. rest is what follows the
// project root, for the root's name.
func (f *finder) decode(dir string) (folder, rest string, whole, ok bool) {
	for _, parent := range edge.ExpandRoots(f.in.Roots) {
		pre := encode(parent) + "-"
		if len(dir) <= len(pre) || !strings.EqualFold(dir[:len(pre)], pre) {
			continue
		}
		rest = dir[len(pre):]
		folders, _ := dirs(parent)
		for _, c := range slices.Concat(folders, slices.Sorted(maps.Keys(f.in.Policy.Aliases))) {
			if strings.EqualFold(encode(c), rest) {
				return c, rest, false, true
			}
		}
		for _, c := range folders {
			if below, ok := cutFolder(rest, c); ok && len(c) > len(folder) && below != "" && subfolder(filepath.Join(parent, c), below) {
				folder = c
			}
		}
		if folder == "" {
			return rest, rest, true, true
		}
		return folder, rest, false, true
	}
	return "", "", false, false
}

// cutFolder takes folder's encoded name and its separator off rest.
func cutFolder(rest, folder string) (below string, ok bool) {
	e := encode(folder)
	if len(rest) < len(e) || !strings.EqualFold(rest[:len(e)], e) {
		return "", false
	}
	if len(rest) == len(e) {
		return "", true
	}
	return rest[len(e)+1:], rest[len(e)] == '-'
}

// subfolder reports whether rest encodes a real folder under dir. Under a
// dot folder (.worktrees) what follows need not be there any more.
func subfolder(dir, rest string) bool {
	folders, _ := dirs(dir)
	for _, c := range folders {
		below, ok := cutFolder(rest, c)
		if ok && (below == "" || strings.HasPrefix(c, ".") || subfolder(filepath.Join(dir, c), below)) {
			return true
		}
	}
	return false
}

// vault: the areas are one global root; a note whose frontmatter names a
// known project moves to that project's root, next to its 10-Projects
// folder; 50-Sessions gives one root per subfolder. A note of an excluded
// project, or one that may be, is in none of them: it never falls back to
// global.
func (f *finder) vault(v string) {
	byScope := map[string]*docindex.SyncRoot{}
	root := func(prefix, slug, class, folder string) *docindex.SyncRoot {
		name, scope := strings.TrimSuffix(prefix, "-"), "global"
		if slug != "" {
			name, scope = rootName(prefix, slug), "project:"+slug
		}
		key := name + " " + scope
		r := byScope[key]
		if r == nil {
			r = &docindex.SyncRoot{IndexRoot: config.IndexRoot{Name: name, Root: v, Scope: scope, Class: class}}
			byScope[key] = r
		}
		if slug != "" && folder != "" && !strings.EqualFold(folder, slug) && r.Alias == "" {
			r.Alias = folder
		}
		return r
	}
	sub := func(area, prefix, class string) {
		folders, files := dirs(filepath.Join(v, area))
		for _, name := range folders {
			if strings.HasPrefix(name, ".") || f.excluded(name, filepath.Join(v, area, name)) {
				continue
			}
			if area == vaultSessions && tempDir.MatchString(name) {
				f.temp++
				continue
			}
			slug := f.slug(name)
			if slug == "" {
				f.skip(filepath.Join(v, area, name), "not a project name")
				continue
			}
			f.known[slug] = true
			r := root(prefix, slug, class, name)
			r.Paths = append(r.Paths, area+"/"+name)
		}
		for _, name := range files { // loose notes belong to no project
			if strings.EqualFold(filepath.Ext(name), ".md") && !docindex.Denied(name, f.deny) {
				r := root(prefix, "", class, "")
				r.Paths = append(r.Paths, area+"/"+name)
			}
		}
	}
	sub(vaultProjects, "vault-", domain.RootNotes)
	sub(vaultSessions, "vault-sessions-", domain.RootSessions)

	var areas, all []string
	for _, a := range slices.Concat(vaultAreas, []string{vaultProjects, vaultSessions}) {
		if isDir(filepath.Join(v, a)) {
			all = append(all, a)
			if slices.Contains(vaultAreas, a) {
				areas = append(areas, a)
			}
		}
	}
	if len(areas) > 0 {
		global := root("vault-", "", domain.RootNotes, "")
		global.Paths = append(global.Paths, areas...)
	}
	// The index walker reads the files, so its rules (no symlink, no denied
	// name, the size cap) hold here too.
	if len(all) == 0 { // no paths would be the whole vault
		return
	}
	docs, err := walk(docindex.SyncRoot{IndexRoot: config.IndexRoot{Name: "v", Root: v, Scope: "global", Paths: all}}, f.deny)
	for _, d := range docs {
		rel := strings.TrimPrefix(d.Path, "v/")
		meta, _ := mdchunk.SplitMeta(d.Text)
		if excluded, unread := f.excludedNote(rel, d.Text); excluded {
			f.noRoot = append(f.noRoot, rel)
			if unread {
				f.unread = append(f.unread, "excluded: "+rel+" (its frontmatter cannot be read, so it may name an excluded project)")
			}
			continue
		}
		area, _, _ := strings.Cut(rel, "/")
		if !slices.Contains(areas, area) {
			continue
		}
		name := meta.Value("project")
		slug := f.slug(name)
		if slug == "" || !f.known[slug] {
			names, _ := projectNames(d.Text)
			if name = cmp.Or(name, strings.Join(names, ", ")); name != "" {
				f.strays[name]++
			}
			continue
		}
		global := root("vault-", "", domain.RootNotes, "")
		global.Exclude = append(global.Exclude, rel)
		r := root("vault-", slug, domain.RootNotes, "")
		r.Paths = append(r.Paths, rel)
	}
	for _, r := range byScope {
		slices.Sort(r.Paths)
		for _, rel := range f.noRoot {
			if under(r.Paths, rel) {
				r.Exclude = append(r.Exclude, rel)
			}
		}
		slices.Sort(r.Exclude)
		r.Err = err // unread frontmatter may name an excluded project
		f.out = append(f.out, *r)
	}
}

// finish leaves what a configured root already indexes to it, makes the names
// unique and applies the enable switch.
func (f *finder) finish() []docindex.SyncRoot {
	slices.SortStableFunc(f.out, func(a, b docindex.SyncRoot) int { return cmp.Compare(a.Name, b.Name) })
	taken := map[string]bool{}
	for _, c := range f.in.Configured {
		taken[strings.ToLower(c.Name)] = true
	}
	var out []docindex.SyncRoot
	owned := newOwned(f.in.Configured, f.deny)
	for _, r := range f.out {
		if r.Off = !f.in.Conf.Enabled(r.Name); r.Off && !f.in.All {
			continue
		}
		if !f.leaveOwned(&r, owned) {
			continue
		}
		if taken[r.Name] || !domain.ValidScope(r.Scope) {
			f.dropped = append(f.dropped, "dropped: "+r.Root+" (root name "+r.Name+" is taken)")
			f.lost = append(f.lost, r.Name)
			continue
		}
		taken[r.Name] = true
		r.Quarantine = true
		out = append(out, r)
	}
	f.supersede(out, owned)
	return out
}
