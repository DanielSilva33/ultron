package lane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/research"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Research is how a project's content gets its links. The zero value: no item
// asks for any.
type Research struct {
	Paths []string // of the repository: an item that touches one gets sources first
	Model string
	// Check opens every link of an answer, as research.Build. It fails only
	// when ctx ends.
	Check func(ctx context.Context, item string, a research.Answer) (research.File, error)
	// Online says whether this machine has a network at all.
	Online func(ctx context.Context) bool
}

const (
	researchWall = 30 * time.Minute
	// sourcesFor is how long a checked list is good.
	sourcesFor = 7 * 24 * time.Hour
	// sourcesFile is what a reviewer's finding names as its file to ask for
	// more sources.
	sourcesFile = "sources"
)

// The research session's tools: it reads the web, and nothing of this machine.
var researchTools = []string{"WebSearch", "WebFetch"}

// EntryLinks is a link check: Kept and Dropped are its result. Exit is
// no_links when none of the session's links could be opened, unavailable when
// this machine had no network, or empty.
const EntryLinks = "links"

// Drop is a link code did not keep.
type Drop struct {
	URL string `json:"url"`
	Why string `json:"why"`
}

// sources says whether an item that touches one of these paths asks for
// links. A path is compared as the disk does, which folds case.
func (r Research) sources(touches []string) bool {
	return slices.ContainsFunc(touches, func(t string) bool {
		t = disk(path.Clean(strings.TrimSuffix(strings.TrimSuffix(t, "*"), "*")))
		return slices.ContainsFunc(r.Paths, func(p string) bool { return strings.HasPrefix(t+"/", disk(p)+"/") })
	})
}

// sourcesTally is an item's research as the journal has it.
type sourcesTally struct {
	At      time.Time // of the newest check that left a list
	Asked   time.Time // a reviewer asked for more
	Answer  string    // the session whose links nobody has opened yet
	Fails   int
	Why     string
	Kept    int
	Dropped []Drop // of the newest check
	// The first and the newest try in a row that found no network, zero for none.
	Offline, StillOffline time.Time
	Offlines              int
}

func (s *sourcesTally) online() {
	s.Offline, s.StillOffline, s.Offlines = time.Time{}, time.Time{}, 0
}

// errOffline is a link check with no network: its answer waits.
var errOffline = errors.New("no network: the links its research named are opened again later")

func (s *sourcesTally) fold(e Entry) {
	switch {
	case e.Kind == EntryExit && e.Role == dlane.RoleResearch:
		switch e.Exit {
		case dlane.ExitDone:
			s.Answer = e.Session
		case dlane.ExitCrash, dlane.ExitTimeout: // any other is not the session's doing
			s.Fails++
			s.Why = e.Why
		}
	case e.Kind == EntryExit && e.Exit == dlane.ExitChanges:
		if asksSources(e.Findings) {
			s.Asked = e.At
		}
	case e.Kind == EntryLinks:
		if e.Exit == dlane.ExitUnavailable { // the answer still waits
			s.Offlines++
			if s.StillOffline = e.At; s.Offline.IsZero() {
				s.Offline = e.At
			}
			return
		}
		s.online()
		s.Answer, s.Dropped = "", e.Dropped
		if e.Exit != "" {
			s.Fails++
			s.Why = e.Why
			return
		}
		s.At, s.Kept, s.Fails, s.Why = e.At, e.Kept, 0, ""
	}
}

// asksSources says whether a reviewer found the list short.
func asksSources(fs []Finding) bool { return slices.ContainsFunc(fs, Finding.asksSources) }

func (f Finding) asksSources() bool {
	return f.File == sourcesFile && (f.Severity == "B" || f.Severity == "M")
}

// unsaidSources stands for a reviewer's text the web session does not get.
const unsaidSources = "more sources, in words not shown here: find what the item needs and the list does not have"

// missing is what a reviewer found missing in the list, "" for nothing. The
// session that gets it can send it out in a search, and the reviewer, with a
// shell, may have been talked into passing a key: a text that holds one, in
// pieces too, does not go, nor does a word no language has.
func missing(fs []Finding) string {
	if !asksSources(fs) {
		return ""
	}
	const wordMost, textMost = 40, 200
	var said, all []string
	for _, f := range fs {
		if !f.asksSources() {
			continue
		}
		words := strings.Fields(visible(f.Defect + " " + f.Fix))
		all = append(all, words...)
		words = slices.DeleteFunc(slices.Clone(words), func(w string) bool { return utf8.RuneCountInString(w) > wordMost })
		if len(words) > 0 {
			said = append(said, oneLine(strings.Join(words, " "), textMost))
		}
	}
	if len(said) == 0 || holdsKey(all) {
		return unsaidSources
	}
	return strings.Join(said, "; ")
}

// holdsKey reads the words as they are, and from each one on with no space
// between, then with no mark either: a key's name counts only where a word
// may start, and dots or commas may stand between its pieces. A finding that
// lists several versions can read like a key too: then its words stay here.
func holdsKey(words []string) bool {
	if scanner.Suspicious(strings.Join(words, " ")) {
		return true
	}
	for i := range words {
		if s := strings.Join(words[i:], ""); scanner.Suspicious(s) || scanner.Suspicious(alnum(s)) {
			return true
		}
	}
	return false
}

// needs is the item's sources as the decision reads them.
func (r Runner) needs(it api.ItemDetail, s sourcesTally, now time.Time) dlane.Sources {
	if !r.Research.sources(it.Touches) {
		return dlane.Sources{}
	}
	_, err := research.Read(r.Dir, it.ID)
	return dlane.Sources{Answered: s.Answer != "", Fails: s.Fails, Why: s.Why, Offline: s.StillOffline.Sub(s.Offline),
		Need: err != nil || s.At.IsZero() || now.Sub(s.At) > sourcesFor || s.Asked.After(s.At)}
}

// underClaim is how long the session id may run: what the item's claim has
// left, at most wall. A ready item is claimed for it.
func (r Runner) underClaim(ctx context.Context, it api.ItemDetail, id string, lease time.Time, wall time.Duration) (time.Duration, error) {
	if it.State != dlane.StateReady {
		if left := lease.Sub(r.Now()) - leaseSpare; left > 0 {
			wall = min(wall, left)
		}
		return wall, nil
	}
	if err := r.claim(ctx, it, id); err != nil {
		return 0, err
	}
	mine, err := r.Board.Item(ctx, it.ID)
	if err != nil {
		return 0, err
	}
	left := leaseEnd(mine.Item).Sub(r.Now()) - leaseSpare
	if left <= 0 {
		return 0, errors.New("the brain's claims are too short for a session: raise ULTRON_ITEM_LEASE")
	}
	return min(wall, left), nil
}

// research runs the one session that reads the web. Its folder is empty and
// its tools are the web's two: what a page talks it into can only be an
// answer, and code reads that.
func (r Runner) research(ctx context.Context, a dlane.Action, v view) error {
	it, t := v.items[a.Item], v.tally.Items[a.Item]
	all := filepath.Join(r.Dir, "web")
	if err := os.RemoveAll(all); err != nil {
		return err
	}
	defer os.RemoveAll(all)
	dir := filepath.Join(all, it.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if ok, err := r.still(ctx, a); !ok {
		return err
	}
	id := newID()
	wall, err := r.underClaim(ctx, it, id, v.leases[it.ID], researchWall)
	if err != nil {
		return err
	}
	old, _ := research.Read(r.Dir, it.ID)
	_, _, answer := marks(it.Events)
	return r.session(ctx, v.snap, work{
		item: it.ID, role: dlane.RoleResearch, round: a.Round, id: id, dir: dir, model: r.Research.Model, tools: researchTools, schema: research.Schema, wall: wall,
		brief: researchBrief{Item: it.ID, Project: r.Project, Title: it.Title, Goal: it.Body.Goal, Accept: it.Body.Accept, Context: it.Body.Context,
			OutOfScope: it.Body.OutOfScope, Answer: answer, LastWhy: t.Sources.Why, Missing: missing(t.Findings), Have: old.Links, Dropped: t.Sources.Dropped}.Text(),
		judge: func(out []byte) (dlane.Exit, string) {
			a, err := research.ReadAnswer(out)
			if err != nil {
				return dlane.ExitCrash, "its answer was refused: " + err.Error()
			}
			b, err := json.Marshal(a)
			if err == nil {
				err = os.WriteFile(r.answerPath(it.ID, id), b, 0o600)
			}
			if err != nil { // the disk's doing
				return dlane.ExitInterrupted, "its answer could not be kept: " + err.Error()
			}
			return dlane.ExitDone, fmt.Sprintf("it named %d links", len(a.Links))
		},
	})
}

// answerPath is where a session's answer waits for the link check, so that a
// restart does not pay for it again.
func (r Runner) answerPath(item, session string) string {
	return logPath(r.Dir, item, session) + ".answer.json"
}

// links opens what the research session named and leaves the list outside
// every clone: no session can change it, and no commit can carry it.
func (r Runner) links(ctx context.Context, id string, v view) error {
	session := v.tally.Items[id].Sources.Answer
	e := Entry{Kind: EntryLinks, Item: id, Session: session}
	end := func(exit dlane.Exit, why string) error {
		e.At, e.Exit, e.Why = r.Now(), exit, clip(why)
		return r.journal().Append(e)
	}
	b, err := os.ReadFile(r.answerPath(id, session))
	if err != nil {
		return end(dlane.ExitNoLinks, "its answer is no longer in log/")
	}
	a, err := research.ReadAnswer(b)
	if err != nil {
		return end(dlane.ExitNoLinks, "its answer was refused: "+err.Error())
	}
	old, _ := research.Read(r.Dir, id)
	used, err := r.Repo.itemLinks(ctx, id)
	if err != nil {
		return err
	}
	all := a.With(old, used...)
	named := map[string]bool{}
	for _, l := range all.Links {
		named[l.URL] = true
	}
	if !slices.ContainsFunc(a.Links, func(l research.Link) bool { return named[l.URL] }) {
		return end(dlane.ExitNoLinks, fmt.Sprintf("no room for its links: the head has %d of the list's, the most one holds", len(all.Links)))
	}
	f, err := r.Research.Check(ctx, id, all)
	if err != nil {
		return err
	}
	if f.Unreached() && !r.Research.Online(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(errOffline, end(dlane.ExitUnavailable, "this Mac has no network"))
	}
	dropKeys(&f)
	for _, d := range f.Dropped {
		e.Dropped = append(e.Dropped, Drop{URL: d.URL, Why: d.Why})
	}
	kept := map[string]bool{}
	for _, l := range f.Links {
		kept[research.Key(l.URL)] = true
	}
	// Older links beside an answer with none that opens are not what was asked.
	if !slices.ContainsFunc(a.Links, func(l research.Link) bool { return kept[research.Key(l.URL)] }) {
		why := fmt.Sprintf("none of its %d links could be opened: %s", len(a.Links), reasons(e.Dropped))
		r.say("%s: %s", id, why)
		return end(dlane.ExitNoLinks, why)
	}
	if _, err = f.Write(r.Dir); err == nil {
		_, err = research.Read(r.Dir, id) // else the next look would pay for another session
	}
	if err != nil {
		return err
	}
	e.Kept = len(f.Links)
	r.say("%s: code opened %d links, %d were dropped", id, len(f.Links), len(f.Dropped))
	return end("", "")
}

// dropKeys takes the links out whose address no head may hold: the scan of a
// head refuses a key's form wherever it is. The address is not kept.
func dropKeys(f *research.File) {
	f.Links = slices.DeleteFunc(f.Links, func(l research.Checked) bool {
		rule := keyForm(l.Address())
		if rule == "" {
			return false
		}
		d := research.Dropped{URL: l.URL, Status: l.Status, Why: "its address has the form of a key (" + rule + "), and no head may hold one", CheckedAt: l.CheckedAt}
		if u, err := url.Parse(l.URL); keyForm(l.URL) != "" {
			if d.URL = "https://..."; err == nil {
				d.URL = "https://" + u.Hostname() + "/..."
			}
		}
		f.Dropped = append(f.Dropped, d)
		return true
	})
}

// reasons is each reason once.
func reasons(ds []Drop) string {
	var whys []string
	for _, d := range ds {
		if !slices.Contains(whys, d.Why) {
			whys = append(whys, d.Why)
		}
	}
	return strings.Join(whys, "; ")
}

// status is the research of an item, a line for its list and one per drop.
func (s sourcesTally) status(id string) (out []string) {
	switch {
	case !s.Offline.IsZero():
		out = append(out, "its links wait for a network since "+s.Offline.UTC().Format("2006-01-02 15:04Z"))
	case s.Answer != "":
		out = append(out, "its links wait to be opened")
	case s.Fails > 0:
		out = append(out, fmt.Sprintf("%d research sessions gave no link: %s", s.Fails, s.Why))
	}
	if !s.At.IsZero() {
		out = append(out, fmt.Sprintf("%d links kept, checked %s", s.Kept, s.At.UTC().Format("2006-01-02")))
	}
	if len(out) == 0 {
		return nil
	}
	if len(s.Dropped) > 0 {
		out = append(out, fmt.Sprintf("%d dropped", len(s.Dropped)))
	}
	out = []string{told(id + " research · " + strings.Join(out, " · "))}
	for _, d := range s.Dropped {
		out = append(out, "  "+told("dropped "+name(d.URL)+": "+d.Why))
	}
	return out
}
