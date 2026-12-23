package card

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Local is the host the card runs on, as its hook sees it: the host id the
// brain records and the capture roots (config.json).
type Local struct {
	Host   string
	Roots  []string
	Policy domain.Policy
}

// resolveDir picks the work tree the card reads: the operator's --cwd,
// else the first placeable one the brain knows of the run's cwd, the folder
// of its latest file write, the folder its latest Bash command cd'd into,
// and (main runs only) its session's cwd, joined to the run's
// project folder under the local roots. Every candidate, --cwd included,
// must sit in the run's own project folder, and so must the work tree's top;
// its git dirs must be under the roots (gitDirsConfined). It returns the real path of the top, so every later git
// call runs there (see git). Any refusal comes before git runs on the path,
// except the top lookup, itself a hardened git call that cannot discover a
// repository at or above a root.
func resolveDir(ctx context.Context, d api.RunDetail, o Options) (dir, refusal string) {
	brain := ""
	cands := []*string{d.RunCwd, writeDir(d.WriteTarget), d.BashCwd}
	// A subagent shares its session but not its cwd: the session's is the
	// main agent's, wherever that went.
	if d.Run.Kind == "main" {
		cands = append(cands, d.Cwd)
	}
	for _, c := range cands {
		if placeable(c) {
			brain = *c
			break
		}
	}
	if o.Cwd == "" && brain == "" {
		return "", "cwd unknown (pass --cwd)"
	}
	if d.Run.HostID != o.Local.Host {
		return "", "run is on host " + d.Run.HostID + ", not this one (" + o.Local.Host + ")"
	}
	slug := d.Run.ProjectSlug
	dir = o.Cwd
	if dir == "" {
		if filepath.Clean(brain) != brain {
			return "", "refused cwd " + brain + ": not a clean relative path"
		}
		proj, refusal := projectDir(slug, o.Local)
		if refusal != "" {
			return "", refusal
		}
		dir = filepath.Join(proj, brain)
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || slices.Contains(strings.Split(dir, string(filepath.Separator)), "..") {
		return "", "refused cwd " + dir + ": not a clean absolute path"
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "cwd gone"
	}
	roots := edge.ExpandRoots(o.Local.Roots)
	if o.Cwd == "" && !underRoots(dir, o.Local) {
		return "", "refused cwd " + dir + ": outside the configured roots"
	}
	switch c := edge.ResolveProject(real, roots, o.Local.Policy); {
	case c.Dir == "":
		return "", "refused cwd " + dir + ": outside the configured roots"
	case c.Slug != slug:
		return "", "refused cwd " + dir + ": in project " + c.Slug + ", not the run's project " + slug
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", "cwd gone"
	}
	if _, err := gitExe(); err != nil {
		return "", err.Error()
	}
	ceiling := "GIT_CEILING_DIRECTORIES=" + strings.Join(roots, string(filepath.ListSeparator))
	top, err := git(ctx, real, []string{ceiling}, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return "", "not a git work tree"
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", "cwd gone"
	}
	// A repository's core.worktree can point anywhere: the top must be in
	// the run's project folder.
	if t := edge.ResolveProject(top, roots, o.Local.Policy); t.Dir == "" || t.Slug != slug {
		return "", "refused work tree " + top + ": outside the project folder of " + slug
	}
	if err := stillTop(ctx, top, o.Local); err != nil {
		return "", err.Error()
	}
	return top, ""
}

// placeable is a cwd the hook recorded whole and inside the project folder:
// not quarantined, not cut at 300 bytes (on a rune boundary), not a home
// path written as ~/…, and local.
func placeable(p *string) bool {
	return p != nil && *p != "" && *p != scanner.Quarantined && len(*p) <= 300-utf8.UTFMax &&
		filepath.IsLocal(*p) && !strings.HasPrefix(*p, "~"+string(filepath.Separator))
}

// writeDir is the folder of the run's latest write when that write is
// placeable, else nil.
func writeDir(target *string) *string {
	if !placeable(target) {
		return nil
	}
	d := filepath.Dir(*target)
	return &d
}

// projectDir is the one folder under the roots that resolves to slug. Two
// folders (aliases in the policy, or a case pair) are refused: the card
// cannot tell which one the run used.
func projectDir(slug string, l Local) (dir, refusal string) {
	roots := edge.ExpandRoots(l.Roots)
	var found []string
	seen := map[string]bool{}
	for _, root := range roots {
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range ents {
			p := edge.ResolveProject(filepath.Join(root, e.Name()), roots, l.Policy)
			if p.Slug != slug || p.Dir == "" {
				continue
			}
			// A root and its symlink-resolved form list the same folder.
			key := p.Dir
			if real, err := filepath.EvalSymlinks(p.Dir); err == nil {
				key = real
			}
			if !seen[key] {
				seen[key] = true
				found = append(found, p.Dir)
			}
		}
	}
	switch len(found) {
	case 0:
		return "", "project " + slug + " has no folder under the configured roots"
	case 1:
		return found[0], ""
	}
	return "", fmt.Sprintf("project %s matches %d folders under the roots (%s): pass --cwd", slug, len(found), strings.Join(found, ", "))
}

func underRoots(p string, l Local) bool {
	return edge.ResolveProject(p, edge.ExpandRoots(l.Roots), l.Policy).Dir != ""
}
