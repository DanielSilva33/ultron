package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// mirrorFails: a folder may be away for one check.
const mirrorFails = 2

const (
	// mirrorStale is how long a file may wait for an index run, and a check
	// may speak for the index.
	mirrorStale = 48 * time.Hour
	// goneFor is how long a folder that vanished is a gap; after that it was
	// removed on purpose.
	goneFor = 7 * 24 * time.Hour
)

// mirrorSum is what the report says of the last check: no folder, no file.
type mirrorSum struct {
	At    time.Time      `json:"at"`
	Roots int            `json:"roots"`
	Gaps  map[string]int `json:"gaps"` // root -> checks in a row with a gap
}

// mirrorState is what the last check found, for the next one.
type mirrorState struct {
	mirrorSum
	// Waiting is when a check first saw a file and the index differ: root ->
	// hashed path, and of a changed file its hashed text. It is a gap once an
	// index run that began later is over.
	Waiting map[string]map[string]time.Time `json:"waiting,omitempty"`
	// Last is the discovered roots, Gone those of them that vanished and when.
	Last []config.IndexRoot   `json:"last,omitempty"`
	Gone map[string]time.Time `json:"gone,omitempty"`
}

func (m mirrorSum) failing() (names []string) {
	for _, k := range slices.Sorted(maps.Keys(m.Gaps)) {
		if m.Gaps[k] >= mirrorFails {
			names = append(names, k)
		}
	}
	return names
}

func (m mirrorSum) stale(now time.Time) bool { return now.Sub(m.At) > mirrorStale }

// wait files the paths of l under the time each was first seen, and counts
// those an index run passed over and those no run came for. dir is the
// root's folder.
func (m mirrorState) wait(l docindex.Line, last mirrorState, dir string, ran, now time.Time) (passed, late int) {
	since := map[string]time.Time{}
	if l.WalkFailed { // it says nothing of a file it did not reach
		maps.Copy(since, last.Waiting[l.Root])
	}
	judge := func(p, key, text string) {
		first, seen := last.Waiting[l.Root][key+text]
		same := seen
		if !seen && text != "" { // the file waits on under another text
			for k, at := range last.Waiting[l.Root] {
				if strings.HasPrefix(k, key) {
					first, seen = at, true
					delete(since, k)
				}
			}
		}
		written := func() bool { // since the run, so not the file it had seen
			fi, err := os.Stat(filepath.Join(dir, strings.TrimPrefix(p, l.Root+"/")))
			return err == nil && fi.ModTime().After(ran)
		}
		switch {
		case !seen, ran.After(first) && (!same || written()):
			first = now
		case ran.After(first):
			passed++
		case now.Sub(first) > mirrorStale:
			late++
		}
		since[key+text] = first
	}
	// Indexed and then changed or deleted is another wait.
	for _, p := range l.NewPaths {
		judge(p, waitKey("+"+p), "")
	}
	for _, d := range l.ChangedDocs {
		judge(d.Path, waitKey("~"+d.Path), "-"+waitKey(d.Hash))
	}
	for _, p := range l.DeletedPaths {
		judge(p, waitKey("-"+p), "")
	}
	if len(since) > 0 {
		m.Waiting[l.Root] = since
	}
	return passed, late
}

func waitKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

func mirrorPath(home string) string { return filepath.Join(home, "index", "mirror.json") }

// readMirror answers a zero At when no check has run.
func readMirror(home string) (m mirrorState, err error) {
	b, err := os.ReadFile(mirrorPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// mirrorRoots is what `ultron index` walks: the configured roots and the
// enabled discovered ones. got holds those and what discovery missed.
func mirrorRoots(home string, last []config.IndexRoot) (roots []docindex.SyncRoot, got discover.Found, deny []string, err error) {
	u, err := userConfig(home)
	if err != nil {
		return nil, got, nil, err
	}
	x, err := u.IndexConfig()
	if err != nil {
		return nil, got, nil, err
	}
	for _, r := range x.Roots {
		roots = append(roots, docindex.SyncRoot{IndexRoot: r})
	}
	if x.Discover != nil && len(x.Discover.Enable) > 0 {
		known, err := config.LoadIndexRoots(config.IndexRootsPath(home))
		if err != nil {
			return nil, got, nil, err
		}
		got, err = discover.Roots(discover.Input{Conf: *x.Discover, Deny: x.Deny, Configured: x.Roots, Roots: u.Roots, Policy: u.Policy(), Known: known.Roots, Last: last})
		if err != nil {
			return nil, got, nil, err
		}
		roots = append(roots, got.Roots...)
	}
	for _, slug := range docindex.NameStateNotes(roots, x.State) {
		got.Notes = append(got.Notes, "state note: project="+slug+": "+stateNoteLost)
	}
	return roots, got, docindex.DenyList(x.Deny), nil
}

// sayStateNotes names the files that claim to be one project's state note: a
// search shows the first. It is a choice for a person, not a gap.
func sayStateNotes(lines []docindex.Line, notes []string, out io.Writer) {
	for _, n := range notes {
		if strings.HasPrefix(n, "state note: ") {
			fmt.Fprintln(out, docindex.Printable("", n))
		}
	}
	by := map[string][]domain.StateNote{}
	for _, l := range lines {
		if l.Scope != "" && len(l.State) > 0 {
			by[l.Scope] = append(by[l.Scope], l.State...)
		}
	}
	for _, scope := range slices.Sorted(maps.Keys(by)) {
		rivals := domain.StateRivals(by[scope])
		if len(rivals) < 2 {
			continue
		}
		var names []string
		for _, n := range rivals {
			names = append(names, n.Path+" ("+n.Written.UTC().Format(time.DateOnly)+")")
		}
		fmt.Fprintln(out, docindex.Printable("", fmt.Sprintf("state notes: %s has %d, a search shows the first: %s", scope, len(rivals), strings.Join(names, ", "))))
	}
}

// mirrorCheck is `ultron doctor --index`. It prints root names and counts,
// the plan of a dry run without its lines naming files, and the paths of the
// notes that rival for a project's state note.
func mirrorCheck(ctx context.Context, home, brain string, clock func() time.Time, out io.Writer) error {
	if err := brainclient.CheckURL(brain); err != nil {
		return err
	}
	unlock, err := lockFile(mirrorPath(home)+".lock", errCheckBusy) // the state is read, then written
	if err != nil {
		return err
	}
	defer unlock()
	last, err := readMirror(home)
	if err != nil {
		return fmt.Errorf("the last check: %w", err)
	}
	roots, got, deny, err := mirrorRoots(home, last.Last)
	if err != nil {
		return err
	}
	runs, err := config.ReadQuarantines(config.QuarantinesPath(home))
	if err != nil {
		return fmt.Errorf("the last index run: %w", err)
	}
	tok, err := edgeToken(config.TokenPath(home, domain.ClassEdge))
	if err != nil {
		return err
	}
	lines, err := docindex.Sync(ctx, roots, deny, &brainclient.Client{BaseURL: brain, Token: tok}, true, io.Discard)
	if err != nil && !errors.Is(err, docindex.ErrGuard) {
		return err
	}
	now := clock().UTC() // after the walk: a run that begins later sees all it saw
	next := mirrorState{mirrorSum: mirrorSum{At: now, Roots: len(lines) + len(got.Missing) + len(got.Lost), Gaps: map[string]int{}},
		Waiting: map[string]map[string]time.Time{}, Gone: map[string]time.Time{}}
	say := func(root, format string, args ...any) {
		fmt.Fprintln(out, docindex.Printable(root, "root="+root+" "+fmt.Sprintf(format, args...)))
	}
	gap := func(root, why string, seen int) string {
		next.Gaps[root] = max(last.Gaps[root], seen) + 1
		return fmt.Sprintf("gap (run %d): %s", next.Gaps[root], why)
	}
	dirs := map[string]string{}
	for _, r := range roots {
		dirs[r.Name] = r.Root
	}
	for _, l := range lines {
		passed, late := next.wait(l, last, dirs[l.Root], runs.Runs[l.Root], now)
		state := "ok"
		switch waiting := len(next.Waiting[l.Root]); {
		case l.WalkFailed:
			state = gap(l.Root, "the folder cannot be read", 0)
		case l.Guard:
			state = gap(l.Root, "the folder lost most of its files", 0)
		case passed > 0: // two checks saw the same file, so it fails now
			state = gap(l.Root, fmt.Sprintf("an index run left %s behind", count(passed, "file", "files")), mirrorFails-1)
		case late > 0: // or this machine was off, so one check does not tell
			state = gap(l.Root, fmt.Sprintf("no index run came for %s in %.0f hours", count(late, "file", "files"), mirrorStale.Hours()), 0)
		case waiting > 0:
			state = fmt.Sprintf("ok, %d waiting for the next index run", waiting)
		}
		say(l.Root, "files=%d not_indexed=%d outdated=%d without_file=%d left_out=%d %s",
			l.Files-l.QuarantinedFiles-l.Big, l.New, l.Changed, l.Deleted, l.QuarantinedFiles+l.Big, state)
	}
	sayStateNotes(lines, got.Notes, out)
	for _, n := range got.Missing {
		say(n, "%s", gap(n, "enabled and not found", 0))
	}
	for _, n := range got.Lost { // another root goes by the name
		n += " (second folder)"
		say(n, "%s", gap(n, "its name is taken, so it is not indexed", 0))
	}
	for _, r := range got.Roots {
		next.Last = append(next.Last, r.IndexRoot)
	}
	for _, r := range last.Last {
		if !slices.Contains(got.Gone, r.Name) {
			continue
		}
		since := cmp.Or(last.Gone[r.Name], now)
		if now.Sub(since) >= goneFor {
			continue
		}
		next.Last, next.Gone[r.Name] = append(next.Last, r), since
		next.Roots++
		say(r.Name, "%s", gap(r.Name, "it was here before and is gone; if that was on purpose, this ends on "+since.Add(goneFor).Format(time.DateOnly), 0))
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(mirrorPath(home)), 0o700); err != nil {
		return err
	}
	if err := config.WriteSecret(mirrorPath(home), append(b, '\n')); err != nil {
		return err
	}
	if bad := next.failing(); len(bad) > 0 {
		return errors.New(docindex.Printable("", fmt.Sprintf("FAIL: a gap in %d checks in a row: %s", mirrorFails, strings.Join(bad, ", "))))
	}
	return nil
}
