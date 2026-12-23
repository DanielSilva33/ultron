package discover

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// missing lists the names enable holds that discovery did not find, and the
// last known entry of each. A folder that is gone and a typo look the same,
// so neither hides docs. A root that index.deny or an opt-out took away is
// not missing: it must leave the list.
func (f *finder) missing() (names []string, kept []config.IndexRoot) {
	is := func(name string) func(config.IndexRoot) bool {
		return func(r config.IndexRoot) bool { return strings.EqualFold(r.Name, name) }
	}
	for _, name := range f.in.Conf.Enable {
		if name == "*" || slices.ContainsFunc(f.out, func(r docindex.SyncRoot) bool { return is(name)(r.IndexRoot) }) ||
			slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
			continue
		}
		i := slices.IndexFunc(f.in.Known, is(name))
		if f.excludedName(name) || i >= 0 && f.excludedEntry(f.in.Known[i], ignored) {
			continue
		}
		names = append(names, name)
		if i >= 0 && !slices.ContainsFunc(f.in.Configured, is(name)) {
			kept = append(kept, f.in.Known[i])
		}
	}
	return names, kept
}

// gone lists the roots of the last look that are not here any more and that
// nobody took away: still enabled, not configured, denied or opted out. A
// root whose folders stand has only lost its notes: one was retagged or
// deleted.
func (f *finder) gone(missing []string) (names []string) {
	for _, r := range f.in.Last {
		same := func(n string) bool { return strings.EqualFold(n, r.Name) }
		if f.stands(r) || !f.in.Conf.Enabled(r.Name) || slices.ContainsFunc(missing, same) ||
			slices.ContainsFunc(f.out, func(o docindex.SyncRoot) bool { return same(o.Name) }) ||
			slices.ContainsFunc(f.in.Configured, func(c config.IndexRoot) bool { return same(c.Name) }) ||
			f.excludedName(r.Name) || f.excludedEntry(r, ignored) {
			continue
		}
		names = append(names, r.Name)
	}
	return names
}

// stands reports whether the folders r was made of are there. A project's
// root in the vault has the vault as Root and its own folders in Paths, next
// to notes that may go.
func (f *finder) stands(r config.IndexRoot) bool {
	if !isFolder(r.Root) {
		return false
	}
	if r.Root != f.in.Conf.Vault || !strings.HasPrefix(r.Scope, "project:") {
		return true
	}
	return !slices.ContainsFunc(r.Paths, func(p string) bool {
		area := path.Dir(p)
		return (area == vaultProjects || area == vaultSessions) && !isFolder(filepath.Join(r.Root, p))
	})
}

// isFolder follows a symlink: a vault may be one.
func isFolder(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}

func (f *finder) excludedName(name string) bool {
	name = strings.ToLower(name)
	for _, pre := range []string{"docs-", "claude-", "mem-", "vault-sessions-", "vault-"} {
		if rest, ok := strings.CutPrefix(name, pre); ok {
			return f.barred(rest) || pre == "mem-" && f.offPrefix(rest)
		}
	}
	return false
}

// standing is what the roots file may still list while a folder cannot be
// read: no root is looked for, and a revocation does not wait for the folder.
func (f *finder) standing() []config.IndexRoot {
	out := []config.IndexRoot{}
	for _, r := range f.in.Known {
		if slices.ContainsFunc(f.in.Configured, func(c config.IndexRoot) bool { return strings.EqualFold(c.Name, r.Name) }) {
			if !f.deniedEntry(r) { // tiers and ignore files do not reach a listed root
				out = append(out, r)
			}
			continue
		}
		// "*" covers what discovery adds, and all of that is Quarantine: a
		// root taken out of index.roots is not.
		if f.in.Conf.Enabled(r.Name) && r.Quarantine && !f.excludedName(r.Name) && !f.excludedEntry(r, marked) {
			out = append(out, r)
		}
	}
	return out
}

// excludedEntry judges a root by its last entry, for a folder that is gone.
// ignored says whether a folder opted out.
func (f *finder) excludedEntry(r config.IndexRoot, ignored func(dir string) bool) bool {
	if slug, ok := strings.CutPrefix(r.Scope, "project:"); f.deniedEntry(r) || ok && f.excluded(slug, "") {
		return true
	}
	for dir := r.Root; ; dir = filepath.Dir(dir) {
		if ignored(dir) {
			return true
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	// It holds a note that no root may hold any more.
	return r.Root == f.in.Conf.Vault && slices.ContainsFunc(f.noRoot, func(rel string) bool { return under(r.Paths, rel) })
}

// deniedEntry: index.deny names the folder or one of the paths. The brain
// hides a root whole or not at all, so one denied path takes the root.
func (f *finder) deniedEntry(r config.IndexRoot) bool {
	return docindex.Denied(r.Root, f.deny) || slices.ContainsFunc(r.Paths, func(p string) bool { return docindex.Denied(p, f.deny) })
}

// under reports whether rel is one of paths or below one.
func under(paths []string, rel string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return p == rel || strings.HasPrefix(rel, p+"/") })
}
