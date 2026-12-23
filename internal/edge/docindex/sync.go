package docindex

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// DenyList is config.json's index.deny as Denied compares it. The code
// holds no name of its own.
func DenyList(names []string) []string {
	var out []string
	for _, e := range names {
		for _, k := range []string{Fold(e), asciiFold(e)} {
			if k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

var (
	notWord  = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	notASCII = regexp.MustCompile(`[^a-z0-9]+`)
)

// Fold is the form names are compared in: lower case, one dash for every run
// of anything else, so "Acme Lab", "acme_lab" and "[[Acme-Lab]]" are one
// name. NFC first: macOS may hand out a decomposed é.
func Fold(s string) string {
	return strings.Trim(notWord.ReplaceAllString(strings.ToLower(norm.NFC.String(s)), "-"), "-")
}

// asciiFold also turns an accented letter into a dash, as Claude Code does
// when it names a project folder.
func asciiFold(s string) string {
	return strings.Trim(notASCII.ReplaceAllString(Fold(s), "-"), "-")
}

// Denied reports whether a segment of p holds a listed name as a whole run
// of its words: "acme" is in "Acme-api" and "notes/old acme.md", not in
// "acmeist". deny comes from DenyList.
func Denied(p string, deny []string) bool {
	if len(deny) == 0 {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		full := Fold(seg)
		run := "-" + full + "-"
		if strings.EqualFold(filepath.Ext(seg), ".md") { // or a listed "md" is every note
			run = "-" + Fold(seg[:len(seg)-3]) + "-"
		}
		for _, e := range deny {
			if full == e || strings.Contains(run, "-"+e+"-") {
				return true
			}
		}
	}
	return false
}

// SyncRoot is one root to mirror; Alias only labels its line.
type SyncRoot struct {
	config.IndexRoot
	Alias string
	// Exclude and SkipDirs narrow the walk on the edge only (eval.Root):
	// an excluded path belongs to another root.
	Exclude, SkipDirs []string
	// Covered counts the Exclude paths a configured root indexes.
	Covered int
	// Err: discovery could not read what decides this root's files, so its
	// walk fails too.
	Err error
	// SupersededBy maps a path under Root to the doc that replaced it.
	SupersededBy map[string]string
	// StateNote is the path config.json names as the project's state note,
	// "" when it is not under this root.
	StateNote string
	// Off: discovered and not enabled, so only a dry run walks it.
	Off bool
	// AcceptDeletes: the operator says this root really lost most of its
	// files (--accept-deletes), for this run.
	AcceptDeletes bool
}

// Line is one root's plan (dry), or what the brain answered: a file it
// calls unchanged or refuses is no write, whatever the edge expected.
type Line struct {
	// State is the root's files that say where its project stands.
	State                                      []domain.StateNote
	Root, Scope, Class, Alias                  string
	Files, New, Changed, Deleted               int
	Unchanged, Refused                         int
	QuarantinedFiles, QuarantinedSections, Big int
	Errors                                     int
	// Suspicious sections hit the injection lint: indexed, and left out of
	// default results when the root quarantines.
	Suspicious int
	// MaskedSections kept their text but for the values a guess flagged.
	MaskedSections int
	// Covered files are left to the configured root that holds them.
	Covered int
	// Superseded files have a newer doc of the same name (SyncRoot).
	Superseded int
	// Guard: the walk failed, or saw under half of what the index holds, so
	// nothing was deleted. An unmounted folder must not empty the index.
	Guard bool
	Off   bool
	// WalkFailed: the folder was not read to its end, so the counts are of a
	// part of it.
	WalkFailed bool
	// NewPaths, ChangedDocs and DeletedPaths are the docs behind New, Changed
	// and Deleted, in a dry run only.
	NewPaths, DeletedPaths []string
	ChangedDocs            []api.DocRef // as they are on disk
}

func (l Line) String() string {
	s := fmt.Sprintf("root=%s scope=%s files=%d new=%d changed=%d deleted=%d quarantined=%d too_large=%d alias=%s",
		l.Root, l.Scope, l.Files, l.New, l.Changed, l.Deleted, l.QuarantinedFiles, l.Big, or(l.Alias, "-"))
	if l.Class != "" {
		s += " class=" + l.Class
	}
	if l.Covered > 0 {
		s += fmt.Sprintf(" covered=%d", l.Covered)
	}
	if l.Superseded > 0 {
		s += fmt.Sprintf(" superseded=%d", l.Superseded)
	}
	if l.Suspicious > 0 {
		s += fmt.Sprintf(" suspicious=%d", l.Suspicious)
	}
	s += maskedNote(l.MaskedSections)
	if l.Off {
		s += " enabled=no"
	}
	if l.Guard {
		s += " guard=kept"
	}
	return s
}

func maskedNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" masked_sections=%d", n)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Brain is the doc routes a sync needs.
type Brain interface {
	Upserter
	DocRoot(ctx context.Context, req api.DocRootRequest) (api.DocRootResponse, error)
}

// ErrGuard: a root was kept whole or a file was refused; the run is not clean.
var ErrGuard = errors.New("index: a root was guarded or a file refused")

// Sync mirrors each root: it sends the files whose hash or scope differs
// from what the brain holds, then removes the docs whose file is gone. A
// dry run asks the brain the same question and writes nothing. Every run names
// a file it quarantines whole; only a dry run names a section or a file that
// is too large, and it reads a root the brain does not know yet
// as empty.
func Sync(ctx context.Context, roots []SyncRoot, deny []string, b Brain, dry bool, w io.Writer) ([]Line, error) {
	var lines []Line
	bad := false
	for _, r := range roots {
		l := Line{Root: r.Name, Scope: r.Scope, Class: r.Class, Alias: r.Alias, Off: r.Off, Covered: r.Covered}
		if r.Off && !dry {
			continue
		}
		say := func(format string, args ...any) {
			fmt.Fprintln(w, Printable(r.Name, fmt.Sprintf(format, args...)))
		}
		left := slices.Concat(r.Exclude, gone(r)) // paths a clean walk will not see
		docs, big, err := read(r, deny)
		walked := err == nil
		if l.WalkFailed = !walked; !walked {
			say("walk failed: %s: %v", r.Name, err)
		}
		prev, err := b.DocRoot(ctx, api.DocRootRequest{Root: r.Name})
		if se, ok := errors.AsType[*brainclient.StatusError](err); ok && dry && se.Status == http.StatusForbidden {
			err = nil // a root the brain has not seen yet: everything is new
		}
		if err != nil {
			return lines, fmt.Errorf("root %s: %w", r.Name, err)
		}
		have := make(map[string]api.DocRef, len(prev.Docs))
		for _, d := range prev.Docs {
			have[d.Path] = d
		}
		kept := map[string]bool{}
		fate := "stays in results"
		if r.Quarantine {
			fate = "quarantined"
		}
		for _, p := range big { // on disk, and not read
			l.Files++
			l.Big++
			if dry {
				say("too large: %s", p)
			}
		}
		for _, d := range docs {
			if err := ctx.Err(); err != nil {
				return lines, err
			}
			l.Files++
			if by := r.SupersededBy[strings.TrimPrefix(d.Path, r.Name+"/")]; by != "" {
				l.Superseded++
				d.Text = mdchunk.AddMeta(d.Text, "superseded_by", by)
			}
			// As the brain will read it: JSON carries no invalid UTF-8, and the
			// hashes must agree.
			d.Text = strings.ToValidUTF8(d.Text, "\uFFFD")
			p := Prepare(d.Path, d.Text)
			if dry || p.Skip { // a file that is not indexed is never silent
				for _, f := range p.Findings {
					say("quarantined: %s (%s)", or(f.Anchor, f.Doc+", whole file"), f.Rule)
				}
			}
			if dry {
				for _, f := range p.Masked {
					say("masked: %s (%s)", f.Anchor, f.Rule)
				}
			}
			if p.Skip {
				l.QuarantinedFiles++
				continue
			}
			l.QuarantinedSections += len(p.Findings)
			l.MaskedSections += len(p.Masked)
			req := api.DocRequest{Path: d.Path, Scope: r.Scope, Body: p.Body}
			if TooLarge(req) {
				l.Big++
				if dry {
					say("too large: %s", d.Path)
				}
				continue
			}
			for _, a := range Suspicious(d.Path, p.Body) {
				l.Suspicious++
				if dry {
					say("suspicious: %s (%s)", a, fate)
				}
			}
			kept[d.Path] = true
			if how := StateHow(r.Scope, r.Class, d.Path == r.StateNote, p.Body); how != "" {
				if fi, err := os.Stat(filepath.Join(r.Root, filepath.FromSlash(strings.TrimPrefix(d.Path, r.Name+"/")))); err == nil {
					l.State = append(l.State, domain.StateNote{Path: d.Path, Written: fi.ModTime().UTC().Truncate(time.Second), How: how})
				}
			}
			h := domain.DocHash(p.Body, r.Quarantine)
			old, ok := have[d.Path]
			plan := domain.DocUnchanged
			switch {
			case !ok && len(mdchunk.Split(p.Body)) == 0: // empty: the brain lists no such doc
			case !ok:
				plan = domain.DocCreated
			case old.Hash != hex.EncodeToString(h[:]) || old.Scope != r.Scope:
				plan = domain.DocUpdated
			}
			if plan != domain.DocUnchanged && !dry {
				res, err := b.UpsertDoc(ctx, req)
				if err != nil {
					if se, ok := errors.AsType[*brainclient.StatusError](err); ok && se.Status/100 == 4 {
						l.Refused++
					} else {
						l.Errors++
					}
					say("error: %s: %v", r.Name, err)
					continue
				}
				plan = domain.DocStatus(res.Status)
			}
			switch plan {
			case domain.DocCreated:
				l.New++
				if dry {
					l.NewPaths = append(l.NewPaths, d.Path)
				}
			case domain.DocUpdated:
				l.Changed++
				if dry {
					l.ChangedDocs = append(l.ChangedDocs, api.DocRef{Path: d.Path, Scope: r.Scope, Hash: hex.EncodeToString(h[:])})
				}
			default:
				l.Unchanged++
			}
		}
		var remove []string
		// Moved to another root, deleted by name or denied since: no sign of
		// a lost folder.
		explained, allDenied := 0, Denied(r.Root, deny)
		for _, d := range prev.Docs {
			if !kept[d.Path] {
				remove = append(remove, d.Path)
				if rel := strings.TrimPrefix(d.Path, r.Name+"/"); allDenied || slices.Contains(left, rel) || Denied(rel, deny) {
					explained++
				}
			}
		}
		switch {
		case len(remove) == 0:
		case !walked: // it may have stopped anywhere
			l.Guard = true
		case 2*(l.Files+explained) < len(prev.Docs) && !r.AcceptDeletes:
			l.Guard = true
			say("kept: root=%s: %d files on disk, %d in the index; if they were deleted on purpose, run once with --accept-deletes %s",
				r.Name, l.Files, len(prev.Docs), r.Name)
		default:
			if dry {
				l.Deleted, l.DeletedPaths = len(remove), remove
				break
			}
			for part := range slices.Chunk(remove, api.MaxDocRemove) {
				res, err := b.DocRoot(ctx, api.DocRootRequest{Root: r.Name, Remove: part})
				if err != nil {
					return lines, fmt.Errorf("root %s: %w", r.Name, err)
				}
				l.Deleted += res.Removed
			}
		}
		bad = bad || l.Guard || !walked || l.Errors+l.Refused > 0
		lines = append(lines, l)
		if dry || l.Guard {
			say("%s", l)
		}
	}
	if bad {
		return lines, ErrGuard
	}
	return lines, nil
}

// Purge empties a root the brain no longer lists and returns how many docs
// it removed.
func Purge(ctx context.Context, b Brain, root string) (int, error) {
	for n := 0; ; {
		res, err := b.DocRoot(ctx, api.DocRootRequest{Root: root, Purge: true})
		n += res.Removed
		switch {
		case err != nil || len(res.Docs) == 0:
			return n, err
		case res.Removed == 0:
			return n, fmt.Errorf("purge: the brain removed nothing and still holds %d docs", len(res.Docs))
		}
	}
}

// TooLarge: the brain would refuse the request for its size.
func TooLarge(req api.DocRequest) bool {
	return len(req.Body) > api.MaxDocBody || !api.DocRequestFits(req)
}

// Suspicious names the sections the injection lint hits.
func Suspicious(path, body string) []string {
	meta, _ := mdchunk.SplitMeta(body)
	secs := mdchunk.Split(body)
	var out []string
	for i, hit := range mdchunk.Flagged(path, meta, secs, domain.InjectionLint) {
		if hit {
			out = append(out, mdchunk.Anchor(path, secs[i]))
		}
	}
	return out
}

// Total sums the lines of a run for its last line.
func Total(lines []Line) string {
	var t Line
	for _, l := range lines {
		t.Files += l.Files
		t.New += l.New
		t.Changed += l.Changed
		t.Deleted += l.Deleted
		t.Unchanged += l.Unchanged
		t.Refused += l.Refused
		t.QuarantinedFiles += l.QuarantinedFiles
		t.QuarantinedSections += l.QuarantinedSections
		t.Big += l.Big
		t.Errors += l.Errors
		t.Suspicious += l.Suspicious
		t.MaskedSections += l.MaskedSections
	}
	return fmt.Sprintf("roots=%d files=%d created=%d updated=%d deleted=%d unchanged=%d refused=%d quarantined_sections=%d quarantined_files=%d too_large=%d errors=%d suspicious=%d%s",
		len(lines), t.Files, t.New, t.Changed, t.Deleted, t.Unchanged, t.Refused, t.QuarantinedSections, t.QuarantinedFiles, t.Big, t.Errors, t.Suspicious, maskedNote(t.MaskedSections))
}

// StateHow says how a file of a root of this scope and class declares itself
// the project's state note, "" when it does not. Only the note config.json
// names may stand outside a memory folder.
func StateHow(scope, class string, named bool, body string) string {
	if !strings.HasPrefix(scope, "project:") {
		return ""
	}
	meta, rest := mdchunk.SplitMeta(body)
	switch {
	case named:
		return domain.StateNamed
	case class != domain.RootMemory || meta.Field("superseded_by") != "":
	case strings.EqualFold(meta.Field("state"), "current"):
		return domain.StateCurrent
	case domain.HasStateMarker(rest):
		return domain.StateMarker
	}
	return ""
}

// NameStateNotes gives each root the note config.json names under it and
// returns the projects whose note is under no root of theirs.
func NameStateNotes(roots []SyncRoot, state map[string]string) (lost []string) {
	for _, slug := range slices.Sorted(maps.Keys(state)) {
		name, _, _ := strings.Cut(state[slug], "/")
		i := slices.IndexFunc(roots, func(r SyncRoot) bool { return r.Name == name && r.Scope == "project:"+slug })
		if i < 0 {
			lost = append(lost, slug)
			continue
		}
		roots[i].StateNote = state[slug]
	}
	return lost
}
