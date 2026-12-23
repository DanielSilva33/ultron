package discover

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// owned answers which files the configured roots index: one file must not
// give two docs. It compares folders by identity (dev and inode), so
// neither letter case nor a macOS firmlink hides an overlap.
type owned struct {
	starts []start
	deny   []string
	stats  map[string]os.FileInfo
}

// start is a folder or file a configured root's walk starts at.
type start struct {
	config.IndexRoot
	path string // under it
	fi   os.FileInfo
}

func newOwned(roots []config.IndexRoot, deny []string) *owned {
	o := &owned{deny: deny, stats: map[string]os.FileInfo{}}
	for _, r := range roots {
		paths := r.Paths
		if len(paths) == 0 {
			paths = []string{"."}
		}
		for _, p := range paths {
			if docindex.Denied(r.Root, deny) || docindex.Denied(p, deny) {
				continue
			}
			// A start that is missing or a symlink is not walked.
			if fi, err := os.Lstat(filepath.Join(r.Root, p)); p != "." && (err != nil || fi.Mode()&os.ModeSymlink != 0) {
				continue
			}
			if fi, err := os.Stat(filepath.Join(r.Root, p)); err == nil {
				o.starts = append(o.starts, start{r, p, fi})
			}
		}
	}
	return o
}

func (o *owned) stat(p string) os.FileInfo {
	fi, ok := o.stats[p]
	if !ok {
		fi, _ = os.Stat(p)
		o.stats[p] = fi
	}
	return fi
}

// doc is the doc path a configured root gives file, and that root; "" when
// none reads it. It climbs from the file to a start, and stops at a folder
// no walk enters. file has no symlink in it.
func (o *owned) doc(file string) (doc string, by config.IndexRoot) {
	rel := ""
	for p := file; ; p = filepath.Dir(p) {
		if fi := o.stat(p); fi != nil {
			for _, s := range o.starts {
				if os.SameFile(fi, s.fi) {
					return path.Join(s.Name, s.path, rel), s.IndexRoot
				}
			}
		}
		name := filepath.Base(p)
		if p == filepath.Dir(p) || p != file && (eval.SkipsDir(name) || docindex.Denied(name, o.deny)) {
			return "", config.IndexRoot{}
		}
		rel = path.Join(name, rel)
	}
}

// leaveOwned takes the files a configured root indexes out of r and counts
// them; false when that is all of r's files. A root it cannot walk stays:
// the run reports it.
func (f *finder) leaveOwned(r *docindex.SyncRoot, o *owned) bool {
	if len(o.starts) == 0 {
		return true
	}
	docs, err := walk(*r, f.deny)
	real, err2 := filepath.EvalSymlinks(r.Root)
	if err != nil || err2 != nil {
		return true
	}
	r.Exclude = slices.Clone(r.Exclude)
	for _, d := range docs {
		rel := d.Path[len(r.Name)+1:]
		if doc, _ := o.doc(filepath.Join(real, rel)); doc != "" {
			r.Exclude = append(r.Exclude, rel)
			r.Covered++
		}
	}
	if r.Covered == 0 || r.Covered < len(docs) {
		return true
	}
	f.notes = append(f.notes, fmt.Sprintf("skipped: %s (a configured root has its %d files)", r.Name, r.Covered))
	return false
}
