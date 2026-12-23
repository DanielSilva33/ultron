// Package harvest turns what a person typed into memory rows: it takes the
// typed turns of a transcript pass, asks an engine what is worth keeping and
// sends the answer to the brain, which decides what is stored, as
// a record and never as a rule. It is off unless config.json says otherwise.
package harvest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const (
	// Every is the time between two passes.
	Every = 15 * time.Minute
	// never closes an answer by silence: a person who replies after lunch
	// still has the agent's words before theirs.
	never = 100 * 365 * 24 * time.Hour

	maxAge   = 24 * time.Hour      // older turns are not worth a paid backlog
	seenFor  = 90 * 24 * time.Hour // how long a turn is remembered as read
	heldFor  = 24 * time.Hour      // how long a value told in one pass is kept out of the next
	heldMost = 500                 // of them; the oldest go
	maxInput = 24_000              // runes of turns in one prompt; the oldest go
)

// Brain is the store's side of a pass.
type Brain interface {
	HarvestState(ctx context.Context, project string) (api.HarvestState, error)
	Harvest(ctx context.Context, req api.HarvestRequest) (api.HarvestResult, error)
}

// Harvester takes the place of the turn store in a transcript pass, so a
// transcript's watermark moves only once its turns were harvested or given up.
type Harvester struct {
	Brain  Brain
	Engine Extractor
	Dir    string // state.json's folder; the ledger stands beside it
	Now    func() time.Time
	Log    *slog.Logger

	// held is each password told in the last day and when. It is in memory only:
	// no file, log line or error may have one.
	held map[string]time.Time
}

// Pass is a transcript pass that feeds h. root and off are the turn
// capture's, and so is the gate: what is not captured is not harvested.
func Pass(h *Harvester, root, off string, gate func() (turns.Gate, error)) turns.Pass {
	return turns.Pass{Root: root, Dir: h.Dir, Off: off, Client: h, Gate: gate, Idle: never, Typed: true, Now: h.Now}
}

// ledger counts and names, by hash, what was read. It never holds a text.
type ledger struct {
	Calls  int                  `json:"calls"`
	Stored int                  `json:"stored"`
	Lost   map[string]int       `json:"lost"`             // turns no engine read, by reason
	Lately []gaveUp             `json:"lately,omitempty"` // the last day of Lost
	Seen   map[string]time.Time `json:"seen"`
}

type gaveUp struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	Turns  int       `json:"turns"`
}

const lately = 24 * time.Hour

// GaveUp counts the turns of the day before now that no engine read or no
// brain took, by reason. dir is a Harvester's.
func GaveUp(dir string, now time.Time) (map[string]int, error) {
	l, err := (&Harvester{Dir: dir}).load()
	n := map[string]int{}
	for _, g := range l.Lately {
		if now.Sub(g.At) < lately {
			n[g.Reason] += g.Turns
		}
	}
	return n, err
}

func (h *Harvester) path() string { return filepath.Join(h.Dir, "ledger.json") }

func (h *Harvester) load() (ledger, error) {
	l := ledger{Lost: map[string]int{}, Seen: map[string]time.Time{}}
	b, err := os.ReadFile(h.path())
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil {
		// Without it the same words would be paid for again.
		return l, errors.New("harvest: ledger.json cannot be read")
	}
	return l, nil
}

func (h *Harvester) save(l ledger) error {
	old := h.now().Add(-seenFor)
	for k, at := range l.Seen {
		if at.Before(old) {
			delete(l.Seen, k)
		}
	}
	l.Lately = slices.DeleteFunc(l.Lately, func(g gaveUp) bool { return h.now().Sub(g.At) >= lately })
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return config.WriteSecret(h.path(), b)
}

func (h *Harvester) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

type turn struct {
	uid    string
	secret bool
	said
}

// SendTurns harvests one transcript's new turns, a project at a time.
func (h *Harvester) SendTurns(ctx context.Context, req api.TurnsRequest) (api.TurnsResponse, error) {
	l, err := h.load()
	if err != nil {
		return api.TurnsResponse{}, err
	}
	var order []string
	by, session, before := map[string][]turn{}, "", ""
	talk := h.talk()
	defer h.hold(talk) // a title may give a value too, and a pass that fails has heard
	for _, r := range req.Turns {
		if r.Role == domain.TurnWorker {
			continue // not the operator's word, nor what he answered
		}
		secret := talk.Hear(r.Text) // heard even where it is not sent
		if r.Role != domain.TurnHuman {
			if before = r.Text; secret || r.Withheld != "" {
				before = ""
			}
			continue
		}
		t := turn{said: said{Before: before, Text: r.Text}, secret: secret}
		if r.Withheld != "" {
			r.SHA = r.Withheld // a hash of the secret is not kept
		}
		before = ""
		ts, err := time.Parse(time.RFC3339Nano, r.TS)
		if err != nil {
			continue
		}
		t.Date = ts.Local().Format("2006-01-02 Monday")
		t.uid = domain.TurnUID(r.Project, r.Role, ts.UTC().Format(time.RFC3339Nano), r.SHA)
		if _, ok := l.Seen[t.uid]; ok {
			continue // a resumed session copies its lines
		}
		if h.now().Sub(ts) > maxAge {
			l.lose("stale", h.now(), t)
			continue
		}
		if r.Withheld != "" {
			l.lose(r.Withheld, h.now(), t)
			continue
		}
		if by[r.Project] == nil {
			order = append(order, r.Project)
		}
		session = r.Session
		by[r.Project] = append(by[r.Project], t)
	}
	out := api.TurnsResponse{}
	for _, project := range order {
		n, err := h.project(ctx, &l, talk, project, session, by[project])
		out.Accepted += n
		if serr := h.save(l); err == nil {
			err = serr
		}
		if err != nil {
			return out, err
		}
	}
	return out, h.save(l)
}

func (l *ledger) see(at time.Time, ts ...turn) {
	for _, t := range ts {
		l.Seen[t.uid] = at
	}
}

func (l *ledger) lose(reason string, at time.Time, ts ...turn) {
	if len(ts) == 0 {
		return
	}
	l.Lost[reason] += len(ts)
	l.Lately = append(l.Lately, gaveUp{at, reason, len(ts)})
	l.see(at, ts...)
}

// talk starts one that knows the values told in the last day, whatever the
// session or the project.
func (h *Harvester) talk() *scanner.Talk {
	maps.DeleteFunc(h.held, func(_ string, at time.Time) bool { return h.now().Sub(at) >= heldFor })
	t := &scanner.Talk{}
	t.Know(slices.Collect(maps.Keys(h.held))...)
	return t
}

func (h *Harvester) hold(t *scanner.Talk) {
	if h.held == nil {
		h.held = map[string]time.Time{}
	}
	for _, v := range t.Told() {
		h.held[v] = h.now()
	}
	if over := len(h.held) - heldMost; over > 0 {
		oldest := slices.SortedFunc(maps.Keys(h.held), func(a, b string) int { return h.held[a].Compare(h.held[b]) })
		for _, v := range oldest[:over] {
			delete(h.held, v)
		}
	}
}

// clean gives up the turns that hold a secret of the talk, by a rule or as a
// value given in another field, and blanks the agent's words that do. Each
// field is read on its own, never in the prompt's JSON: there one field reads
// as the end of another.
func (h *Harvester) clean(l *ledger, talk *scanner.Talk, ts []turn) (out []turn) {
	for _, t := range ts {
		if t.secret || talk.Holds(t.Text) {
			l.lose("secret", h.now(), t)
			continue
		}
		if talk.Holds(t.Before) {
			t.Before = ""
		}
		out = append(out, t)
	}
	return out
}

// project is one engine call and one batch.
func (h *Harvester) project(ctx context.Context, l *ledger, talk *scanner.Talk, project, session string, ts []turn) (int, error) {
	ts = h.clean(l, talk, ts)
	if scanner.Scan(project) != "" {
		l.lose("secret", h.now(), ts...)
		return 0, nil
	}
	size, from := 0, len(ts)
	for from > 0 && len(ts)-from < domain.HarvestTurnsPerPass {
		size += utf8.RuneCountInString(ts[from-1].Text) + utf8.RuneCountInString(ts[from-1].Before)
		if size > maxInput {
			break
		}
		from--
	}
	l.lose("too-much", h.now(), ts[:from]...)
	if ts = ts[from:]; len(ts) == 0 {
		return 0, nil
	}
	// Asked first: a brain that is away or a spent budget costs no call.
	st, err := h.Brain.HarvestState(ctx, project)
	if refused(err) {
		l.lose("refused", h.now(), ts...)
		return 0, nil
	}
	if err != nil {
		return 0, older(err)
	}
	if st.Left == 0 {
		l.lose("over-budget", h.now(), ts...)
		return 0, nil
	}
	shown := len(st.Known)
	held := map[string]bool{}
	for _, k := range st.Known {
		held[k.ID] = talk.Title(k.Title)
	}
	st.Known = slices.DeleteFunc(st.Known, func(k api.HarvestKnown) bool { return held[k.ID] || talk.Holds(k.Title) })
	if ts = h.clean(l, talk, ts); len(ts) == 0 { // a title may give a value too
		return 0, nil
	}
	req := api.HarvestRequest{Project: project, Session: session}
	var in []said
	id := sha256.New()
	id.Write([]byte(project + "\x00" + session))
	for _, t := range ts {
		in, req.Said = append(in, t.said), append(req.Said, t.Text)
		id.Write([]byte("\x00" + t.uid))
	}
	req.Batch = hex.EncodeToString(id.Sum(nil))[:12]
	prompt, err := Prompt(project, in, st.Known)
	if err != nil {
		return 0, err
	}
	req.Rows, err = h.ask(ctx, l, prompt, st.Known)
	if errors.Is(err, ErrAnswer) {
		l.lose("no-answer", h.now(), ts...)
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	res, err := h.Brain.Harvest(ctx, req)
	if refused(err) {
		l.lose("refused", h.now(), ts...)
		return 0, nil
	}
	if err != nil {
		return 0, older(err)
	}
	l.see(h.now(), ts...)
	l.Stored += len(res.IDs)
	if h.Log != nil {
		h.Log.Info("harvest_pass", "batch", req.Batch, "project", project, "turns", len(ts), "rows", len(req.Rows),
			"stored", len(res.IDs), "dropped", res.Dropped, "repeat", res.Repeat, "titles_held_back", shown-len(st.Known))
	}
	return len(res.IDs), nil
}

// refused is the brain's no to this project or this batch: it would say the
// same again. Passed on, it would set the whole transcript aside for a day,
// and the other projects' turns in it would go stale.
func refused(err error) bool {
	se, ok := errors.AsType[*brainclient.StatusError](err)
	return ok && se.Status == http.StatusUnprocessableEntity
}

// older names the one cause of a 404: a brain without the path for records.
// The pass stops there, and its turns wait for a newer one.
func older(err error) error {
	if se, ok := errors.AsType[*brainclient.StatusError](err); ok && se.Status == http.StatusNotFound {
		return fmt.Errorf("harvest: the brain is older than this edge: %w", err)
	}
	return err
}

func (h *Harvester) ask(ctx context.Context, l *ledger, prompt string, known []api.HarvestKnown) (rows []api.HarvestRow, err error) {
	for range 2 {
		var answer []byte
		if answer, err = h.Engine.Extract(ctx, prompt, Schema); err == nil {
			rows, err = parse(answer, known)
		}
		if err == nil || errors.Is(err, ErrAnswer) {
			l.Calls++ // one the cap or a hold refused was none
		}
		if !errors.Is(err, ErrAnswer) {
			break
		}
	}
	return rows, err
}
