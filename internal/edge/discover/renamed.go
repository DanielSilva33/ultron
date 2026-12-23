package discover

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
	"github.com/DanielSilva33/ultron/internal/service/docs"
)

// supersede handles a project that was renamed: its old memory folder
// reaches the project through an alias, and a note there gives way to the
// current folder's note of the same frontmatter name. A note only the old
// folder has stays as it is. The current note counts only when a run
// indexes it, under its own root or a configured one of the same scope, and
// a default search returns it, so no note is hidden behind one nobody finds.
func (f *finder) supersede(out []docindex.SyncRoot, o *owned) {
	on, old := map[string]bool{}, map[string]bool{}
	for _, r := range out {
		on[r.Root] = !r.Off
		if r.Class == domain.RootMemory && f.renamed(r.Alias) {
			old[r.Scope] = true
		}
	}
	newer := map[string]string{} // scope and name → doc path
	for _, r := range f.out {
		if r.Class != domain.RootMemory || f.renamed(r.Alias) || !old[r.Scope] || !on[r.Root] && len(o.starts) == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(r.Root)
		if err != nil {
			continue
		}
		f.named(r, func(rel, key, text string) {
			doc, by := o.doc(filepath.Join(real, rel))
			if doc == "" && on[r.Root] {
				doc, by = r.Name+"/"+rel, r.IndexRoot
				by.Quarantine = true
			}
			if doc != "" && by.Scope == r.Scope && newer[key] == "" && served(doc, by, text) {
				newer[key] = doc
			}
		})
	}
	for i := range out {
		r := &out[i]
		if r.Class != domain.RootMemory || !f.renamed(r.Alias) {
			continue
		}
		f.named(*r, func(rel, key, _ string) {
			if by := newer[key]; by != "" {
				if r.SupersededBy == nil {
					r.SupersededBy = map[string]string{}
				}
				r.SupersededBy[rel] = by
			}
		})
	}
}

// served: a default search can return every section of the note, as the edge
// prepares it and the brain builds it.
func served(doc string, by config.IndexRoot, text string) bool {
	p := docindex.Prepare(doc, text)
	req := api.DocRequest{Path: doc, Scope: by.Scope, Body: p.Body}
	if p.Skip || docindex.TooLarge(req) || by.Quarantine && len(docindex.Suspicious(doc, p.Body)) > 0 {
		return false
	}
	d, err := docs.Build(req)
	return err == nil && len(d.Chunks) > 0 && !slices.ContainsFunc(d.Chunks, func(c domain.DocChunk) bool {
		return c.Status != "" && c.Status != domain.DocActive
	})
}

// renamed: folder is an alias in config.json, not just a name that had to
// be cleaned to make a slug.
func (f *finder) renamed(folder string) bool {
	for a := range f.in.Policy.Aliases {
		if folder != "" && strings.EqualFold(a, folder) {
			return true
		}
	}
	return false
}

// named calls fn for each note of r with a frontmatter name. A root it
// cannot walk has none: the run reports it.
func (f *finder) named(r docindex.SyncRoot, fn func(rel, key, text string)) {
	notes, err := walk(r, f.deny)
	if err != nil {
		return
	}
	for _, d := range notes {
		meta, _ := mdchunk.SplitMeta(d.Text)
		if name := strings.ToLower(strings.TrimSpace(meta.Name)); name != "" {
			fn(strings.TrimPrefix(d.Path, r.Name+"/"), r.Scope+"\x00"+name, d.Text)
		}
	}
}
