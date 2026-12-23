// Package docindex is the edge side of the doc index: it walks the
// allowlisted roots, quarantines what the secret scanner flags, and sends
// each file to the brain's doc route. A re-run sends the same bodies, so the
// brain answers unchanged and writes no row.
package docindex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// Finding is one quarantined section, or the whole file when Anchor is "".
// It names the rule, never the value.
type Finding struct {
	Doc, Anchor, Rule string
}

// Prepared is what Prepare decided for one file.
type Prepared struct {
	Body     string    // what to send; the file as is when nothing is flagged
	Findings []Finding // quarantined sections
	Masked   []Finding // sections, or the frontmatter, that keep their text but for the values a guess flagged
	Skip     bool      // the whole file is quarantined: nothing is sent
}

// harvestedExport reports the memory export's file of a row a model wrote. As
// a doc it would be trusted and carry no word of where it is from.
func harvestedExport(meta mdchunk.Meta) bool {
	is := func(key string) bool { return strings.Trim(meta.Field(key), `"`) == domain.OriginHarvester }
	return meta.Field("body_sha256") != "" && (is("origin") || is("claimed_origin"))
}

// Prepare scans every piece of every section the brain will store (the same
// mdchunk cut). A value only a guess flags is masked and its section stays
// (scanner.MaskDoc), in the frontmatter too where that changes no field that is
// read (maskMeta). Any other flagged section keeps its heading line and loses
// its text to scanner.Quarantined, so every anchor survives and the secret
// never leaves the edge. A flagged path or heading, which an anchor or the
// title would carry, and any other flagged frontmatter quarantine the file.
func Prepare(path, body string) Prepared {
	if rule := scanner.ScanDoc(path); rule != "" {
		root, _, _ := strings.Cut(path, "/") // the path is the secret: name the root only
		return Prepared{Skip: true, Findings: []Finding{{Doc: root + " (path withheld)", Rule: rule}}}
	}
	meta, _ := mdchunk.SplitMeta(body)
	if harvestedExport(meta) {
		return Prepared{Skip: true, Findings: []Finding{{Doc: path, Rule: "harvested-memory"}}}
	}
	block, inMeta, rule := maskMeta(path, meta, body)
	if rule != "" {
		return Prepared{Skip: true, Findings: []Finding{{Doc: path, Rule: rule}}}
	}
	secs := mdchunk.Split(body)
	for _, s := range secs {
		if s.Heading {
			_, masked, rule := scanner.MaskDoc(s.Title) // reads it without its markup too, as the slug is
			if rule = cmp.Or(rule, strings.Join(masked, ", ")); rule != "" {
				return Prepared{Skip: true, Findings: []Finding{{Doc: path, Rule: rule}}}
			}
		}
	}
	want := anchors(path, body)
	out := redact(path, body, block, inMeta, secs, true)
	if !slices.Equal(want, anchors(path, out.Body)) { // a mask ate the mark of a code fence
		out = redact(path, body, block, inMeta, secs, false)
	}
	if !slices.Equal(want, anchors(path, out.Body)) {
		return Prepared{Skip: true, Findings: []Finding{{Doc: path, Rule: "redaction moved an anchor"}}}
	}
	return out
}

// metaHead is all of a frontmatter line but its value.
var metaHead = regexp.MustCompile(`^[ \t]*(?:-[ \t]+)*(?:[^\s:]+:(?:[ \t]+|$))?`)

// maskMeta is the frontmatter of a file without the values that only a guess
// flags. whole is the rule that withholds the file: a sure one, a guess in a
// file that names a credential, or a guess that a mask cannot take out
// without changing a key, a line or a field that is read.
func maskMeta(path string, meta mdchunk.Meta, body string) (block string, masked []string, whole string) {
	block, masked, whole = scanner.MaskDoc(meta.Block)
	if whole != "" || len(masked) == 0 {
		return block, nil, whole
	}
	after, rest := mdchunk.SplitMeta(block)
	same := rest == "" && !scanner.NamesCredential(path+"\n"+body)
	for _, k := range []string{"name", "type", "status", "superseded_by", "project"} {
		same = same && meta.Value(k) == after.Value(k) && meta.Field(k) == after.Field(k)
	}
	was, is := strings.Split(meta.Block, "\n"), strings.Split(block, "\n")
	same = same && slices.EqualFunc(was, is, func(a, b string) bool { return metaHead.FindString(a) == metaHead.FindString(b) })
	if !same {
		return "", nil, masked[0]
	}
	return block, masked, ""
}

// redact is body without what the scanner flags in its sections. mask false
// hides each flagged section whole, and so does the name of a credential over
// it: in the path, the frontmatter or a heading above.
func redact(path, body, meta string, inMeta []string, secs []mdchunk.Section, mask bool) Prepared {
	var out Prepared
	if len(inMeta) > 0 {
		out.Masked = []Finding{{Doc: path, Anchor: path + " (frontmatter)", Rule: strings.Join(inMeta, ", ")}}
	}
	seen := map[string]bool{} // each text once: a file has many sections under one heading
	named := func(s string) bool {
		if _, ok := seen[s]; !ok {
			seen[s] = scanner.NamesCredential(s)
		}
		return seen[s]
	}
	parts := make([]string, len(secs))
	for i, s := range secs {
		text, masked, rule := judge(s.Text)
		if rule == "" && len(masked) > 0 && (!mask || named(path+"\n"+meta) || slices.ContainsFunc(s.Path, named)) {
			rule = masked[0]
		}
		at := Finding{Doc: path, Anchor: mdchunk.Anchor(path, s)}
		switch {
		case rule != "":
			at.Rule = rule
			out.Findings = append(out.Findings, at)
			text = scanner.Quarantined
			if s.Heading {
				line, _, _ := strings.Cut(s.Text, "\n")
				text = line + "\n\n" + text
			}
		case len(masked) > 0:
			at.Rule = strings.Join(masked, ", ")
			out.Masked = append(out.Masked, at)
		}
		parts[i] = text
	}
	if len(out.Findings)+len(out.Masked) == 0 {
		out.Body = body
		return out
	}
	out.Body = meta + strings.Join(parts, "\n\n") + "\n"
	return out
}

// judge is scanner.MaskDoc for a section, with each piece the brain will cut
// from what is left scanned too: a long line cut between runes can split a
// token into parts that read otherwise.
func judge(text string) (out string, masked []string, whole string) {
	out, masked, whole = scanner.MaskDoc(text)
	if whole != "" {
		return "", nil, whole
	}
	for _, p := range mdchunk.Pieces(out) {
		if p == out { // scanned
			continue
		}
		if rule := scanner.ScanDoc(p); rule != "" {
			return "", nil, rule
		}
	}
	return out, masked, ""
}

// Printable is a line about root as a person may see it: a folder or file
// name can hold a control character or a secret, and the line a rule hits
// keeps only the root's name and the rule.
func Printable(root, line string) string {
	if rule := scanner.ScanDoc(line); rule != "" {
		if scanner.ScanDoc(root) != "" || root == "" {
			root = "-"
		}
		return fmt.Sprintf("withheld: root=%s (%s)", root, rule)
	}
	return strings.Map(func(r rune) rune {
		if scanner.Control(r) || scanner.Bidi(r) {
			return ' '
		}
		return r
	}, line)
}

func anchors(path, body string) []string {
	var out []string
	for _, s := range mdchunk.Split(body) {
		out = append(out, mdchunk.Anchor(path, s))
	}
	return out
}

// Upserter is the brain's doc route.
type Upserter interface {
	UpsertDoc(ctx context.Context, req api.DocRequest) (api.DocResponse, error)
}

// Stats sums one run; Errors are files the brain refused or could not take.
type Stats struct {
	Files, Created, Updated, Unchanged         int
	QuarantinedSections, QuarantinedFiles, Big int
	MaskedSections, Errors                     int
}

func (s Stats) String() string {
	return fmt.Sprintf("files=%d created=%d updated=%d unchanged=%d quarantined_sections=%d quarantined_files=%d too_large=%d errors=%d%s",
		s.Files, s.Created, s.Updated, s.Unchanged, s.QuarantinedSections, s.QuarantinedFiles, s.Big, s.Errors, maskedNote(s.MaskedSections))
}

// Corpus walks the roots with the eval corpus's rules (*.md, no dot folders
// or node_modules, no symlinks, at most 1 MiB), so the index and the eval
// see the same files. Each root is an os.Root: no path, symlink or ".."
// reaches a file outside it.
func Corpus(roots []config.IndexRoot) (*eval.Corpus, error) { return CorpusDeny(roots, nil) }

// CorpusDeny is Corpus under a denylist: a root or a path with a denied
// segment is not walked at all, and the walk skips every denied name.
func CorpusDeny(roots []config.IndexRoot, deny []string) (*eval.Corpus, error) {
	sr := make([]SyncRoot, len(roots))
	for i, r := range roots {
		sr[i] = SyncRoot{IndexRoot: r}
	}
	return corpus(sr, deny)
}

// gone lists the files r names (a paths entry ending in .md) that were
// deleted: the folder that held one is there and holds something else. An
// empty or missing folder may be a disk that is not mounted.
func gone(r SyncRoot) []string {
	var out []string
	for _, p := range r.Paths {
		file := filepath.Join(r.Root, p)
		if _, err := os.Lstat(file); !strings.EqualFold(filepath.Ext(p), ".md") || !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if es, err := os.ReadDir(filepath.Dir(file)); err == nil && len(es) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// Walk is what a run reads of r, without the brain; no file is no error,
// and neither is a file r names that was deleted.
func Walk(r SyncRoot, deny []string) ([]eval.Document, error) {
	docs, _, err := read(r, deny)
	return docs, err
}

// read is Walk plus the files over the walk's size cap.
func read(r SyncRoot, deny []string) (docs []eval.Document, tooLarge []string, _ error) {
	if r.Err != nil {
		return nil, nil, r.Err
	}
	if g := gone(r); len(g) > 0 {
		r.Paths = slices.DeleteFunc(slices.Clone(r.Paths), func(p string) bool { return slices.Contains(g, p) })
		if len(r.Paths) == 0 { // no paths would be the whole folder
			return nil, nil, nil
		}
	}
	c, err := corpus([]SyncRoot{r}, deny)
	if err != nil && !errors.Is(err, eval.ErrNoCorpus) {
		return nil, nil, err
	}
	return c.Documents, c.TooLarge, nil
}

func corpus(roots []SyncRoot, deny []string) (*eval.Corpus, error) {
	var er []eval.Root
	for _, r := range roots {
		if Denied(r.Root, deny) {
			continue
		}
		e := eval.Root{Name: r.Name, Root: r.Root, Scope: r.Scope, Skip: func(name string) bool { return Denied(name, deny) }, Exclude: r.Exclude, SkipDirs: r.SkipDirs}
		for _, p := range r.Paths {
			if !Denied(p, deny) {
				e.Paths = append(e.Paths, p)
			}
		}
		if len(r.Paths) > 0 && len(e.Paths) == 0 {
			continue
		}
		er = append(er, e)
	}
	return eval.LoadCorpus(er, func(root string) (fs.FS, error) {
		st, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("%s: not a folder", root)
		}
		rt, err := os.OpenRoot(root)
		if err != nil {
			return nil, err
		}
		return rt.FS(), nil
	})
}

// Run prepares and sends every document, one line per quarantine, refusal
// or skip on w. Each carries its root's scope from the edge config; the
// brain binds the doc to its own roots file and refuses a disagreement, so
// a root moved on one side only indexes nothing until both agree.
func Run(ctx context.Context, docs []eval.Document, up Upserter, w io.Writer) (Stats, error) {
	var st Stats
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		st.Files++
		p := Prepare(d.Path, d.Text)
		for _, f := range p.Findings {
			if f.Anchor == "" {
				fmt.Fprintf(w, "quarantined: %s (%s), whole file\n", f.Doc, f.Rule)
			} else {
				fmt.Fprintf(w, "quarantined: %s (%s)\n", f.Anchor, f.Rule)
			}
		}
		for _, f := range p.Masked {
			fmt.Fprintf(w, "masked: %s (%s)\n", f.Anchor, f.Rule)
		}
		if p.Skip {
			st.QuarantinedFiles++
			continue
		}
		st.QuarantinedSections += len(p.Findings)
		st.MaskedSections += len(p.Masked)
		req := api.DocRequest{Path: d.Path, Scope: d.Scope, Body: p.Body}
		if len(req.Body) > api.MaxDocBody || !api.DocRequestFits(req) {
			st.Big++
			fmt.Fprintf(w, "too large: %s\n", d.Path)
			continue
		}
		res, err := up.UpsertDoc(ctx, req)
		if err != nil {
			st.Errors++
			fmt.Fprintf(w, "error: %s: %v\n", d.Path, err)
			continue
		}
		switch res.Status {
		case "created":
			st.Created++
		case "updated":
			st.Updated++
		default:
			st.Unchanged++
		}
	}
	return st, nil
}
