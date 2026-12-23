// Package edge is the host side of Ultron. This file and hook.go are the
// `ultron hook` path: no network, no database, always exit 0.
package edge

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// IgnoreFile at a project root turns capture off for that project.
const IgnoreFile = ".ultron-ignore"

// Project is where a cwd belongs.
type Project struct {
	Slug string
	Dir  string // project root, "" for _other
	Rel  string // cwd relative to Dir
	Tier domain.Tier
}

// foldCase: APFS is case-insensitive, so a path's case never changes the project.
var foldCase = runtime.GOOS == "darwin"

// ExpandRoots keeps the absolute roots and adds each one's symlink-resolved
// form, so a cwd reported either way matches. Call it once per hook run.
func ExpandRoots(roots []string) []string {
	out := make([]string, 0, 2*len(roots))
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			continue
		}
		r = filepath.Clean(r)
		out = append(out, r)
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			out = append(out, real)
		}
	}
	return out
}

// ResolveProject maps cwd to the first folder under a root, then its tier:
// the user's policy, overridden to off by IgnoreFile. When cwd goes through
// a symlink, the lower tier of its spelled and its real location wins.
func ResolveProject(cwd string, roots []string, pol domain.Policy) Project {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return otherProject(pol)
	}
	cwd = filepath.Clean(cwd)
	p, matched := resolveUnder(cwd, roots, pol)
	if real, ok := realPath(cwd); ok && real != cwd {
		if q, _ := resolveUnder(real, roots, pol); !matched || !q.Tier.AtLeast(p.Tier) {
			p = q
		}
	}
	return p
}

// FindProject is the project folder named slug under a root, for a verb
// that takes --project instead of a cwd.
func FindProject(slug string, roots []string, pol domain.Policy) (Project, bool) {
	for _, root := range roots {
		es, _ := os.ReadDir(root)
		for _, e := range es {
			if !e.IsDir() {
				continue
			}
			if p := ResolveProject(filepath.Join(root, e.Name()), roots, pol); p.Dir != "" && strings.EqualFold(p.Slug, slug) {
				return p, true
			}
		}
	}
	return Project{}, false
}

// realPath resolves symlinks in the deepest existing ancestor of p, so a path
// that does not exist yet (a new file) still resolves.
func realPath(p string) (string, bool) {
	suffix := ""
	for i := 0; i < 64; i++ {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, suffix), true
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		suffix = filepath.Join(filepath.Base(p), suffix)
		p = parent
	}
	return "", false
}

// Locations is cwd as it is spelled and, when a symlink is on the way, as
// the disk has it: a rule that keeps a folder out must hold for both.
func Locations(cwd string) []string {
	cwd = filepath.Clean(cwd)
	if real, ok := realPath(cwd); ok && real != cwd {
		return []string{cwd, real}
	}
	return []string{cwd}
}

// BelowRoot splits path at the first root that holds it, in the order
// ResolveProject looks. ok is false under none: rel is then all of path.
func BelowRoot(path string, roots []string) (root, rel string, ok bool) {
	for _, r := range roots {
		if rel, ok := under(filepath.Clean(r), path); ok {
			return r, rel, true
		}
	}
	top := string(filepath.Separator)
	return top, strings.TrimPrefix(path, top), false
}

func resolveUnder(cwd string, roots []string, pol domain.Policy) (Project, bool) {
	for _, root := range roots {
		rel, ok := under(filepath.Clean(root), cwd)
		if !ok {
			continue
		}
		folder, rest, _ := strings.Cut(rel, string(filepath.Separator))
		p := Project{Slug: pol.Slug(folder, foldCase), Dir: filepath.Join(root, folder), Rel: rest}
		p.Tier = pol.Tier(p.Slug)
		if scanner.HasControl(p.Slug) {
			// The brain refuses the slug: it ships as _other, at _other's tier.
			p.Slug, p.Tier = domain.OtherProject, pol.Tier(domain.OtherProject)
		}
		if p.Tier != domain.TierOff {
			if _, err := os.Lstat(filepath.Join(p.Dir, IgnoreFile)); err == nil {
				p.Tier = domain.TierOff
			}
		}
		return p, true
	}
	return otherProject(pol), false
}

func otherProject(pol domain.Policy) Project {
	return Project{Slug: domain.OtherProject, Tier: pol.Tier(domain.OtherProject)}
}

// under returns path relative to a clean, absolute root when path is strictly
// inside it, comparing case-insensitively where the filesystem does.
func under(root, path string) (string, bool) {
	if !filepath.IsAbs(root) {
		return "", false
	}
	if root != string(filepath.Separator) {
		root += string(filepath.Separator)
	}
	if len(path) <= len(root) {
		return "", false
	}
	head := path[:len(root)]
	if head != root && !(foldCase && strings.EqualFold(head, root)) {
		return "", false
	}
	return path[len(root):], true
}
