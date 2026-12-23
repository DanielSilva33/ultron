package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// mirrorBench is a home with one root "notes" and a brain that holds what
// held says of each root.
type mirrorBench struct {
	t              *testing.T
	home, url, dir string
	held           map[string][]string // each as its file is now
	old            map[string]bool     // held under the text of before
	now            time.Time
}

func newMirrorBench(t *testing.T, index string) *mirrorBench {
	b := &mirrorBench{t: t, home: indexHome(t), dir: t.TempDir(), held: map[string][]string{}, old: map[string]bool{}, now: time.Now()}
	writeTokens(t, b.home)
	b.put(filepath.Join(b.home, "tokens", "edge"), "ult_edge_test")
	b.config(index)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.DocRootPath {
			t.Errorf("%s %s: the check writes", r.Method, r.URL.Path)
		}
		var req api.DocRootRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Remove) > 0 || req.Purge {
			t.Errorf("request %+v, %v: want a list", req, err)
		}
		res := api.DocRootResponse{Docs: []api.DocRef{}}
		for _, p := range b.held[req.Root] {
			res.Docs = append(res.Docs, b.doc(req.Root, p))
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

func (b *mirrorBench) put(path, text string) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// doc is what the brain holds of a file: of the root "notes", or of the
// discovered one of a repo.
func (b *mirrorBench) doc(root, name string) api.DocRef {
	d := api.DocRef{Path: root + "/" + name, Scope: "global", Hash: "00"}
	dir := filepath.Join(b.dir, "notes")
	slug, repo := strings.CutPrefix(root, "docs-")
	if repo {
		d.Scope, dir = "project:"+slug, filepath.Join(b.dir, "code", slug)
	}
	if text, err := os.ReadFile(filepath.Join(dir, name)); err == nil && !b.old[name] {
		h := domain.DocHash(docindex.Prepare(d.Path, string(text)).Body, repo)
		d.Hash = hex.EncodeToString(h[:])
	}
	return d
}

// config writes the index block; DIR is the bench's folder.
func (b *mirrorBench) config(index string) {
	b.put(filepath.Join(b.home, "config.json"), `{"version":1,"roots":["`+b.dir+`/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":`+strings.ReplaceAll(index, "DIR", b.dir)+`}`)
}

// note writes a file of the root "notes" that is older than any index run.
func (b *mirrorBench) note(name string) {
	b.t.Helper()
	p := filepath.Join(b.dir, "notes", name)
	b.put(p, "# "+name+"\n\nbody\n")
	if err := os.Chtimes(p, b.now, b.now.Add(-time.Hour)); err != nil {
		b.t.Fatal(err)
	}
}

// ran records an index run that began now and finished the roots.
func (b *mirrorBench) ran(roots ...string) {
	b.t.Helper()
	b.now = b.now.Add(time.Minute)
	var listed []config.IndexRoot
	for _, r := range roots {
		listed = append(listed, config.IndexRoot{Name: r})
	}
	if err := config.WriteQuarantines(config.QuarantinesPath(b.home), b.now, b.now, nil, roots, 0, listed); err != nil {
		b.t.Fatal(err)
	}
	b.now = b.now.Add(time.Minute)
}

func (b *mirrorBench) check(step, want, fail string) {
	b.t.Helper()
	var out bytes.Buffer
	err := mirrorCheck(context.Background(), b.home, b.url, func() time.Time { return b.now }, &out)
	if (err != nil) != (fail != "") || err != nil && !strings.Contains(err.Error(), fail) {
		b.t.Errorf("%s: error %v, want %q", step, err, fail)
	}
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "private-name") {
		b.t.Errorf("%s printed\n%s\nwant %q", step, out.String(), want)
	}
}

const (
	notesRoot = `{"roots":[{"name":"notes","root":"DIR/notes","scope":"global"}]}`
	twice     = "a gap in 2 checks in a row: "
)

// A root that gets new files between index runs is healthy, whenever the
// checks and the runs fall.
func TestDoctorIndexActiveRootIsOK(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	b.note("a.md")
	b.held["notes"] = []string{"a.md"}
	b.check("mirrored", "root=notes files=1 not_indexed=0 outdated=0 without_file=0 left_out=0 ok\n", "")
	b.note("private-name.md")
	b.check("a new file", "files=2 not_indexed=1 outdated=0 without_file=0 left_out=0 ok, 1 waiting for the next index run", "")
	b.check("again before the run", "ok, 1 waiting", "")
	b.held["notes"] = []string{"a.md", "private-name.md"}
	b.ran("notes")
	b.note("c.md")
	b.check("another new file after the run", "not_indexed=1 outdated=0 without_file=0 left_out=0 ok, 1 waiting", "")
	b.ran("other")
	b.check("a run of another root", "ok, 1 waiting", "")
	b.held["notes"] = []string{"a.md", "private-name.md", "c.md"}
	b.ran("notes")
	b.note("c.md") // the same name comes and goes
	if err := os.Remove(filepath.Join(b.dir, "notes", "c.md")); err != nil {
		t.Fatal(err)
	}
	b.check("indexed, then deleted", "files=2 not_indexed=0 outdated=0 without_file=1 left_out=0 ok, 1 waiting", "")
	b.held["notes"] = []string{"a.md", "private-name.md"}
	b.ran("notes")
	b.put(filepath.Join(b.dir, "notes", "d.md"), "# D\n\nbody\n")
	b.check("seen once", "ok, 1 waiting", "")
	b.ran("notes")
	if err := os.Chtimes(filepath.Join(b.dir, "notes", "d.md"), b.now, b.now); err != nil {
		t.Fatal(err)
	}
	b.check("written again since the run", "ok, 1 waiting", "")
}

func TestDoctorIndexFailsOnAFileARunPassedOver(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	for _, n := range []string{"a.md", "b.md", "private-name.md"} {
		b.note(n)
	}
	b.held["notes"] = []string{"a.md", "b.md"}
	b.check("first seen", "ok, 1 waiting", "")
	b.ran("notes")
	b.note("e.md")
	b.check("passed over", "not_indexed=2 outdated=0 without_file=0 left_out=0 gap (run 2): an index run left 1 file behind", twice+"notes")
	b.check("still there", "gap (run 3)", twice+"notes")
	b.held["notes"] = []string{"a.md", "b.md", "private-name.md", "e.md", "private-name-gone.md"}
	b.check("a doc without a file", "outdated=0 without_file=1 left_out=0 ok, 1 waiting", "")
	b.ran("notes")
	b.check("kept by the run", "gap (run 2): an index run left 1 file behind", twice+"notes")
	b.held["notes"] = []string{"a.md", "b.md", "private-name.md"}
	b.check("no run yet", "ok, 1 waiting", "")
	b.now = b.now.Add(mirrorStale + time.Minute)
	b.check("late once", "gap (run 1): no index run came for 1 file in 48 hours", "")
	b.check("the schedule is dead", "gap (run 2): no index run came for 1 file in 48 hours", twice+"notes")
}

// A changed file waits like a new one: an edit after each run is healthy, and
// one the brain keeps refusing is not.
func TestDoctorIndexJudgesAChangedFile(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	b.note("private-name.md")
	b.note("b.md")
	b.held["notes"] = []string{"private-name.md", "b.md"}
	b.old["private-name.md"] = true
	b.check("changed", "files=2 not_indexed=0 outdated=1 without_file=0 left_out=0 ok, 1 waiting", "")
	b.ran("notes")
	b.note("private-name.md")
	if err := os.Chtimes(filepath.Join(b.dir, "notes", "private-name.md"), b.now, b.now); err != nil {
		t.Fatal(err)
	}
	b.check("indexed and changed again", "outdated=1 without_file=0 left_out=0 ok, 1 waiting", "")
	b.ran("notes")
	b.check("refused", "gap (run 2): an index run left 1 file behind", twice+"notes")
	b.old["private-name.md"] = false
	b.check("taken", "outdated=0 without_file=0 left_out=0 ok\n", "")
	b.old["b.md"] = true
	b.check("another", "ok, 1 waiting", "")
	b.now = b.now.Add(mirrorStale + time.Minute)
	b.check("late once", "gap (run 1): no index run came for 1 file", "")
	b.check("late", "gap (run 2): no index run came for 1 file", twice+"notes")
}

// A copy or a sync can keep the old time of a file, so its text says that the
// run had another one. An edit does not restart the wait for a run.
func TestDoctorIndexKnowsAChangedFileByItsText(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	edit := func(text string) {
		p := filepath.Join(b.dir, "notes", "private-name.md")
		b.put(p, "# A\n\n"+text+"\n")
		if err := os.Chtimes(p, b.now, b.now.Add(-100*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	b.held["notes"], b.old["private-name.md"] = []string{"private-name.md"}, true
	edit("one")
	b.check("changed", "outdated=1 without_file=0 left_out=0 ok, 1 waiting", "")
	b.ran("notes")
	edit("two")
	b.check("indexed, then replaced", "outdated=1 without_file=0 left_out=0 ok, 1 waiting", "")
	b.ran("notes")
	b.check("refused", "gap (run 2): an index run left 1 file behind", twice+"notes")
	b.ran("notes")
	edit("three")
	b.check("replaced again", "ok, 1 waiting", "")
	for i, want := range []string{"ok, 1 waiting", "gap (run 1): no index run came for 1 file"} {
		b.now = b.now.Add(mirrorStale/2 + time.Minute)
		edit(fmt.Sprint("day ", i))
		b.check("edited each day and no run", want, "")
	}
}

// A walk that failed keeps what it did not reach, and a file it did reach
// under one text only.
func TestMirrorWaitKeepsOneTextOfAFile(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var last mirrorState
	for i, text := range []string{"one", "two"} {
		next := mirrorState{Waiting: map[string]map[string]time.Time{}}
		l := docindex.Line{Root: "notes", WalkFailed: i > 0, ChangedDocs: []api.DocRef{{Path: "notes/a.md", Hash: text}}}
		if i == 0 {
			l.NewPaths = []string{"notes/b.md"}
		}
		next.wait(l, last, t.TempDir(), time.Time{}, at.Add(time.Duration(i)*time.Hour))
		last = next
	}
	if w := last.Waiting["notes"]; len(w) != 2 || !w[waitKey("+notes/b.md")].Equal(at) || !w[waitKey("~notes/a.md")+"-"+waitKey("two")].Equal(at) {
		t.Errorf("waiting %v, want b.md and the second text of a.md, both since %v", w, at)
	}
}

// A machine that was off over the weekend is late at its first check and
// healthy again after the first index run.
func TestDoctorIndexAfterAWeekendOff(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	b.note("a.md")
	b.check("Friday", "ok, 1 waiting", "")
	b.now = b.now.Add(63 * time.Hour)
	b.check("Monday", "gap (run 1): no index run came", "")
	b.held["notes"] = []string{"a.md"}
	b.ran("notes")
	b.check("after the run", "left_out=0 ok\n", "")
	b.note("b.md")
	b.check("Friday again", "ok, 1 waiting", "")
	b.now = b.now.Add(63 * time.Hour)
	b.check("Monday again", "gap (run 1): no index run came", "")
}

// What stops a root as a whole is a gap at once and fails when it stands.
func TestDoctorIndexRootGaps(t *testing.T) {
	three := []string{"a.md", "b.md", "c.md"}
	for name, c := range map[string]struct {
		index string
		set   func(b *mirrorBench)
		want  string
		fail  string
	}{
		"nothing indexed and no folder": {`{"roots":[{"name":"notes","root":"DIR/mistyped","scope":"global"}]}`, func(*mirrorBench) {},
			"files=0 not_indexed=0 outdated=0 without_file=0 left_out=0 gap (run %d): the folder cannot be read", "notes"},
		"folder gone": {`{"roots":[{"name":"notes","root":"DIR/mistyped","scope":"global"}]}`, func(b *mirrorBench) { b.held["notes"] = three },
			"gap (run %d): the folder cannot be read", "notes"},
		"most files lost": {notesRoot, func(b *mirrorBench) { b.note("a.md"); b.held["notes"] = three },
			"files=1 not_indexed=0 outdated=0 without_file=0 left_out=0 gap (run %d): the folder lost most of its files", "notes"},
		"enabled, not found": {`{"roots":[{"name":"notes","root":"DIR/notes","scope":"global"}],"deny":[],"discover":{"repos":true,"enable":["docs-gone"]}}`,
			func(b *mirrorBench) { b.note("a.md"); b.held["notes"] = three[:1] },
			"root=docs-gone gap (run %d): enabled and not found", "docs-gone"},
		"name taken": {`{"roots":[{"name":"docs-shop","root":"DIR/notes","scope":"global"}],"deny":[],"discover":{"repos":true,"enable":["*"]}}`,
			func(b *mirrorBench) {
				b.note("a.md")
				b.held["docs-shop"] = three[:1]
				b.put(filepath.Join(b.dir, "code", "shop", ".git", "HEAD"), "x")
				b.put(filepath.Join(b.dir, "code", "shop", "a.md"), "# A\n\nbody\n")
			},
			"root=docs-shop (second folder) gap (run %d): its name is taken", "docs-shop (second folder)"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newMirrorBench(t, c.index)
			b.put(filepath.Join(b.dir, "code", "keep"), "")
			c.set(b)
			b.check("first", fmt.Sprintf(c.want, 1), "")
			b.check("second", fmt.Sprintf(c.want, 2), twice+c.fail)
		})
	}
}

func TestDoctorIndexCountsWhatIsLeftOut(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	b.note("a.md")
	b.put(filepath.Join(b.dir, "notes", "big.md"), "# Big\n\n"+strings.Repeat("word ", api.MaxDocBody/4))
	b.held["notes"] = []string{"a.md"}
	b.check("too large", "files=1 not_indexed=0 outdated=0 without_file=0 left_out=1 ok\n", "")
	b.ran("notes")
	b.check("after a run", "left_out=1 ok\n", "")
}

// "*" names no root, so only the roots of the last check tell that one is
// gone. It ends after a week, or as soon as index.deny holds the name.
func TestDoctorIndexSeesAVanishedFolder(t *testing.T) {
	const index = `{"roots":[],"deny":[%s],"discover":{"repos":true,"enable":["*"]}}`
	b := newMirrorBench(t, fmt.Sprintf(index, ""))
	for _, n := range []string{"shop", "blog"} {
		b.put(filepath.Join(b.dir, "code", n, ".git", "HEAD"), "x")
		b.put(filepath.Join(b.dir, "code", n, "a.md"), "# A\n\nbody\n")
		b.held["docs-"+n] = []string{"a.md"}
	}
	b.check("both", "root=docs-shop files=1", "")
	if err := os.RemoveAll(filepath.Join(b.dir, "code", "shop")); err != nil {
		t.Fatal(err)
	}
	b.check("gone", "root=docs-shop gap (run 1): it was here before and is gone", "")
	b.check("still gone", "root=docs-shop gap (run 2)", twice+"claude-shop, docs-shop")
	if m, err := readMirror(b.home); err != nil || m.Roots != 4 {
		t.Errorf("%d roots, %v, want the gone ones counted", m.Roots, err)
	}
	b.now = b.now.Add(goneFor - time.Hour)
	b.check("within the week", "root=docs-shop gap (run 3)", twice+"claude-shop, docs-shop")
	b.config(fmt.Sprintf(index, `"shop"`))
	b.check("denied", "root=docs-blog files=1 not_indexed=0 outdated=0 without_file=0 left_out=0 ok\n", "")
	b.config(fmt.Sprintf(index, ""))
	b.check("forgotten once denied", "root=docs-blog", "")

	b.put(filepath.Join(b.dir, "code", "shop", ".git", "HEAD"), "x")
	b.held["docs-shop"] = nil
	b.check("back", "root=docs-shop files=0", "")
	if err := os.RemoveAll(filepath.Join(b.dir, "code", "shop")); err != nil {
		t.Fatal(err)
	}
	b.check("gone again", "root=docs-shop gap (run 1)", "")
	b.now = b.now.Add(goneFor + time.Hour)
	b.check("a week later", "root=docs-blog", "")
	if m, err := readMirror(b.home); err != nil || m.Roots != 2 || len(m.Gaps)+len(m.Gone) != 0 {
		t.Errorf("%+v, %v, want no gap after a week", m, err)
	}
}

// A vault root stands on the project line of its notes, so it can end while
// the vault is there; only a vault that is gone is a gap.
func TestDoctorIndexARetaggedNoteIsNoGap(t *testing.T) {
	b := newMirrorBench(t, `{"roots":[],"deny":[],"discover":{"vault":"DIR/vault","repos":true,"enable":["*"]}}`)
	for _, n := range []string{"shop", "blog"} {
		b.put(filepath.Join(b.dir, "code", n, ".git", "HEAD"), "x")
	}
	b.put(filepath.Join(b.dir, "disk", "keep"), "")
	if err := os.Symlink(filepath.Join(b.dir, "disk"), filepath.Join(b.dir, "vault")); err != nil { // as a vault may be
		t.Fatal(err)
	}
	note, tagged := filepath.Join(b.dir, "vault", "30-Notes", "private-name.md"), "---\nproject: %s\n---\n# A\n\nbody\n"
	b.put(note, fmt.Sprintf(tagged, "shop"))
	b.check("tagged", "root=vault-shop files=1", "")
	b.put(note, fmt.Sprintf(tagged, "blog"))
	for _, step := range []string{"retagged", "retagged, again"} {
		b.check(step, "root=vault-blog files=1", "")
		if m, err := readMirror(b.home); err != nil || len(m.Gone)+len(m.Gaps) != 0 {
			t.Errorf("%s: gone %v, gaps %v, %v, want none", step, m.Gone, m.Gaps, err)
		}
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	b.check("deleted", "", "")
	if m, err := readMirror(b.home); err != nil || len(m.Gone)+len(m.Gaps) != 0 {
		t.Errorf("deleted: gone %v, gaps %v, %v, want none", m.Gone, m.Gaps, err)
	}
}

// A project's folder in the vault can move while the vault stands, and then
// its root is gone. A loose note that goes takes no folder with it.
func TestDoctorIndexSeesAVaultFolderMove(t *testing.T) {
	b := newMirrorBench(t, `{"roots":[],"deny":[],"discover":{"vault":"DIR/vault","enable":["*"]}}`)
	b.put(filepath.Join(b.dir, "code", "keep"), "")
	vault := filepath.Join(b.dir, "vault")
	for _, n := range []string{"10-Projects/shop/a.md", "10-Projects/loose.md", "50-Sessions/blog/a.md", "50-Sessions/loose.md"} {
		b.put(filepath.Join(vault, n), "# A\n\nbody\n")
	}
	for _, r := range []string{"vault", "vault-sessions", "vault-shop", "vault-sessions-blog"} {
		b.check("all there", "root="+r+" files=1", "")
	}
	for _, n := range []string{"10-Projects/loose.md", "50-Sessions/loose.md"} {
		if err := os.Remove(filepath.Join(vault, n)); err != nil {
			t.Fatal(err)
		}
	}
	b.check("loose notes deleted", "root=vault-shop files=1", "")
	if m, err := readMirror(b.home); err != nil || m.Roots != 2 || len(m.Gone)+len(m.Gaps) != 0 {
		t.Errorf("loose notes deleted: %+v, %v, want 2 roots and no gap", m, err)
	}
	for _, n := range []string{"10-Projects/shop", "50-Sessions/blog"} {
		if err := os.Rename(filepath.Join(vault, n), filepath.Join(b.dir, filepath.Base(n))); err != nil {
			t.Fatal(err)
		}
	}
	b.check("moved", "root=vault-shop gap (run 1): it was here before and is gone", "")
	b.check("still away", "root=vault-sessions-blog gap (run 2)", twice+"vault-sessions-blog, vault-shop")
	if err := os.Rename(filepath.Join(b.dir, "shop"), filepath.Join(vault, "10-Projects", "shop")); err != nil {
		t.Fatal(err)
	}
	b.check("one is back", "root=vault-shop files=1", twice+"vault-sessions-blog")
}

// The run itself says which roots it finished: one it could not read or send
// keeps the time of the run before.
func TestIndexRunRecordsTheRootsItFinished(t *testing.T) {
	b := newMirrorBench(t, `{"roots":[{"name":"notes","root":"DIR/notes","scope":"global"},{"name":"down","root":"DIR/down","scope":"global"},{"name":"away","root":"DIR/away","scope":"global"}]}`)
	b.note("a.md")
	b.put(filepath.Join(b.dir, "down", "a.md"), "# A\n\nbody\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == api.DocRootPath:
			_, _ = w.Write([]byte(`{"docs":[]}`))
		case strings.Contains(string(body), "down/"):
			w.WriteHeader(http.StatusBadGateway)
		default:
			_, _ = w.Write([]byte(`{"status":"created","chunks":1}`))
		}
	}))
	t.Cleanup(srv.Close)
	before := time.Now()
	if err := indexCmd([]string{"--brain", srv.URL}); err == nil {
		t.Error("a run that sent nothing of one root is clean")
	}
	q, err := config.ReadQuarantines(config.QuarantinesPath(b.home))
	if err != nil || len(q.Runs) != 1 || q.Runs["notes"].Before(before) || !q.Runs["notes"].Before(time.Now()) {
		t.Errorf("runs %v, %v, want notes alone", q.Runs, err)
	}
	first, listed := q.Runs["notes"], []config.IndexRoot{{Name: "notes"}, {Name: "away"}}
	if err := config.WriteQuarantines(config.QuarantinesPath(b.home), b.now, b.now, nil, []string{"away"}, 0, listed); err != nil {
		t.Fatal(err)
	}
	if q, err = config.ReadQuarantines(config.QuarantinesPath(b.home)); err != nil || !q.Runs["notes"].Equal(first) || !q.Runs["away"].Equal(b.now) {
		t.Errorf("runs %v, %v, want each root's own", q.Runs, err)
	}
}

// --index and --probe go the way of every other check: a failing one is a
// signal, and a check named before them still runs.
func TestDoctorIndexAndProbeGoThroughTheChecks(t *testing.T) {
	b := newMirrorBench(t, notesRoot)
	b.note("a.md")
	b.held["notes"] = []string{"a.md"}
	run := func(args ...string) (string, error) {
		t.Helper()
		f, err := os.Create(filepath.Join(t.TempDir(), "err"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		old := os.Stderr
		os.Stderr = f
		defer func() { os.Stderr = old }()
		err = doctor(args)
		said, _ := os.ReadFile(f.Name())
		return string(said), err
	}
	srv, seen := signalStub(t, 500)
	t.Setenv("ULTRON_BRAIN_URL", srv.URL)
	for _, flag := range []string{"probe", "index"} {
		*seen = nil
		_, err := run("--"+flag, "--signal", "demo-app")
		if want := strings.Replace(failed(flag), domain.SignalSelfCheck, domain.SignalDoctor, 1); err == nil || len(*seen) == 0 || strings.Replace((*seen)[len(*seen)-1], "POST /v1/signals ", "", 1) != want {
			t.Errorf("--%s --signal: %v, the brain saw %q, want %q last", flag, err, *seen, want)
		}
	}
	t.Setenv("ULTRON_BRAIN_URL", b.url)
	if _, err := run("--index"); err != nil {
		t.Errorf("--index: %v", err)
	}
	if err := os.Remove(mirrorPath(b.home)); err != nil {
		t.Fatal(err)
	}
	_, _ = run("--config", "--index")
	if _, err := os.Stat(mirrorPath(b.home)); err == nil {
		t.Error("--index ran in place of --config")
	}
}
