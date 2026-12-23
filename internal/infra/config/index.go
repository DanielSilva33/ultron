package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// IndexRoot is one folder the doc indexer may read. Doc paths start with
// Name, and the brain gives every doc under it Scope, whatever a caller
// sends: the allowlist is the only place a scope comes from.
type IndexRoot struct {
	Name  string   `json:"name"`
	Root  string   `json:"root"`            // absolute, on the edge host
	Scope string   `json:"scope"`           // project:<slug>, shared:<slug> or global
	Paths []string `json:"paths,omitempty"` // limits the walk to these files or folders under Root
	// Class is a domain.RootClasses name for the ranking, "" for none. A
	// brain from before it refuses a roots file that holds one.
	Class string `json:"class,omitempty"`
	// Quarantine takes the sections the injection lint hits out of default
	// results. Every discovered root has it: nobody read those files before
	// they were indexed. A root listed in config.json does not, unless it
	// says so: its hits are counted, listed and marked at render. The price
	// is that an injected line in a listed folder reaches a session, marked;
	// the other way hides our own runbooks, which quote `| sh` and "you are
	// now", from the searches that need them most.
	Quarantine bool `json:"quarantine,omitempty"`
}

// Index is the index block of config.json.
type Index struct {
	Roots []IndexRoot `json:"roots"`
	// Discover never reaches the roots file: the brain needs names and
	// scopes only.
	Discover *Discover `json:"discover,omitempty"`
	// Deny names the folders, files and projects `ultron index` never
	// reads, in any root. Discovery refuses to run without the key, so a
	// config that forgot it mirrors nothing nobody listed; [] says there are
	// none.
	Deny []string `json:"deny,omitempty"`
	// State names a project's state note: project slug to doc path,
	// <root>/<rel>.md. A project it leaves out is searched for one
	// (domain.StateNote). It never reaches the roots file.
	State map[string]string `json:"state,omitempty"`
}

// ErrNoDeny: discovery was asked for and index.deny is absent.
var ErrNoDeny = errors.New(`config.json has no index.deny: discovery needs the names it must never read ("deny": [] for none)`)

// Discover tells `ultron index` where to look for roots nobody listed. A
// found root is only reported until Enable names it.
type Discover struct {
	Claude string `json:"claude,omitempty"` // Claude Code's folder: CLAUDE.md and projects/<dir>/memory
	Vault  string `json:"vault,omitempty"`  // a notes vault laid out in numbered areas
	Repos  bool   `json:"repos,omitempty"`  // every git repository directly under config.json's roots
	// Enable holds root names as the dry run prints them, or "*".
	Enable []string `json:"enable,omitempty"`
}

// Enabled reports whether a discovered root is switched on.
func (d *Discover) Enabled(name string) bool {
	if d == nil {
		return false
	}
	for _, e := range d.Enable {
		if e == "*" || strings.EqualFold(e, name) {
			return true
		}
	}
	return false
}

var indexNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Scopes maps each root name to its scope.
func (x Index) Scopes() map[string]string {
	m := make(map[string]string, len(x.Roots))
	for _, r := range x.Roots {
		m[r.Name] = r.Scope
	}
	return m
}

// DocRoots is the allowlist as the brain reads it.
func (x Index) DocRoots() domain.DocRoots {
	m := make(domain.DocRoots, len(x.Roots))
	for _, r := range x.Roots {
		m[r.Name] = domain.DocRoot{Scope: r.Scope, Class: r.Class, Quarantine: r.Quarantine}
	}
	return m
}

// Validate checks every root; the error names the offending key.
func (x Index) Validate() error {
	var errs []error
	seen := map[string]bool{}
	for i, r := range x.Roots {
		at := fmt.Sprintf("index.roots[%d]", i)
		if !indexNameRe.MatchString(r.Name) {
			errs = append(errs, fmt.Errorf("%s.name: %q, want 1-64 of [A-Za-z0-9._-]", at, r.Name))
		}
		if k := strings.ToLower(r.Name); seen[k] {
			errs = append(errs, fmt.Errorf("%s.name: %q is not unique (case-insensitively)", at, r.Name))
		} else {
			seen[k] = true
		}
		if !filepath.IsAbs(r.Root) || filepath.Clean(r.Root) != r.Root || !cacheSafe(r.Root, 4096) {
			errs = append(errs, fmt.Errorf("%s.root: %q, want a clean absolute path", at, r.Root))
		}
		if !domain.ValidScope(r.Scope) {
			errs = append(errs, fmt.Errorf("%s.scope: %q, want project:<slug>, shared:<slug> or global", at, r.Scope))
		}
		if !domain.ValidRootClass(r.Class) {
			errs = append(errs, fmt.Errorf("%s.class: %q, want one of %s", at, r.Class, strings.Join(domain.RootClasses, ", ")))
		}
		for _, p := range r.Paths {
			if !fs.ValidPath(p) {
				errs = append(errs, fmt.Errorf("%s.paths: %q is not a clean relative path", at, p))
			}
		}
	}
	for _, slug := range slices.Sorted(maps.Keys(x.State)) {
		root, rel, _ := strings.Cut(x.State[slug], "/")
		if !domain.ValidScope("project:"+slug) || !indexNameRe.MatchString(root) || !fs.ValidPath(rel) || rel == "." || !strings.HasSuffix(rel, ".md") {
			errs = append(errs, fmt.Errorf("index.state: %q: %q, want a project slug and <root>/<rel>.md", slug, x.State[slug]))
		}
	}
	for _, e := range x.Deny {
		if !strings.ContainsFunc(e, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) || strings.ContainsAny(e, `/\`) {
			errs = append(errs, fmt.Errorf("index.deny: %q, want one folder, file or project name", e))
		}
	}
	if d := x.Discover; d != nil {
		for key, p := range map[string]string{"claude": d.Claude, "vault": d.Vault} {
			if p != "" && (!filepath.IsAbs(p) || filepath.Clean(p) != p || !cacheSafe(p, 4096)) {
				errs = append(errs, fmt.Errorf("index.discover.%s: %q, want a clean absolute path", key, p))
			}
		}
		for _, e := range d.Enable {
			if e != "*" && !indexNameRe.MatchString(e) {
				errs = append(errs, fmt.Errorf("index.discover.enable: %q, want a root name or \"*\"", e))
			}
		}
	}
	return errors.Join(errs...)
}

// IndexConfig decodes and validates the index block.
func (u User) IndexConfig() (Index, error) {
	if len(u.Index) == 0 {
		return Index{}, errors.New("config.json has no index block (see deploy/config.example.json)")
	}
	return decodeIndex(u.Index)
}

func decodeIndex(raw json.RawMessage) (Index, error) {
	var x Index
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&x); err != nil {
		return x, fmt.Errorf("index: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return x, errors.New("index: trailing data")
	}
	return x, x.Validate()
}

// IndexRootsPath is the brain's copy of the allowlist: the roots only,
// written by `ultron index`. Compose mounts its folder, so the brain never
// sees the rest of config.json (host paths of other tools, backup hosts,
// provider settings).
func IndexRootsPath(home string) string { return filepath.Join(home, "index", "roots.json") }

// WriteIndexRoots writes x to path as 0600 JSON and reports whether the
// content changed; an unreadable old file counts as changed.
func WriteIndexRoots(path string, x Index) (bool, error) {
	if err := x.Validate(); err != nil {
		return false, err
	}
	b, err := json.MarshalIndent(Index{Roots: x.Roots}, "", "  ")
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	if old, err := readSecret(path); err == nil && bytes.Equal(old, b) {
		return false, nil
	}
	return true, WriteSecret(path, b)
}

// StateNotes is the state notes the index runs found, per root: the brain
// reads it beside the roots file, and never sees the files themselves.
type StateNotes struct {
	Roots map[string][]domain.StateNote `json:"roots"`
}

// StateNotesPath is beside the roots file.
func StateNotesPath(rootsFile string) string {
	return filepath.Join(filepath.Dir(rootsFile), "state.json")
}

// ReadStateNotes answers none when no run has written the file.
func ReadStateNotes(path string) (n StateNotes, err error) {
	b, err := readSecret(path)
	if errors.Is(err, fs.ErrNotExist) {
		return n, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &n)
	}
	return n, err
}

// WriteStateNotes puts the roots this run walked over those of earlier runs,
// and forgets the roots that are not listed.
func WriteStateNotes(path string, run map[string][]domain.StateNote, listed []IndexRoot) error {
	old, _ := ReadStateNotes(path) // a broken file is written anew
	n := StateNotes{Roots: map[string][]domain.StateNote{}}
	for _, r := range listed {
		notes, ok := run[r.Name]
		if !ok {
			notes = old.Roots[r.Name]
		}
		if len(notes) > 0 {
			n.Roots[r.Name] = notes
		}
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return WriteSecret(path, append(b, '\n'))
}

// Quarantines is what the last real run of `ultron index` left out: the
// number of files it quarantined whole, per root, and of vault notes in no
// root because their frontmatter cannot be read.
type Quarantines struct {
	At          time.Time      `json:"at"`
	Files       map[string]int `json:"files"`
	UnreadNotes int            `json:"unread_notes"`
	// Runs is when the last run that finished each root began: a file that was
	// there by then has had its turn.
	Runs map[string]time.Time `json:"runs,omitempty"`
}

// QuarantinesPath is beside the roots file.
func QuarantinesPath(home string) string { return filepath.Join(home, "index", "quarantined.json") }

// ReadQuarantines answers a zero At when no run has written the file.
func ReadQuarantines(path string) (q Quarantines, err error) {
	b, err := readSecret(path)
	if errors.Is(err, fs.ErrNotExist) {
		return q, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &q)
	}
	return q, err
}

// WriteQuarantines puts run over the counts of earlier runs, since a run may
// index one root only, and forgets the roots that are not listed. unread is
// of the whole vault in every run. began is when the run started, done the
// roots it finished.
func WriteQuarantines(path string, began, at time.Time, run map[string]int, done []string, unread int, listed []IndexRoot) error {
	old, _ := ReadQuarantines(path) // a broken file is written anew
	q := Quarantines{At: at.UTC().Truncate(time.Second), Files: map[string]int{}, UnreadNotes: unread, Runs: map[string]time.Time{}}
	for _, r := range listed {
		if n, ok := run[r.Name]; ok {
			q.Files[r.Name] = n
		} else if n, ok := old.Files[r.Name]; ok {
			q.Files[r.Name] = n
		}
		if slices.Contains(done, r.Name) {
			q.Runs[r.Name] = began.UTC()
		} else if t, ok := old.Runs[r.Name]; ok {
			q.Runs[r.Name] = t
		}
	}
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	return WriteSecret(path, append(b, '\n'))
}

// IndexScopes is the brain's live view of the roots file. Get re-reads it
// when the file is replaced or its size or mtime moves. A file that cannot be
// read or parsed keeps the last good roots and is tried again on every call;
// a file that is gone hides every doc. OnError hears of each problem once.
type IndexScopes struct {
	Path    string
	OnError func(error)

	mu    sync.Mutex
	fi    os.FileInfo // of the last good load
	roots domain.DocRoots
	said  string                       // the problem last reported
	read  func(string) ([]byte, error) // nil: readSecret
}

// Get is the current allowlist, never nil. The caller must not change it.
func (s *IndexScopes) Get() domain.DocRoots {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.roots == nil {
		s.roots = domain.DocRoots{}
	}
	fi, err := os.Stat(s.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.fi, s.roots = nil, domain.DocRoots{}
		s.report(fmt.Errorf("no roots file, so every doc is hidden until ultron index writes one: %w", err))
		return s.roots
	case err != nil:
		s.report(fmt.Errorf("keeping the last good roots: %w", err))
		return s.roots
	case s.fi != nil && os.SameFile(s.fi, fi) && s.fi.Size() == fi.Size() && s.fi.ModTime().Equal(fi.ModTime()):
		return s.roots
	}
	read := s.read
	if read == nil {
		read = readSecret
	}
	b, err := read(s.Path)
	var x Index
	if err == nil {
		x, err = decodeIndex(b)
	}
	if err != nil { // a file gone since the Stat too: the next call decides
		s.report(fmt.Errorf("keeping the last good roots: %s: %w", s.Path, err))
		return s.roots
	}
	s.fi, s.roots, s.said = fi, x.DocRoots(), ""
	return s.roots
}

func (s *IndexScopes) report(err error) {
	if msg := err.Error(); msg != s.said {
		s.said = msg
		if s.OnError != nil {
			s.OnError(err)
		}
	}
}

// LoadIndexScopes is the brain's view of the allowlist: root name to scope,
// from the roots file. No file is no roots, so every doc is refused; any key
// but roots and their name, root, scope, paths, class and quarantine is an
// error. The file is read like a secret.
func LoadIndexScopes(path string) (map[string]string, error) {
	x, err := LoadIndexRoots(path)
	if err != nil {
		return nil, err
	}
	return x.Scopes(), nil
}

// LoadIndexRoots is the roots file whole; no file is no roots.
func LoadIndexRoots(path string) (Index, error) {
	b, err := readSecret(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Index{}, nil
	}
	if err != nil {
		return Index{}, err
	}
	x, err := decodeIndex(b)
	if err != nil {
		return x, fmt.Errorf("%s: %w", path, err)
	}
	return x, nil
}
