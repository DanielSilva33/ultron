package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const runsUsage = "usage: ultron runs [--live | --stale] [--project P] [--limit N] [--brain URL] [--token-file F]"

func runs(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return runsCmd(home, args, os.Stdout)
}

// runsCmd prints one page of runs from the read API, newest first. --stale
// lists what the reaper killed or will kill at its next pass.
func runsCmd(home string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("runs", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	var q brainclient.RunsQuery
	fl.BoolVar(&q.Live, "live", false, "only runs active within the live window")
	fl.BoolVar(&q.Stale, "stale", false, "only killed runs, or running ones past the reaper threshold")
	fl.StringVar(&q.Project, "project", "", "only this project")
	fl.IntVar(&q.Limit, "limit", 0, "page size (brain default 50, max 200)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 || q.Live && q.Stale {
		return errors.New(runsUsage)
	}
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rs, err := (&brainclient.Client{BaseURL: *brain, Token: tok}).ListRuns(ctx, q)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tPROJECT\tAGENT\tSTATUS\tDENIED\tMODEL\tITEM\tSTARTED\tLAST SEEN")
	for _, r := range rs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", r.ID, r.ProjectSlug, r.Agent, r.Status, r.ToolDenied,
			deref(r.Model), deref(r.Item), stamp(r.StartedAt), stamp(r.LastSeen))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, r := range rs {
		if n := r.CtxNotice; n != nil {
			fmt.Fprintf(out, "%s  %s\n", stamp(n.At), domain.CtxNoticeText(r.SessionID, n.CtxTokens, n.Threshold))
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}
