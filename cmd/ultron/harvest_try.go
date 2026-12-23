package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const harvestTryUsage = "usage: ultron harvest try [--limit N] [--brain URL]"

// harvestTryMost is the most turns one try reads.
const harvestTryMost = 200

// triedRow is a row the engine asked for and what the first rules say of it.
// The brain has more: the day's budget, a repeat.
type triedRow struct {
	api.HarvestRow
	Would string `json:"would"`
}

type tried struct {
	Project string     `json:"project"`
	Session string     `json:"session"`
	Said    []string   `json:"said"`
	Rows    []triedRow `json:"rows"`
}

// tryBrain gives the brain's known rows and keeps the answer from it.
type tryBrain struct {
	harvest.Brain
	out  io.Writer
	told bool
	got  []tried
}

// HarvestState goes on without a brain whose own switch is off: a try is what
// comes before that switch, and it stores nothing.
func (b *tryBrain) HarvestState(ctx context.Context, project string) (api.HarvestState, error) {
	st, err := b.Brain.HarvestState(ctx, project)
	if se, ok := errors.AsType[*brainclient.StatusError](err); !ok || se.Status != http.StatusServiceUnavailable {
		return st, err
	}
	if !b.told {
		b.told = true
		fmt.Fprintln(b.out, "the brain takes no harvest now (brain.harvest and ULTRON_HARVEST are not on, or its database is away): the engine is asked without the rows it knows")
	}
	return api.HarvestState{Left: domain.HarvestPerProjectDay, Known: []api.HarvestKnown{}}, nil
}

func (b *tryBrain) Harvest(_ context.Context, req api.HarvestRequest) (api.HarvestResult, error) {
	t := tried{Project: req.Project, Session: req.Session, Said: req.Said, Rows: []triedRow{}}
	clean := slices.DeleteFunc(slices.Clone(req.Said), domain.HarvestLint)
	for _, r := range req.Rows {
		would, sentences := "record", domain.QuotedSentences(r.Quote, req.Said)
		switch {
		case !domain.QuoteShaped(r.Quote) || sentences == "":
			would = "refused: " + domain.ReasonNoQuote
		case domain.HarvestLint(r.Title + "\n" + r.Body + "\n" + r.Quote):
			would = "refused: " + domain.ReasonLint
		case domain.AuthorityLint(r.Title + "\n" + r.Body + "\n" + r.Quote), domain.GivesLeave(sentences):
			would = "refused: " + domain.ReasonAuthority
		case domain.QuoteIn(r.Quote, clean):
			would = "record, proven"
		}
		t.Rows = append(t.Rows, triedRow{r, would})
	}
	b.got = append(b.got, t)
	return api.HarvestResult{}, nil
}

// triesFor is how long a try's file stays.
const triesFor = 7 * 24 * time.Hour

// pruneTries deletes the tries older than that. Their names are ours alone.
func pruneTries(home string, now time.Time) error {
	files, err := filepath.Glob(filepath.Join(config.HarvestDir(home), config.HarvestTries))
	for _, f := range files {
		if fi, serr := os.Lstat(f); serr == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) > triesFor {
			err = errors.Join(err, os.Remove(f))
		}
	}
	return err
}

// typedTurns keeps what a pass would send.
type typedTurns struct{ got []api.TurnsRequest }

func (t *typedTurns) SendTurns(_ context.Context, req api.TurnsRequest) (api.TurnsResponse, error) {
	t.got = append(t.got, req)
	return api.TurnsResponse{}, nil
}

// newest withholds all but the last n turns a person typed. The others stay in
// their place: a password told in one must not leave in the next.
func newest(reqs []api.TurnsRequest, n int) (out []api.TurnsRequest, kept int) {
	type at struct {
		req, turn int
		ts        string
	}
	var typed []at
	for i, r := range reqs {
		for j, t := range r.Turns {
			if ts, err := time.Parse(time.RFC3339Nano, t.TS); err == nil && t.Role == domain.TurnHuman && t.Withheld == "" {
				typed = append(typed, at{i, j, ts.UTC().Format("2006-01-02T15:04:05.000000000")})
			}
		}
	}
	slices.SortStableFunc(typed, func(a, b at) int { return cmp.Compare(b.ts, a.ts) })
	typed = typed[:min(n, len(typed))]
	for i, r := range reqs {
		r.Turns = slices.Clone(r.Turns)
		for j, t := range r.Turns {
			if t.Role == domain.TurnHuman && !slices.ContainsFunc(typed, func(a at) bool { return a.req == i && a.turn == j }) {
				r.Turns[j].Withheld = cmp.Or(t.Withheld, "older")
			}
		}
		if slices.ContainsFunc(typed, func(a at) bool { return a.req == i }) {
			out = append(out, r)
		}
	}
	return out, len(typed)
}

// harvestTry is one pass over the newest typed turns of the last day. It asks
// the engine for real, so they leave the machine, and stores nothing: the
// answer goes to a file only its owner reads. The switch may be off.
func harvestTry(ctx context.Context, home, userHome, transcripts string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("harvest try", flag.ContinueOnError)
	limit := fl.Int("limit", 20, "the newest N turns you typed in the last day")
	brain := brainFlag(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 || *limit < 1 || *limit > harvestTryMost {
		return errors.New(harvestTryUsage)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	u, err := config.LoadUser(home)
	if err != nil {
		return err
	}
	c, err := u.HarvestConfig()
	if err != nil {
		return err
	}
	if err := errors.Join(pruneTries(home, time.Now()), sweepCalls(userHome, time.Now())); err != nil {
		return err
	}
	if err := harvestHold(home, time.Now()); err != nil {
		return fmt.Errorf("harvest try: held: %w", err)
	}
	cl := &brainclient.Client{BaseURL: *brain, Host: u.Host.Name, HostKind: u.Host.Kind}
	if cl.Token, err = config.ReadSecret(config.TokenPath(home, domain.ClassEdge)); err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	calls := 0
	eng, err := harvestEngine(home, userHome, c, func(s harvest.Usage) {
		calls++
		if err := errors.Join(harvestNote(home, s), harvestRun(ctx, userHome, cl, s)); err != nil {
			fmt.Fprintln(out, "the cost of a call was not kept:", err)
		}
	})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "ultron-harvest-try-") // the watermarks and the ledger of this try
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	b := &tryBrain{Brain: cl, out: out}
	h := &harvest.Harvester{Brain: b, Engine: eng, Dir: dir}
	pass := harvest.Pass(h, transcripts, config.TurnsDir(home), turnPass(home, transcripts, "", nil).Gate)
	all := &typedTurns{}
	pass.Client, pass.Since = all, time.Now().Add(-24*time.Hour)
	if _, err := pass.Run(ctx); err != nil {
		return err
	}
	reqs, n := newest(all.got, *limit)
	fmt.Fprintln(out, "a try is one pass of what the switch does. "+harvestLeaves)
	fmt.Fprintf(out, "%d turns of the last day go to %s %s; nothing is stored\n", n, c.Engine, c.Model)
	for _, r := range reqs {
		if _, err = h.SendTurns(ctx, r); err != nil {
			break // what was answered is still worth the file
		}
	}
	if b.got == nil {
		b.got = []tried{}
	}
	doc, jerr := json.MarshalIndent(b.got, "", "  ")
	if jerr != nil {
		return jerr
	}
	at := filepath.Join(config.HarvestDir(home), "try-"+time.Now().UTC().Format("20060102T150405Z")+".json")
	if werr := config.WriteSecret(at, append(doc, '\n')); werr != nil {
		return errors.Join(err, werr)
	}
	rows := 0
	for _, t := range b.got {
		rows += len(t.Rows)
	}
	fmt.Fprintf(out, "%d calls, %d rows, with your words (mode 0600, deleted after 7 days): %s\n", calls, rows, at)
	return err
}
