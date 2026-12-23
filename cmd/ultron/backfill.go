package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/edge/parity"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const backfillUsage = "usage: ultron backfill [--root DIR] [--session ID]... [--items] [--dry-run] [--brain URL] [--host H]\n       ultron backfill --starts (--dry-run | --expect ID) [--all] [--keep RUN]... [--doubtful] [--root DIR] [--brain URL]\n       ultron backfill --starts --undo FILE [--brain URL]"

func backfillMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return backfillCmd(ctx, home, args, os.Stdout)
}

// backfillClient ingests with the edge token and reads with a read-capable
// one: the edge class cannot read.
type backfillClient struct{ edge, read *brainclient.Client }

func (c backfillClient) Send(ctx context.Context, r api.IngestRequest) (api.IngestResponse, error) {
	return c.edge.Send(ctx, r)
}

func (c backfillClient) SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error) {
	return c.edge.SendUsage(ctx, rows)
}

func (c backfillClient) SessionRuns(ctx context.Context, s string) ([]api.AgentRun, error) {
	return c.read.SessionRuns(ctx, s)
}

func backfillCmd(ctx context.Context, home string, args []string, out io.Writer) error {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("backfill", flag.ContinueOnError)
	root := fl.String("root", filepath.Join(userHome, ".claude", "projects"), "Claude Code transcripts root")
	var sessions multiFlag
	fl.Var(&sessions, "session", "only this session id (repeatable)")
	items := fl.Bool("items", false, "only label the runs the brain holds without an item (its Agent call's description, else its worktree)")
	starts := fl.Bool("starts", false, "only correct the subagent runs whose stored start is earlier than their own events (operator token; a dry run reads with the read token)")
	all := fl.Bool("all", false, "with --starts: list every row, not only the widest and those that rest on a first call")
	var keep multiFlag
	fl.Var(&keep, "keep", "with --starts: list this run and never move its start (repeatable)")
	doubtful := fl.Bool("doubtful", false, "with --starts: move the doubtful starts too")
	expect := fl.String("expect", "", "with --starts: write only the list with this id, the one --dry-run printed last")
	undo := fl.String("undo", "", "with --starts: put back the starts this file holds")
	dry := fl.Bool("dry-run", false, "count what would be sent; contact no brain (--items and --starts still read it)")
	brain := brainFlag(fl)
	u, _ := config.LoadUser(home)
	host := fl.String("host", u.Host.Name, "host id (default: config.json host.name, else the hostname)")
	kind := fl.String("host-kind", or(u.Host.Kind, defaultHostKind()), "mac | homelab | cloud")
	edgeTok := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	readTok := fl.String("read-token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(backfillUsage)
	}
	if *starts || *all || *doubtful || len(keep) > 0 || *expect != "" || *undo != "" {
		if !*starts || *items || len(sessions) > 0 || (*dry || *all || *doubtful || len(keep) > 0 || *expect != "") && *undo != "" || *dry && *expect != "" {
			return errors.New(backfillUsage)
		}
		if err := brainclient.CheckURL(*brain); err != nil {
			return err
		}
		if *undo != "" {
			return startsUndone(ctx, home, *brain, *undo, out)
		}
		return startsRepair(ctx, home, *brain, *readTok, *root, keep, *expect, *dry, *all, *doubtful, out)
	}
	if *host == "" {
		if *host, err = os.Hostname(); err != nil {
			return err
		}
	}
	hc, err := config.LoadHook(home)
	if err != nil {
		return fmt.Errorf("tier policy: %w", err)
	}
	o := backfill.Options{Root: *root, Sessions: sessions, Roots: hc.Roots, Policy: hc.Policy, Host: *host, HostKind: *kind,
		DryRun: *dry, Items: *items, Log: slog.New(slog.NewJSONHandler(os.Stderr, nil))}
	if !*dry || *items {
		var et string // a dry run needs none
		if !*dry {
			if et, err = config.ReadSecret(*edgeTok); err != nil {
				return fmt.Errorf("edge token (run `ultron token init`): %w", err)
			}
		}
		rt, err := config.ReadSecret(*readTok)
		if err != nil {
			return fmt.Errorf("read token: %w", err)
		}
		o.Client = backfillClient{
			edge: &brainclient.Client{BaseURL: *brain, Token: et, Host: *host, HostKind: *kind, Backfill: true},
			read: &brainclient.Client{BaseURL: *brain, Token: rt},
		}
	}
	st, err := backfill.Backfill(ctx, o)
	if l := st.Labels; *items {
		fmt.Fprintf(out, "sessions=%d runs=%d description=%d worktree=%d none=%d orchestrator=%d labelled=%d unlinked=%d unknown=%d off=%d unreadable=%d sent=%d accepted=%d duplicate=%d rejected=%d dry_run=%t\n",
			st.Sessions, st.Runs, l.Description, l.Worktree, l.None, l.Orchestrator, l.Held, l.Unlinked, l.Unknown, st.Off, st.UnreadableRuns,
			st.Events, st.Accepted, st.Duplicate, st.Rejected, *dry)
		return err
	}
	fmt.Fprintf(out, "sessions=%d runs=%d off=%d captured=%d unreadable=%d events=%d accepted=%d duplicate=%d rejected=%d usage_rows=%d usage_new=%d dry_run=%t\n",
		st.Sessions, st.Runs, st.Off, st.Live, st.UnreadableRuns, st.Events, st.Accepted, st.Duplicate, st.Rejected,
		st.UsageRows, st.UsageAccepted, *dry)
	return err
}

// parityCheck tallies a session's transcripts on its own and compares the
// totals with the brain's runs; a field total off by more than 1% fails.
func parityCheck(ctx context.Context, home, root, brain, session string, out io.Writer) error {
	agents, err := parity.TallySession(root, session)
	if err != nil {
		return err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	runs, err := (&brainclient.Client{BaseURL: brain, Token: tok}).SessionRuns(ctx, session)
	if err != nil {
		return err
	}
	rep := parity.Compare(agents, runs)
	if err := rep.Write(out); err != nil {
		return err
	}
	if !rep.OK() {
		return errors.New("parity: totals differ by more than 1%")
	}
	return nil
}
