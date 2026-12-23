package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// turnPass wires the pass to config.json, read again on every run: a
// project denied a minute ago is left out of the next pass.
func turnPass(home, transcripts, dir string, c turns.Sender) turns.Pass {
	return turns.Pass{Root: transcripts, Dir: dir, Off: config.TurnsDir(home), Client: c, Gate: func() (turns.Gate, error) {
		in, tiers, err := turnRules(home)
		if err != nil {
			return nil, err
		}
		return turns.NewGate(in, tiers)
	}, Workers: func() ([]turns.Words, error) { return workerWords(home) }}
}

// workerWords is what the lane's sessions answered, by the journals of the
// projects lane.json names. No file is no lane.
func workerWords(home string) (out []turns.Words, err error) {
	path := config.LanePath(home)
	if !config.Exists(path) {
		return nil, nil
	}
	l, err := config.LoadLane(path)
	if err != nil {
		return nil, errors.New("lane.json does not load: no worker's answer is kept")
	}
	for _, slug := range append(l.Slugs(), l.Refused()...) {
		es, err := lane.Journal{Path: lane.JournalPath(filepath.Join(l.Root, slug))}.Read()
		if err != nil {
			return nil, fmt.Errorf("the lane's journal of %s cannot be read", slug)
		}
		for _, a := range lane.Answers(es) {
			out = append(out, turns.Words{Folder: l.Repo(slug), Item: a.Item, Session: a.Session, At: a.At, Text: a.Text})
		}
	}
	return out, nil
}

// turnRules is what config.json says today about whose turns are kept.
func turnRules(home string) (in discover.Input, tiers []domain.Tier, err error) {
	u, in, err := exclusionRules(home)
	if err != nil {
		return in, nil, err
	}
	tc, err := u.TurnsConfig()
	return in, tc.Tiers, err // a mistyped block stops the backfill too
}

// exclusionRules is config.json as discover.Excluder takes it.
func exclusionRules(home string) (u config.User, in discover.Input, err error) {
	if u, err = userConfig(home); err != nil {
		return u, in, err
	}
	x, err := u.IndexConfig()
	if err != nil {
		return u, in, err
	}
	in = discover.Input{Deny: x.Deny, Roots: u.Roots, Policy: u.Policy()}
	if x.Discover != nil {
		in.Conf = *x.Discover
	}
	return u, in, nil
}

// turnsReadable refuses a project that keeps no turns today. The brain does
// not see config.json, so the reader asks before the call.
func turnsReadable(home, slug string) error {
	in, tiers, err := turnRules(home)
	if err == nil {
		err = turns.Readable(in, tiers, slug)
	}
	if errors.Is(err, turns.ErrWithheld) {
		return fmt.Errorf("%s: %w; `ultron turns purge --project %s` deletes them", slug, err, slug)
	}
	return err
}

// turnsStale is how old the last pass may be while the capture is on.
const turnsStale = 10 * time.Minute

// checkTurns is `ultron doctor --turns`: counts and times only.
func checkTurns(home string, now time.Time, out io.Writer) error {
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	t, err := u.TurnsConfig()
	if err != nil {
		return err
	}
	st, readErr := turns.ReadStatus(config.TurnsDir(home))
	fmt.Fprintf(out, "capture: %s\n", captureLine(t.Enabled, st.Since))
	if readErr == nil && !st.At.IsZero() {
		fmt.Fprintf(out, "last pass: %s (%d ms) files=%d changed=%d unread=%d refused=%d accepted=%d duplicate=%d\n",
			st.At.UTC().Format(time.RFC3339), st.MS, st.Last.Files, st.Last.Changed, st.Last.Unread, st.Last.Refused, st.Last.Accepted, st.Last.Duplicate)
		fmt.Fprint(out, "total: ")
		printTurnCounts(out, st.Total)
	}
	switch {
	case !t.Enabled:
		return nil
	case readErr != nil && !errors.Is(readErr, fs.ErrNotExist):
		return fmt.Errorf("FAIL: %w: %w", turns.ErrStatus, readErr)
	case readErr != nil || st.At.IsZero():
		return fmt.Errorf("FAIL: the capture is on and no pass has run; is `ultron agent` running?")
	case st.Err != "":
		return fmt.Errorf("FAIL: the last pass failed: %s", st.Err)
	case now.Sub(st.At) > turnsStale:
		return fmt.Errorf("FAIL: the last pass is older than %s", turnsStale)
	case st.Last.Refused > 0:
		return fmt.Errorf("FAIL: the brain refused the turns of %d files; each is tried again a day after", st.Last.Refused)
	}
	return nil
}

// captureLine says from when turns are taken. Only a pass of the agent that
// sees the switch off clears since: until then, turning it on again also
// takes what was said while it was off.
func captureLine(on bool, since time.Time) string {
	at := since.UTC().Format(time.RFC3339)
	switch {
	case on && since.IsZero():
		return "on"
	case on:
		return "on since " + at + " (turns said before that are not taken)"
	case since.IsZero():
		return "off"
	}
	return "off, but the agent has not seen it yet: on again now, it would still take turns since " + at
}

func printTurnCounts(out io.Writer, st turns.Stats) {
	fmt.Fprintf(out, "accepted=%d duplicate=%d quarantined=%d redacted_lines=%d bytes=%d\n", st.Accepted, st.Duplicate, st.Quarantined, st.Redacted, st.Bytes)
	for _, m := range []struct {
		name string
		n    map[string]int
	}{{"project", st.Projects}, {"dropped", st.Dropped}} {
		for _, k := range slices.Sorted(maps.Keys(m.n)) {
			tier := ""
			if t, ok := st.Tiers[k]; ok && m.name == "project" {
				tier = " tier=" + string(t)
			}
			fmt.Fprintf(out, "  %s %-24s %d%s\n", m.name, strings.TrimSpace(k), m.n[k], tier)
		}
	}
}

const turnsUsage = "usage: ultron turns purge --session ID | --project P | --before YYYY-MM-DD [--dry-run]\n       ultron turns backfill --since YYYY-MM-DD [--dry-run] [--transcripts DIR]"

func turnsMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(args) > 0 && args[0] == "backfill" {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 15)
	}
	return turnsCmd(ctx, home, args, os.Stdout)
}

func turnsCmd(ctx context.Context, home string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "purge" && args[0] != "backfill" {
		return errors.New(turnsUsage)
	}
	verb := args[0]
	fl := flag.NewFlagSet("turns "+verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	dry := fl.Bool("dry-run", false, "count, change nothing")
	var req api.TurnPurgeRequest
	var transcripts, since string
	if verb == "purge" {
		fl.StringVar(&req.Session, "session", "", "session id")
		fl.StringVar(&req.Project, "project", "", "project slug")
		fl.StringVar(&req.Before, "before", "", "turns said before this day, YYYY-MM-DD (UTC)")
	} else {
		fl.StringVar(&since, "since", "", "take turns said on or after this day, YYYY-MM-DD (UTC); required")
		fl.StringVar(&transcripts, "transcripts", "", "transcripts root (default ~/.claude/projects)")
	}
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(turnsUsage)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	if verb == "backfill" {
		from, err := time.Parse(time.DateOnly, since)
		if err != nil {
			return errors.New("turns backfill needs --since YYYY-MM-DD: a session run with ULTRON_OFF=1 under a hook older than the off marker left no trace, so start on a day after that hook was replaced, or one no such session predates")
		}
		return turnsBackfill(ctx, home, *brain, transcripts, from, *dry, out)
	}
	tok, err := operatorToken(home, "turns purge")
	if err != nil {
		return err
	}
	req.DryRun, req.Project = *dry, strings.ToLower(req.Project)
	res, err := (&brainclient.Client{BaseURL: *brain, Token: tok}).PurgeTurns(ctx, req)
	if err != nil {
		return err
	}
	word := "deleted"
	if res.DryRun {
		word = "would delete"
	}
	fmt.Fprintf(out, "%s: turns=%d\n", word, res.Turns)
	return nil
}

// turnsBackfill reads every transcript on disk at low priority. Its state is
// its own, so a stopped run resumes and the daemon's pass is not held up;
// the brain drops what both send. A dry run reads all of it and needs
// neither a token nor the brain.
func turnsBackfill(ctx context.Context, home, brain, transcripts string, since time.Time, dry bool, out io.Writer) error {
	root, err := transcriptsRoot(transcripts)
	if err != nil {
		return err
	}
	dir := filepath.Join(config.TurnsDir(home), "backfill")
	p := turnPass(home, root, dir, nil)
	p.Since = since
	if dry {
		if p.Dir, err = os.MkdirTemp("", "ultron-turns-"); err != nil {
			return err
		}
		defer os.RemoveAll(p.Dir)
		p.Dry = true
	} else {
		tok, err := config.ReadSecret(config.TokenPath(home, domain.ClassEdge))
		if err != nil {
			return fmt.Errorf("edge token: %w", err)
		}
		p.Client = &brainclient.Client{BaseURL: brain, Token: tok}
		p.Pace = 20 * time.Millisecond
	}
	st, err := p.Run(ctx)
	if dry {
		fmt.Fprint(out, "dry run, nothing sent: ")
	}
	fmt.Fprintf(out, "files=%d read=%d unread=%d refused=%d\n", st.Files, st.Changed, st.Unread, st.Refused)
	printTurnCounts(out, st)
	if dry {
		fmt.Fprintf(out, "  sidechain lines naming no agent: %d\n", st.Sidechain)
		for _, k := range slices.Sorted(maps.Keys(st.Leading)) {
			fmt.Fprintf(out, "  human text starting with <%s> kept=%d dropped=%d\n", k, st.Leading[k].Kept, st.Leading[k].Dropped)
		}
		for _, k := range slices.Sorted(maps.Keys(st.Queued)) {
			fmt.Fprintf(out, "  message queued by <%s> kept=%d dropped=%d\n", k, st.Queued[k].Kept, st.Queued[k].Dropped)
		}
		for _, k := range slices.Sorted(maps.Keys(st.Users)) {
			fmt.Fprintf(out, "  user line from <%s> kept=%d dropped=%d\n", k, st.Users[k].Kept, st.Users[k].Dropped)
		}
		for _, k := range slices.Sorted(maps.Keys(st.Lines)) {
			fmt.Fprintf(out, "  line type %-24s %d\n", k, st.Lines[k])
		}
	}
	return err
}
