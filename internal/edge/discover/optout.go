package discover

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// optOut holds the projects that said no, by docindex.Fold: a slug is lower
// case and the tiers keys are not, so neither can look up the other.
type optOut struct {
	off    map[string]bool // tier off, or an ignore file in the project folder
	words  []string        // of off, the names that count inside a longer one too
	tiered map[string]bool // a tier other than off, for a default of off
}

// ErrUnreadable: discovery stopped before it looked for a root.
var ErrUnreadable = errors.New("discover: nothing was indexed, a folder cannot be read and may hold opt-outs")

// readable fails when a folder discovery starts from cannot be listed. A
// missing one counts: an unmounted disk would take its opt-outs along, and
// its roots would leave the index as if they were deleted.
func (f *finder) readable() error {
	must := edge.ExpandRoots(f.in.Roots)
	var may []string // only a folder that is there and cannot be read fails
	if c := f.in.Conf.Claude; c != "" {
		must, may = append(must, c), append(may, filepath.Join(c, "projects"))
	}
	if v := f.in.Conf.Vault; v != "" {
		must, may = append(must, v), append(may, filepath.Join(v, vaultProjects))
	}
	for i, p := range slices.Concat(must, may) {
		if _, err := os.ReadDir(p); err != nil && (i < len(must) || !errors.Is(err, fs.ErrNotExist)) {
			return fmt.Errorf("%w: %w", ErrUnreadable, err)
		}
	}
	return nil
}

// readOptOut reads the tiers, the ignore files of the folders under the
// project roots and the vault's project folders, and the aliases of both.
func (f *finder) readOptOut() optOut {
	f.optOut = optOut{off: map[string]bool{}, tiered: map[string]bool{}}
	for s, t := range f.in.Policy.Tiers {
		if t == domain.TierOff {
			f.optsOut(s)
		} else {
			f.tiered[docindex.Fold(s)] = true
		}
	}
	parents := edge.ExpandRoots(f.in.Roots)
	if f.in.Conf.Vault != "" {
		parents = append(parents, filepath.Join(f.in.Conf.Vault, vaultProjects))
	}
	for _, p := range parents {
		es, _ := os.ReadDir(p)
		for _, e := range es { // a linked project folder counts too
			slug := f.in.Policy.Slug(e.Name(), true)
			switch {
			case e.Type().IsRegular():
			case ignored(filepath.Join(p, e.Name())):
				f.optsOut(e.Name(), slug)
			case f.untiered(docindex.Fold(slug)):
				// Off by default, not by name: "app" must not take a
				// "demo-app" that has a tier.
				f.offExact(e.Name(), slug)
			}
		}
	}
	var named, exact []string // added after the loop: map order must not count
	for a, s := range f.in.Policy.Aliases {
		if f.optedOut(s) {
			named = append(named, a)
		} else if f.barred(s) {
			exact = append(exact, a)
		}
	}
	f.optsOut(named...)
	f.offExact(exact...)
	return f.optOut
}

// optsOut takes names a tier or an ignore file opted out: like a denied
// name, each counts as a whole run of words, so "Lab (archived)" is Lab.
func (f *finder) optsOut(names ...string) {
	f.words = append(f.words, docindex.DenyList(names)...)
	f.offExact(names...)
}

// offExact keeps both forms of a name, as the denylist does.
func (f *finder) offExact(names ...string) {
	for _, k := range docindex.DenyList(names) {
		f.off[k] = true
	}
}

// optedOut: name holds a denied or an opted-out name as a run of words.
func (f *finder) optedOut(name string) bool {
	return docindex.Denied(name, f.deny) || docindex.Denied(name, f.words)
}

// ignored reports an ignore file in dir, or a dir that does not let us look.
func ignored(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, edge.IgnoreFile))
	return !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
}

// marked is ignored for a run whose folders may be closed: only a file that
// is seen counts, or a lost permission would take every root off the list.
func marked(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, edge.IgnoreFile))
	return err == nil
}

// excluded is the one rule every source asks before it reads a project's
// folder or note. name is the folder or frontmatter name as written; dir is
// the folder about to be read, "" for none.
func (f *finder) excluded(name, dir string) bool {
	if f.barred(name) || dir != "" && ignored(dir) {
		return true
	}
	return f.untiered(docindex.Fold(f.in.Policy.Slug(strings.TrimSpace(name), true)))
}

// untiered: the default tier is off and slug has no tier of its own.
func (f *finder) untiered(slug string) bool {
	return f.in.Policy.Default == domain.TierOff && !f.tiered[slug]
}

// barred is excluded for a name that may be no project at all: only a
// denied name or a project that opted out by name.
func (f *finder) barred(name string) bool {
	slug := f.in.Policy.Slug(strings.TrimSpace(name), true)
	if f.optedOut(name) || f.optedOut(slug) || f.off[docindex.Fold(name)] || f.off[docindex.Fold(slug)] {
		return true
	}
	// "app--worktrees-x" is a dot folder of app.
	head, _, ok := strings.Cut(name, "--")
	return ok && head != "" && f.barred(head)
}

// offPrefix: rest starts with the name of a project that opted out. For a
// folder that is gone nobody can tell "lab-x" from x inside lab.
func (f *finder) offPrefix(rest string) bool {
	run := docindex.Fold(rest) + "-"
	for s := range f.off {
		if strings.HasPrefix(run, s+"-") {
			return true
		}
	}
	return false
}

func (f *finder) barredDir(dir string) bool { return docindex.Denied(dir, f.deny) || ignored(dir) }

// excludedNote reports a vault note that belongs to an excluded project, by
// a folder on its path, its own name or its frontmatter. unread: nothing
// names one, and the frontmatter may hold a name nobody could read.
func (f *finder) excludedNote(rel, text string) (excluded, unread bool) {
	for _, seg := range strings.Split(strings.TrimSuffix(rel, filepath.Ext(rel)), "/")[1:] {
		if f.barred(seg) {
			return true, false
		}
	}
	names, ok := projectNames(text)
	for _, name := range names {
		if f.excluded(name, "") {
			return true, false
		}
	}
	return !ok, !ok
}

var (
	// projectKey finds project or projects where a key can stand, at any
	// depth and in any quotes.
	projectKey = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}_-])projects?["']?\s*:`)
	// oddName: a value that is not the name as written. An escape, a quote
	// inside a word, a nested key, an anchor, an alias or a tag.
	oddName = regexp.MustCompile(`\\|[\p{L}\p{N}]'+[\p{L}\p{N}]|:|(?:^|[\s\[,-])[&*!]`)
)

// projectNames lists every name the frontmatter gives under project or
// projects, in any letter case: a value, a list, [[links]]. An exclusion
// must see the forms routing does not read, so it reads the lines itself.
// ok is false for a block mdchunk.SplitMeta refuses and for any form that
// mentions project and is none of these.
func projectNames(text string) (names []string, ok bool) {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	text = strings.TrimLeft(text, "\ufeff \t\n")
	if first, _, _ := strings.Cut(text, "\n"); strings.TrimRight(first, " \t") != "---" {
		return nil, true
	}
	meta, _ := mdchunk.SplitMeta(text)
	if meta.Block == "" {
		return nil, false
	}
	ok = true
	in, open := false, false // open: a plain value the next line may go on
	lines := strings.Split(strings.TrimRight(meta.Block, "\n"), "\n")
	for _, l := range lines[1 : len(lines)-1] {
		if l = strings.TrimRight(l, " \t"); l == "" {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' && l[0] != '-' {
			key, v, _ := strings.Cut(l, ":")
			if in = strings.EqualFold(key, "project") || strings.EqualFold(key, "projects"); in {
				l, open = v, false
			}
		}
		if !in {
			ok = ok && !projectKey.MatchString(l)
			continue
		}
		if l = strings.TrimSpace(l); l == "" { // a no-break space, a form feed
			continue
		}
		item := l == "-" || strings.HasPrefix(l, "- ")
		if oddName.MatchString(l) || open && !item && !strings.ContainsAny(l[:1], "]}#") {
			ok = false
		}
		for _, n := range strings.FieldsFunc(l, func(r rune) bool { return strings.ContainsRune("[]{},|/#\"'", r) }) {
			if n = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "- ")); docindex.Fold(n) != "" {
				names = append(names, n)
				open = true
			}
		}
		if strings.ContainsAny(l[max(0, len(l)-1):], "[{,") {
			open = false
		}
	}
	return names, ok
}

// Excluder returns discovery's own rule for a reader that is not discovery
// (the turn pass). It takes the whole working directory: a project that
// opted out also counts inside another one, as in demo-app/.worktrees/lab,
// and on both sides of a symlink. Outside every root each folder counts.
func Excluder(in Input) (func(cwd string) bool, error) {
	if in.Deny == nil {
		return nil, config.ErrNoDeny
	}
	f := &finder{in: in, deny: docindex.DenyList(in.Deny), known: map[string]bool{}, strays: map[string]int{}}
	if err := f.readable(); err != nil {
		return nil, err
	}
	f.optOut = f.readOptOut()
	roots := edge.ExpandRoots(in.Roots)
	return func(cwd string) bool {
		for _, p := range edge.Locations(cwd) {
			if docindex.Denied(p, f.deny) {
				return true
			}
			dir, rel, inRoot := edge.BelowRoot(p, roots)
			for i, seg := range strings.Split(rel, string(filepath.Separator)) {
				dir = filepath.Join(dir, seg)
				if inRoot && i == 0 && f.excluded(seg, dir) || f.barred(seg) || ignored(dir) {
					return true
				}
			}
		}
		return false
	}, nil
}
