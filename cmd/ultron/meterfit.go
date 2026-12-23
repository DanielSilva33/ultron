package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/DanielSilva33/ultron/internal/edge/meterfit"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// meterFitCheck is `ultron doctor --meter-fit`: it reads the plan meter's
// steps from the brain (agent token) and fits the meter's weights. The
// replicate draws are seeded, so the same data prints the same intervals.
// A refused fit still prints its counts, then fails.
func meterFitCheck(ctx context.Context, home, brain string, out io.Writer) error {
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	steps, err := (&brainclient.Client{BaseURL: brain, Token: tok}).MeterSteps(ctx)
	if err != nil {
		return err
	}
	rep := meterfit.Fit(steps, meterfit.Options{Seed: 1})
	rep.Print(out)
	if rep.Refused != "" {
		return errors.New("meter fit refused: too few usable windows")
	}
	return nil
}
