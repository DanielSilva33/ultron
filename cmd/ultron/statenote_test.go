package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// An index run writes down which note says where a project stands, with the
// day of the file; doctor --index names the notes that claim it equally.
func TestIndexFindsTheStateNote(t *testing.T) {
	const mem = `{"name":"mem-demo","root":"DIR/mem","scope":"project:demo-app","class":"memory"}`
	const doc = `{"name":"docs-demo","root":"DIR/docs","scope":"project:demo-app"}`
	b := newMirrorBench(t, `{"roots":[`+mem+`,`+doc+`]}`)
	day := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	put := func(rel, text string, at time.Time) {
		p := filepath.Join(b.dir, rel)
		b.put(p, text)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	put("mem/marked.md", "# Handoff\n\nthe demo is up\n", day)
	put("mem/other.md", "# Lessons\n\nnothing of now\n", day)
	put("docs/plan.md", "# Status\n\na document of the repository\n", day)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == api.DocRootPath {
			_, _ = w.Write([]byte(`{"docs":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"created","chunks":1}`))
	}))
	t.Cleanup(srv.Close)
	notes := func(args ...string) map[string][]domain.StateNote {
		t.Helper()
		if err := indexCmd(append(args, "--brain", srv.URL)); err != nil {
			t.Fatal(err)
		}
		n, err := config.ReadStateNotes(config.StateNotesPath(config.IndexRootsPath(b.home)))
		if err != nil {
			t.Fatal(err)
		}
		return n.Roots
	}
	marked := domain.StateNote{Path: "mem-demo/marked.md", Written: day, How: domain.StateMarker}
	if got := notes(); len(got) != 1 || len(got["mem-demo"]) != 1 || got["mem-demo"][0] != marked {
		t.Errorf("a marker counts in a memory folder only: %+v", got)
	}

	put("mem/now.md", "---\nmetadata:\n  state: current\n---\nin the air\n", day)
	put("mem/later.md", "---\nstate: current\n---\nlanded\n", day.AddDate(0, 0, 1))
	put("mem/gone.md", "---\nstate: current\nsuperseded_by: now.md\n---\nold\n", day.AddDate(0, 0, 5))
	if got := notes(); len(got["mem-demo"]) != 3 {
		t.Errorf("notes %+v, want the marked one and the two current", got)
	}
	// Another root's run leaves these as they are.
	if got := notes("--root", "docs-demo"); len(got["mem-demo"]) != 3 {
		t.Errorf("a run of another root lost them: %+v", got)
	}
	b.check("two", "state notes: project:demo-app has 2, a search shows the first: mem-demo/later.md (2026-01-03), mem-demo/now.md (2026-01-02)\n", "")

	b.config(`{"state":{"demo-app":"docs-demo/plan.md"},"roots":[` + mem + `,` + doc + `]}`)
	if got := notes(); len(got["docs-demo"]) != 1 || got["docs-demo"][0].How != domain.StateNamed {
		t.Errorf("the note config.json names: %+v", got)
	}
	b.config(`{"state":{"demo-app":"nowhere/plan.md"},"roots":[` + mem + `,` + doc + `]}`)
	b.check("lost", "state note: project=demo-app: "+stateNoteLost, twice) // the bench's brain holds no doc
}
