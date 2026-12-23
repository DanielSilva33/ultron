package gate

import (
	"context"
	"fmt"
	"slices"

	"github.com/DanielSilva33/ultron/internal/domain"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
)

// MainResult is what one posted main gate did. Signal is what a red one
// counted and filed, nil when this post raised nothing.
type MainResult struct {
	Outcome domain.GateOutcome
	Fresh   bool
	Signal  *signalsvc.Result
}

// MainState is what the gate CLI reads before a run on main: the verdict
// each check already has at the sha, and the names a post may carry.
type MainState struct {
	Outcomes map[string]domain.GateOutcome
	Checks   []string
}

// MainStatus refuses a project no session worked in, before the edge spends
// a run on it.
func (s Service) MainStatus(ctx context.Context, by domain.Class, project, sha string) (st MainState, err error) {
	if !by.Allows(domain.CapGate) {
		return st, fmt.Errorf("%w: gate results are not the %s's to read", domain.ErrItemForbidden, by)
	}
	if !domain.IsItemProject(project) || !domain.IsSHA(sha) {
		return st, fmt.Errorf("%w: want a project and the 40 hex digits of main's tip", domain.ErrItemInvalid)
	}
	err = s.Store.WriteMainGate(ctx, func(tx domain.MainGateTx) error {
		if err := known(ctx, tx, project); err != nil {
			return err
		}
		if st.Outcomes, err = tx.MainGatesAt(ctx, project, sha); err != nil {
			return err
		}
		st.Checks, err = mainChecks(ctx, tx, project)
		return err
	})
	if err != nil {
		return MainState{}, err
	}
	return st, nil
}

// RecordMain stores a gate run on main. The first red at a sha raises the
// gate-red-main signal with the trust of the token that posted it: the brain
// saw no run. A green closes nothing; it ends the hold of the reds before it,
// and lets the check file again after the operator dropped its item. The
// brain knows no commit order: a first red at a sha counts as newer than
// every verdict it already has.
func (s Service) RecordMain(ctx context.Context, by domain.Class, g domain.MainGate) (res MainResult, err error) {
	if !by.Allows(domain.CapGate) {
		return res, fmt.Errorf("%w: a gate result is not the %s's to post", domain.ErrItemForbidden, by)
	}
	g.At, g.Tail = s.now(), redact(g.Tail)
	if err = g.Valid(); err != nil {
		return res, err
	}
	obs := g.Signal()
	rule, err := obs.Check("", true)
	if err != nil {
		return res, err
	}
	err = s.Store.WriteMainGate(ctx, func(tx domain.MainGateTx) error {
		if err := known(ctx, tx, g.Project); err != nil {
			return err
		}
		// The name becomes a signal's fingerprint: an invented one would file
		// an item of its own.
		names, err := mainChecks(ctx, tx, g.Project)
		if err != nil {
			return err
		}
		if !slices.Contains(names, g.CheckName) {
			return fmt.Errorf("%w: no item gate of %s had a check %q: gate an item with it first, or post as %q", domain.ErrItemInvalid, g.Project, g.CheckName, domain.MainGateCheck)
		}
		if res.Outcome, res.Fresh, err = tx.RecordMainGate(ctx, g); err != nil {
			return err
		}
		switch {
		case !res.Fresh && res.Outcome == domain.GateRed:
			// Counted once, but it may have found no room for its item.
			res.Signal, err = signalsvc.Again(ctx, tx, rule, g.At, obs)
			return err
		case !res.Fresh:
			return nil
		case res.Outcome == domain.GateGreen:
			// The red that waited for room is over: posted again, by an old
			// clone say, it must not file for a healthy main.
			return tx.ClearHold(ctx, obs)
		case res.Outcome != domain.GateRed:
			return nil
		}
		// Before the count moves last_seen: a green since the last red makes
		// this one another break, also when the drop came after that green.
		if err := tx.Rearm(ctx, obs); err != nil {
			return err
		}
		sig, err := signalsvc.Observe(ctx, tx, rule, string(by), g.At, obs)
		res.Signal = &sig
		return err
	})
	if err != nil {
		return MainResult{}, err
	}
	return res, nil
}

// mainChecks lists the names a main gate of project may carry.
func mainChecks(ctx context.Context, tx domain.MainGateTx, project string) ([]string, error) {
	names, err := tx.GateChecks(ctx, project)
	if err != nil || slices.Contains(names, domain.MainGateCheck) {
		return names, err
	}
	return append(names, domain.MainGateCheck), nil
}

func known(ctx context.Context, tx domain.MainGateTx, project string) error {
	ok, err := tx.ProjectKnown(ctx, project)
	if err == nil && !ok {
		err = fmt.Errorf("%w: project %q is not known", domain.ErrItemInvalid, project)
	}
	return err
}
