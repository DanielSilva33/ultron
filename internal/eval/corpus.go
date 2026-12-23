package eval

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// Root is one corpus folder. Every chunk under it carries its scope, and its
// anchors start with its name.
type Root struct {
	Name  string `json:"name"`
	Root  string `json:"root"`
	Scope string `json:"scope"`
	// Paths limits the walk to these files or folders, relative to Root.
	Paths []string `json:"paths,omitempty"`
	// Class is the root's domain class ("" is none), for the root_prior axis.
	Class string `json:"class,omitempty"`
	// Skip names what the walk never enters or reads, by the name of the
	// folder or file. Set by the indexer; nil skips nothing.
	Skip func(name string) bool `json:"-"`
	// Exclude holds paths under Root the walk leaves out (another root owns
	// them); SkipDirs holds folder names it never enters.
	Exclude  []string `json:"-"`
	SkipDirs []string `json:"-"`
}

// Chunk is the text under one heading, down to the next heading of any level.
type Chunk struct {
	Anchor string // name/rel.md#slug; name/rel.md for text before the first heading
	Doc    string // name/rel.md
	Scope  string
	Text   string
	Tokens int
	hay    string // lower-cased anchor and text, for the grep leg
}

// Document is one whole markdown file, for legs that index it themselves.
type Document struct {
	Path  string // name/rel.md
	Scope string
	Text  string
	// Written is the file's date, for the state note's choice; zero when the
	// source keeps none.
	Written time.Time
}

// Corpus is every markdown chunk of a set's roots.
type Corpus struct {
	Chunks    []Chunk
	Documents []Document
	// Ref is set by the loader that knows where the files came from; a run
	// copies it into its result.
	Ref *CorpusRef
	// TooLarge names the files over 1 MiB, which are not read.
	TooLarge []string
	byAnchor map[string]int
	docs     map[string]bool
}

// CorpusRef names the files a run read: the set's roots as they were then
// (live), or a snapshot. Two runs are comparable only on one Digest.
type CorpusRef struct {
	Name    string     `json:"name"`
	Digest  string     `json:"digest"` // see eval/snapshot
	Files   int        `json:"files"`
	Bytes   int64      `json:"bytes"`
	TakenAt *time.Time `json:"taken_at,omitempty"` // a snapshot's date
	// What the edge scanner kept out of it.
	QuarantinedFiles int `json:"quarantined_files,omitempty"`
	RedactedSections int `json:"redacted_sections,omitempty"`
}

// NewCorpus chunks documents read elsewhere, in their order.
func NewCorpus(docs []Document) (*Corpus, error) {
	c := &Corpus{byAnchor: map[string]int{}, docs: map[string]bool{}}
	for _, d := range docs {
		if c.docs[d.Path] {
			return nil, fmt.Errorf("corpus: %s twice", d.Path)
		}
		c.add(d)
	}
	if len(c.Chunks) == 0 {
		return nil, ErrNoCorpus
	}
	return c, nil
}

func (c *Corpus) add(d Document) {
	c.docs[d.Path] = true
	c.Documents = append(c.Documents, d)
	for _, ch := range mdchunk.Split(d.Text) {
		anchor := mdchunk.Anchor(d.Path, ch)
		c.byAnchor[anchor] = len(c.Chunks)
		c.Chunks = append(c.Chunks, Chunk{
			Anchor: anchor, Doc: d.Path, Scope: d.Scope, Text: ch.Text,
			Tokens: EstimateTokens(ch.Text), hay: strings.ToLower(anchor + "\n" + ch.Text),
		})
	}
}

const maxDocBytes = 1 << 20

// EstimateTokens is mdchunk.EstimateTokens, the yardstick every leg shares.
func EstimateTokens(s string) int { return mdchunk.EstimateTokens(s) }

// LoadCorpus walks each root for *.md files, skipping dot folders,
// node_modules and files over 1 MiB, and splits them at ATX headings. With
// ErrNoCorpus the corpus still says which files were too large.
func LoadCorpus(roots []Root, open func(root string) (fs.FS, error)) (*Corpus, error) {
	c := &Corpus{byAnchor: map[string]int{}, docs: map[string]bool{}}
	for _, r := range roots {
		fsys, err := open(r.Root)
		if err != nil {
			return nil, fmt.Errorf("corpus %s: %w", r.Name, err)
		}
		paths := r.Paths
		if len(paths) == 0 {
			paths = []string{"."}
		}
		for _, p := range paths {
			if err := c.walk(fsys, r, p); err != nil {
				return nil, fmt.Errorf("corpus %s: %w", r.Name, err)
			}
		}
	}
	if len(c.Chunks) == 0 {
		return c, ErrNoCorpus
	}
	return c, nil
}

// SkipsDir: a folder no walk enters, in any root.
func SkipsDir(name string) bool { return strings.HasPrefix(name, ".") || name == "node_modules" }

func (c *Corpus) walk(fsys fs.FS, r Root, start string) error {
	// WalkDir follows a symlinked start entry, and the allowlist names it.
	if fi, err := fs.Lstat(fsys, start); err != nil {
		return err
	} else if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: is a symlink, not followed", start)
	}
	return fs.WalkDir(fsys, start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		skip := p != start && r.Skip != nil && r.Skip(name)
		if d.IsDir() {
			if p != start && (SkipsDir(name) || skip ||
				slices.Contains(r.SkipDirs, name) || slices.Contains(r.Exclude, p)) {
				return fs.SkipDir
			}
			return nil
		}
		if skip || slices.Contains(r.Exclude, p) {
			return nil
		}
		if !d.Type().IsRegular() || !strings.EqualFold(path.Ext(name), ".md") {
			return nil
		}
		doc := r.Name + "/" + p
		if c.docs[doc] {
			return nil // overlapping Paths
		}
		info, err := d.Info()
		switch {
		case err != nil:
			return nil
		case info.Size() > maxDocBytes:
			if !slices.Contains(c.TooLarge, doc) { // overlapping Paths
				c.TooLarge = append(c.TooLarge, doc)
			}
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		c.add(Document{Path: doc, Scope: r.Scope, Text: string(b), Written: info.ModTime().UTC().Truncate(time.Second)})
		return nil
	})
}

// Chunk returns the chunk an anchor names.
func (c *Corpus) Chunk(anchor string) (Chunk, bool) {
	i, ok := c.byAnchor[anchor]
	if !ok {
		return Chunk{}, false
	}
	return c.Chunks[i], true
}

// Resolves reports whether a label names a chunk (path#slug) or a document
// (path, no fragment).
func (c *Corpus) Resolves(label string) bool {
	if strings.Contains(label, "#") {
		_, ok := c.byAnchor[label]
		return ok
	}
	return c.docs[label]
}

// Docs is the sorted list of document paths.
func (c *Corpus) Docs() []string {
	out := make([]string, 0, len(c.docs))
	for d := range c.docs {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// Matches reports whether a returned anchor satisfies a label: the same
// chunk, or any chunk of the labelled document.
func Matches(anchor, label string) bool {
	if strings.Contains(label, "#") {
		return anchor == label
	}
	doc, _, _ := strings.Cut(anchor, "#")
	return doc == label
}

// IsMemoryID reports a memory store id (mem_<ULID>) rather than an anchor.
func IsMemoryID(label string) bool { return strings.HasPrefix(label, "mem_") }

var ErrNoCorpus = errors.New("corpus: no markdown files")
