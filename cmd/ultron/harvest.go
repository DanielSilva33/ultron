package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// harvestLeaves is what the owner agrees to with the switch, and with a try.
const harvestLeaves = "With this on, every 15 minutes what you typed in the main sessions of Claude Code, in the projects you allow, leaves this Mac for Anthropic's API (api.anthropic.com), " +
	"with the date of each of your turns and the agent's last paragraph before it, the project's name, and the id, kind and title of up to 40 active memories (the project's and the global ones). " +
	"Large pastes and turns with a detected secret stay out, but a short paste of plain text, or a secret the detector does not know, can go along."

// harvestLoop reads config.json before every pass: off, a halt, or a build
// with no engine means no transcript is opened.
func harvestLoop(home, userHome, transcripts string, brain harvest.Brain, spend func(harvest.Usage), log *slog.Logger) *turns.Loop {
	h := &harvest.Harvester{Brain: brain, Dir: config.HarvestDir(home), Log: log}
	pass := harvest.Pass(h, transcripts, config.TurnsDir(home), turnPass(home, transcripts, "", nil).Gate)
	told := false
	return &turns.Loop{Pass: pass, Gap: harvest.Every, Tick: harvest.Every, Poll: 5 * time.Second, Log: log.With("loop", "harvest"),
		Enabled: func() (bool, error) {
			if err := pruneTries(home, time.Now()); err != nil {
				log.Error("harvest_tries", "err", err.Error())
			}
			if err := sweepCalls(userHome, time.Now()); err != nil {
				log.Error("harvest_sweep", "err", err.Error())
			}
			u, err := config.LoadUser(home)
			if err != nil {
				return false, errors.New("config.json cannot be read")
			}
			c, err := u.HarvestConfig()
			if err != nil || !c.Enabled {
				told = told && err != nil // off, and on again, is said again
				return false, err
			}
			if governor.ReadHalt(home) != nil {
				return false, errors.New("harvest: ultron is halted") // an error, not off: off would forget since when it is on
			}
			if h.Engine, err = harvestEngine(home, userHome, c, spend); err != nil {
				return false, err
			}
			if !told {
				told = true
				log.Warn("harvest_on", "leaves", harvestLeaves)
			}
			return true, nil
		}}
}

// undoRun is `ultron memory undo [batch]`: with no batch it lists them.
func undoRun(ctx context.Context, home string, args []string, out io.Writer) error {
	batch := ""
	if len(args) > 0 && domain.ValidHarvestBatch(args[0]) {
		batch, args = args[0], args[1:]
	}
	fl := flag.NewFlagSet("memory undo", flag.ContinueOnError)
	brain := brainFlag(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New("memory undo: want no argument, or one batch id of 12 hex digits")
	}
	c := &brainclient.Client{BaseURL: *brain}
	var err error
	if batch == "" {
		if c.Token, err = config.ReadSecret(agentTokenFile(home)); err != nil {
			return err
		}
		bs, err := c.HarvestBatches(ctx)
		if err != nil {
			return err
		}
		if len(bs.Batches) == 0 {
			fmt.Fprintln(out, "no batch: nothing was harvested")
			return nil
		}
		for _, b := range bs.Batches {
			fmt.Fprintf(out, "%s  %s  %-24s rows=%d active=%d turns=%d session=%s\n", b.ID, b.At.UTC().Format(time.RFC3339), b.Project, b.Stored, b.Active, b.Turns, b.Session)
		}
		fmt.Fprintln(out, "take one back with: ultron memory undo <batch>")
		return nil
	}
	if c.Token, err = operatorToken(home, "memory undo"); err != nil {
		return err
	}
	res, err := c.UndoBatch(ctx, batch)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "batch %s: retired=%d already-closed=%d\n", res.Batch, res.Retired, res.Left)
	return nil
}
