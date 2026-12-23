package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// startsUndo is the file a repair leaves: what it moved, old value first.
type startsUndo struct {
	Moves []api.StartMove `json:"moves"`
}

// shownFixes is how many sound corrections by a hook's start a repair lists,
// the widest first; a doubtful one, and every row that rests on a first call,
// is always listed.
const shownFixes = 5

var lookReasons = []string{api.LookUsageOverStart, api.LookUsageNotInherited, api.LookEventOverStart, api.LookEventsOnly, api.LookNoEvidence, api.LookLate}

func signed(d time.Duration) string {
	s := d.Round(time.Second).String()
	if d >= 0 {
		return "+" + s
	}
	return s
}

// startsReport prints what a person decides from: the totals, then the rows.
func startsReport(res api.RunStarts, plan backfill.StartPlan, dry, all bool, out io.Writer) {
	fixes, looks := map[string][]backfill.StartRow{}, map[string][]backfill.LookRow{}
	for _, r := range plan.Moves {
		fixes[r.By] = append(fixes[r.By], r)
	}
	for _, l := range plan.Looks {
		looks[l.Why] = append(looks[l.Why], l)
	}
	fmt.Fprintf(out, "subagent_runs=%d right=%d keep=%d skip=%d move=%d look=%d dry_run=%t\n", res.Runs, plan.Right, len(plan.Kept), len(plan.Skipped), len(plan.Moves), len(plan.Looks), dry)
	fmt.Fprintf(out, "move: by_start=%d by_usage=%d doubtful=%d\n", len(fixes[api.StartByHook]), len(fixes[api.StartByUsage]), plan.Doubtful-len(plan.Skipped))
	fmt.Fprintf(out, "move and skip, by the birth of the transcript: agrees=%d differs=%d not_checked=%d\n", plan.Agree, plan.Differ, plan.NotChecked)
	fmt.Fprint(out, "look (left alone):")
	for _, w := range lookReasons {
		fmt.Fprintf(out, " %s=%d", w, len(looks[w]))
	}
	fmt.Fprintf(out, "\nlook, settled by the birth of the transcript (counted as right): %d\n", len(plan.Settled))
	p := res.Predated
	fmt.Fprintf(out, "older than their first event (left alone): sessions=%d main_runs=%d projects=%d\n", p.Sessions, p.MainRuns, p.Projects)

	hidden := 0
	clock := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	born := func(b *time.Time) string {
		if b == nil {
			return "birth not checked"
		}
		return "birth " + clock(*b)
	}
	for _, f := range plan.Kept {
		fmt.Fprintf(out, "  keep %s %s, not %s (%s, %s) %s\n", f.Run, clock(f.From), clock(f.To), f.By, f.Kept, born(f.Birth))
	}
	move := func(verb string, f backfill.StartRow) {
		note := f.By
		if len(f.Doubts) > 0 {
			note += ", doubtful: " + strings.Join(f.Doubts, ", ")
		}
		fmt.Fprintf(out, "  %s %s %s -> %s (+%s, %s) %s\n", verb, f.Run, clock(f.From), clock(f.To), f.To.Sub(f.From).Round(time.Second), note, born(f.Birth))
	}
	for _, f := range plan.Skipped {
		move("skip", f)
	}
	for _, by := range []string{api.StartByUsage, api.StartByHook} {
		sound := 0
		for _, f := range fixes[by] {
			if len(f.Doubts) == 0 {
				if sound++; by == api.StartByHook && sound > shownFixes && !all {
					hidden++
					continue
				}
			}
			move("move", f)
		}
	}
	look := func(verb string, l backfill.LookRow, why string) {
		if l.To == nil {
			fmt.Fprintf(out, "  %s %s %s (%s) %s\n", verb, l.Run, clock(l.From), why, born(l.Birth))
			return
		}
		fmt.Fprintf(out, "  %s %s %s, evidence %s (%s, %s) %s\n", verb, l.Run, clock(l.From), clock(*l.To), signed(l.To.Sub(l.From)), why, born(l.Birth))
	}
	for _, l := range plan.Settled {
		if !all && !l.Named {
			hidden++
			continue
		}
		look("right", l, l.Why+", birth agrees")
	}
	for _, w := range lookReasons {
		for _, l := range looks[w] {
			if w != api.LookUsageOverStart && w != api.LookUsageNotInherited && !all && !l.Named {
				hidden++
				continue
			}
			look("look", l, w)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(out, "rows not shown: %d (--all prints them)\n", hidden)
	}
}

// startsRepair corrects the subagent runs whose start is earlier than their
// own events, but for one the birth time of its transcript under root says is
// right, those in keep and, without doubtful, the moves in doubt. A write needs expect, the id of the list a dry run
// printed, and stops on any other. The old values are on disk before the first
// write.
func startsRepair(ctx context.Context, home, brain, readTok, root string, keep []string, expect string, dry, all, doubtful bool, out io.Writer) error {
	var tok string
	var err error
	if dry {
		if tok, err = config.ReadSecret(readTok); err != nil {
			return fmt.Errorf("read token: %w", err)
		}
	} else if tok, err = operatorToken(home, "backfill --starts"); err != nil {
		return err
	} else if expect == "" {
		return errors.New("a write needs --expect: read the list of --dry-run first, its last line is the value")
	}
	c := &brainclient.Client{BaseURL: brain, Token: tok}
	res, err := c.RunStarts(ctx)
	if err != nil {
		return err
	}
	births, err := backfill.Births(root)
	if err != nil {
		return err
	}
	plan := backfill.PlanStarts(res, births, keep, doubtful)
	startsReport(res, plan, dry, all, out)
	if len(plan.Unknown) > 0 {
		return fmt.Errorf("--keep %s: no such row in the list, nothing written", strings.Join(plan.Unknown, ", "))
	}
	moves := make([]api.StartMove, len(plan.Moves))
	for i, f := range plan.Moves {
		moves[i] = api.StartMove{Run: f.Run, From: f.From, To: f.To}
	}
	if len(moves)+len(plan.Skipped) == 0 {
		return nil
	}
	if dry {
		fmt.Fprintln(out, startsNext(plan))
		return nil
	}
	if len(moves) == 0 {
		return fmt.Errorf("the list changed since it was read: %s", startsNext(plan))
	}
	if id := plan.ID(); id != expect {
		return fmt.Errorf("the list changed since it was read: it is %s, not %s; nothing written, read a new --dry-run (a write takes its --keep, --doubtful and --root too)", id, expect)
	}
	b, err := json.Marshal(startsUndo{moves})
	if err != nil {
		return err
	}
	undo := filepath.Join(home, "backfill", "starts-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json")
	if err := config.WriteSecret(undo, b); err != nil {
		return fmt.Errorf("undo file, nothing moved: %w", err)
	}
	fmt.Fprintf(out, "old values: %s\nundo: ultron backfill --starts --undo %s\n", undo, undo)
	return moveStarts(ctx, c, moves, out)
}

// startsNext is the last line of a dry run, the one a person copies.
func startsNext(plan backfill.StartPlan) string {
	doubt := "none doubtful"
	if n := len(plan.Skipped); n > 0 {
		doubt = fmt.Sprintf("%d doubtful left out, --doubtful writes them too", n)
	} else if plan.Doubtful > 0 {
		doubt = fmt.Sprintf("%d of them doubtful", plan.Doubtful)
	}
	if len(plan.Moves) == 0 {
		return "nothing to write (" + doubt + ")"
	}
	return fmt.Sprintf("to write %d moves (%s): the same command without --dry-run and with --expect %s", len(plan.Moves), doubt, plan.ID())
}

// startsCount is `ultron doctor --starts`. A count is no failure: a slow
// first call is early too, and only a fixable run is wrong.
func startsCount(ctx context.Context, home, brain string, out io.Writer) error {
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	res, err := (&brainclient.Client{BaseURL: brain, Token: tok}).RunStarts(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "starts: %d of %d subagent runs start more than 2 minutes before their first API call\n", res.Early, res.Runs)
	if n := len(res.Fixes); n > 0 {
		fmt.Fprintf(out, "starts: %d contradict their own events; `ultron backfill --starts --dry-run` checks them against their transcripts\n", n)
	}
	if n := len(res.Looks); n > 0 {
		fmt.Fprintf(out, "starts: %d are left to a person; `ultron backfill --starts --dry-run --all` lists them\n", n)
	}
	p := res.Predated
	fmt.Fprintf(out, "starts: older than their first event: %d sessions, %d main runs, %d projects\n", p.Sessions, p.MainRuns, p.Projects)
	return nil
}

// startsUndone puts back what a repair moved; a run whose start changed since
// is left alone.
func startsUndone(ctx context.Context, home, brain, path string, out io.Writer) error {
	tok, err := operatorToken(home, "backfill --starts --undo")
	if err != nil {
		return err
	}
	s, err := config.ReadSecret(path)
	if err != nil {
		return err
	}
	var u startsUndo
	if err := json.Unmarshal([]byte(s), &u); err != nil || len(u.Moves) == 0 {
		return errors.New(path + ": not an undo file of backfill --starts")
	}
	for i, m := range u.Moves {
		u.Moves[i].From, u.Moves[i].To = m.To, m.From
	}
	return moveStarts(ctx, &brainclient.Client{BaseURL: brain, Token: tok}, u.Moves, out)
}

func moveStarts(ctx context.Context, c *brainclient.Client, moves []api.StartMove, out io.Writer) error {
	asked, moved := len(moves), 0
	for len(moves) > 0 {
		n := min(len(moves), api.MaxStartMoves)
		m, err := c.MoveStarts(ctx, moves[:n])
		moved += m
		if err != nil {
			return fmt.Errorf("moved %d of %d: %w", moved, asked, err)
		}
		moves = moves[n:]
	}
	fmt.Fprintf(out, "moved=%d left=%d\n", moved, asked-moved)
	return nil
}
