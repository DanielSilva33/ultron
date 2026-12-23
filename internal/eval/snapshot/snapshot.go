// Package snapshot freezes an eval corpus. A live corpus is whatever the
// set's roots hold at run time, so two runs of one build disagree as soon
// as a file changes; a snapshot is a dated copy under ULTRON_HOME/eval
// that every later run can read instead. The copy is what the index would
// store: the edge scanner runs first, a quarantined file is left out and a
// flagged section keeps its heading and loses its text.
package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/eval"
)

// Live names the set's roots as they are now.
const Live = "live"

const (
	manifestFile = "manifest.json"
	filesDir     = "files"
	version      = 1
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// File is one stored document: its corpus path (root/rel.md) and the hash
// of the text as the index would get it.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	// Written is the source file's date; a snapshot older than it has none.
	Written time.Time `json:"written,omitzero"`
}

// Manifest describes one snapshot. Files are in corpus order, so a run on
// the snapshot indexes them as the live run did.
type Manifest struct {
	Version   int               `json:"version"`
	Name      string            `json:"name"`
	Set       string            `json:"set"`
	SetDigest string            `json:"set_digest"`
	TakenAt   time.Time         `json:"taken_at"`
	Digest    string            `json:"digest"`
	Roots     map[string]string `json:"roots"` // root name -> scope
	Files     []File            `json:"files"`
	// What the scanner kept out, as counts.
	QuarantinedFiles int `json:"quarantined_files"`
	RedactedSections int `json:"redacted_sections"`
}

// Scanned is a corpus after the edge scanner: the documents a snapshot
// stores, and their hashes.
type Scanned struct {
	Docs                               []eval.Document
	Files                              []File
	QuarantinedFiles, RedactedSections int
}

// Scan runs the doc scanner over c the way `ultron index` does.
func Scan(c *eval.Corpus) Scanned {
	var s Scanned
	for _, d := range c.Documents {
		p := docindex.Prepare(d.Path, d.Text)
		if p.Skip {
			s.QuarantinedFiles++
			continue
		}
		s.RedactedSections += len(p.Findings)
		sum := sha256.Sum256([]byte(p.Body))
		s.Docs = append(s.Docs, eval.Document{Path: d.Path, Scope: d.Scope, Text: p.Body, Written: d.Written})
		s.Files = append(s.Files, File{Path: d.Path, SHA256: hex.EncodeToString(sum[:]), Bytes: len(p.Body), Written: d.Written})
	}
	return s
}

// Digest is one hash over every path and file hash, in path order.
func Digest(files []File) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	h := sha256.New()
	for _, f := range sorted {
		fmt.Fprintf(h, "%s  %s\n", f.SHA256, f.Path)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Ref names files as a corpus of a result.
func Ref(name string, files []File, takenAt *time.Time) *eval.CorpusRef {
	var bytes int64
	for _, f := range files {
		bytes += int64(f.Bytes)
	}
	return &eval.CorpusRef{Name: name, Digest: Digest(files), Files: len(files), Bytes: bytes, TakenAt: takenAt}
}

// LiveCorpus is what the index would hold of c, as a snapshot stores it:
// a leg that reads files directly must not score text no index has.
func LiveCorpus(c *eval.Corpus) (*eval.Corpus, error) {
	s := Scan(c)
	out, err := eval.NewCorpus(s.Docs)
	if err != nil {
		return nil, err
	}
	out.Ref = Ref(Live, s.Files, nil)
	out.Ref.QuarantinedFiles, out.Ref.RedactedSections = s.QuarantinedFiles, s.RedactedSections
	return out, nil
}

// CheckName refuses a name that is not a plain folder name, and live.
func CheckName(name string) error {
	if name == Live || !nameRe.MatchString(name) {
		return fmt.Errorf("snapshot name %q: want 1-64 of [A-Za-z0-9._-], not %q", name, Live)
	}
	return nil
}

// pathless drops the path of a file error: a run's output on a private set
// may leave the machine, and the path holds the home or a private name.
func pathless(err error) error {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	case errors.As(err, &le):
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}

// ErrExists: a snapshot is never overwritten.
var ErrExists = errors.New("snapshot exists")

// Take stores c's scanned documents as dir/name. It writes a sibling
// folder first and renames it, so a failed run leaves no half snapshot.
func Take(dir, name string, src *eval.Source, c *eval.Corpus, now time.Time) (Manifest, error) {
	if err := CheckName(name); err != nil {
		return Manifest{}, err
	}
	final := filepath.Join(dir, name)
	if _, err := os.Lstat(final); err == nil {
		return Manifest{}, fmt.Errorf("%w: %s", ErrExists, name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Manifest{}, pathless(err)
	}
	s := Scan(c)
	if c.Ref != nil { // c is a LiveCorpus: the first scan's counts are on it
		s.QuarantinedFiles += c.Ref.QuarantinedFiles
		s.RedactedSections += c.Ref.RedactedSections
	}
	m := Manifest{Version: version, Name: name, Set: src.Set.Name, SetDigest: src.Digest, TakenAt: now.UTC().Truncate(time.Second),
		Digest: Digest(s.Files), Roots: map[string]string{}, Files: s.Files,
		QuarantinedFiles: s.QuarantinedFiles, RedactedSections: s.RedactedSections}
	for _, r := range src.Set.Corpus {
		m.Roots[r.Name] = r.Scope
	}
	tmp, err := os.MkdirTemp(dir, ".taking-*")
	if err != nil {
		return Manifest{}, pathless(err)
	}
	defer os.RemoveAll(tmp)
	if err := os.Mkdir(filepath.Join(tmp, filesDir), 0o700); err != nil {
		return Manifest{}, pathless(err)
	}
	root, err := os.OpenRoot(filepath.Join(tmp, filesDir))
	if err != nil {
		return Manifest{}, pathless(err)
	}
	defer root.Close()
	for i, d := range s.Docs {
		if !fs.ValidPath(d.Path) {
			return Manifest{}, fmt.Errorf("snapshot: the path of file %d of %d is not a plain relative one", i+1, len(s.Docs))
		}
		if err := root.MkdirAll(path.Dir(d.Path), 0o700); err != nil {
			return Manifest{}, pathless(err)
		}
		if err := root.WriteFile(d.Path, []byte(d.Text), 0o600); err != nil {
			return Manifest{}, pathless(err)
		}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Manifest{}, pathless(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, manifestFile), append(b, '\n'), 0o600); err != nil {
		return Manifest{}, pathless(err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return Manifest{}, pathless(err)
	}
	return m, nil
}

// ReadManifest reads dir/name's manifest without touching its files.
func ReadManifest(dir, name string) (Manifest, error) {
	if err := CheckName(name); err != nil {
		return Manifest{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, name, manifestFile))
	if err != nil {
		return Manifest{}, fmt.Errorf("snapshot %s: manifest: %w", name, pathless(err))
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("snapshot %s: %w", name, err)
	}
	if m.Version != version || m.Name != name {
		return Manifest{}, fmt.Errorf("snapshot %s: manifest is version %d of %q", name, m.Version, m.Name)
	}
	return m, nil
}

// Load reads snapshot dir/name as set's corpus. Every file must still
// hash to its manifest entry, and the set must name the same roots and
// scopes: a snapshot that changed on disk is refused, never scored.
func Load(dir, name string, set *eval.Set) (*eval.Corpus, Manifest, error) {
	m, err := ReadManifest(dir, name)
	if err != nil {
		return nil, Manifest{}, err
	}
	if m.Set != set.Name {
		return nil, Manifest{}, fmt.Errorf("snapshot %s: taken for set %q, not %q", name, m.Set, set.Name)
	}
	roots := map[string]string{}
	for _, r := range set.Corpus {
		roots[r.Name] = r.Scope
	}
	if !maps.Equal(roots, m.Roots) {
		return nil, Manifest{}, fmt.Errorf("snapshot %s: the set's corpus roots or scopes changed since it was taken", name)
	}
	root, err := os.OpenRoot(filepath.Join(dir, name, filesDir))
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("snapshot %s: %w", name, pathless(err))
	}
	defer root.Close()
	docs := make([]eval.Document, 0, len(m.Files))
	for i, f := range m.Files {
		b, err := root.ReadFile(f.Path)
		if err != nil {
			return nil, Manifest{}, fmt.Errorf("snapshot %s: file %d of %d: %w", name, i+1, len(m.Files), pathless(err))
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, Manifest{}, fmt.Errorf("snapshot %s: file %d of %d in its manifest changed on disk since it was taken", name, i+1, len(m.Files))
		}
		rootName, _, _ := strings.Cut(f.Path, "/")
		docs = append(docs, eval.Document{Path: f.Path, Scope: m.Roots[rootName], Text: string(b), Written: f.Written})
	}
	if Digest(m.Files) != m.Digest {
		return nil, Manifest{}, fmt.Errorf("snapshot %s: the manifest's file list does not hash to its digest", name)
	}
	c, err := eval.NewCorpus(docs)
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("snapshot %s: %w", name, err)
	}
	c.Ref = Ref(name, m.Files, &m.TakenAt)
	c.Ref.QuarantinedFiles, c.Ref.RedactedSections = m.QuarantinedFiles, m.RedactedSections
	return c, m, nil
}

// Newest is the latest snapshot of a set in dir, if any. A folder that is
// not a readable snapshot is skipped.
func Newest(dir, set string) (Manifest, bool) {
	entries, _ := os.ReadDir(dir)
	var best Manifest
	found := false
	for _, e := range entries {
		if !e.IsDir() || CheckName(e.Name()) != nil {
			continue
		}
		m, err := ReadManifest(dir, e.Name())
		if err != nil || m.Set != set {
			continue
		}
		if !found || m.TakenAt.After(best.TakenAt) {
			best, found = m, true
		}
	}
	return best, found
}

// Drift is how far the live files moved from a snapshot's.
type Drift struct {
	Added, Removed, Changed int
	SnapBytes, LiveBytes    int64
}

// Compare counts the files only one side has and the ones whose text
// differs.
func Compare(snap, live []File) Drift {
	var d Drift
	was := map[string]string{}
	for _, f := range snap {
		was[f.Path] = f.SHA256
		d.SnapBytes += int64(f.Bytes)
	}
	for _, f := range live {
		d.LiveBytes += int64(f.Bytes)
		switch sha, ok := was[f.Path]; {
		case !ok:
			d.Added++
		case sha != f.SHA256:
			d.Changed++
		}
		delete(was, f.Path)
	}
	d.Removed = len(was)
	return d
}

func (d Drift) String() string {
	if d.Added+d.Removed+d.Changed == 0 {
		return "identical"
	}
	pct := 0.0
	if d.SnapBytes > 0 {
		pct = 100 * float64(d.LiveBytes-d.SnapBytes) / float64(d.SnapBytes)
	}
	return fmt.Sprintf("%d files added, %d removed, %d changed, text %+.1f%%", d.Added, d.Removed, d.Changed, pct)
}
