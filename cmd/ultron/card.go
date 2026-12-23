package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const cardUsage = "usage: ultron card <run> [--cwd DIR] [--no-snapshot] [--brain URL] [--token-file F]"

const pruneUsage = "usage: ultron card prune [--older-than DUR] [--dry-run] [--cwd DIR] [--brain URL] [--token-file F] [--read-token-file F]"

func cardMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return cardCmd(home, args, os.Stdout)
}

// cardCmd prints a run's resume card. Flags may follow the run id.
func cardCmd(home string, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "prune" {
		return pruneCmd(home, args[1:], out)
	}
	fl := flag.NewFlagSet("card", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	var o card.Options
	fl.StringVar(&o.Cwd, "cwd", "", "worktree to read, instead of the run's recorded cwd")
	fl.BoolVar(&o.NoSnapshot, "no-snapshot", false, "do not write refs/wip/<run>")
	if err := fl.Parse(args); err != nil {
		return err
	}
	run := fl.Arg(0)
	if err := fl.Parse(fl.Args()[min(1, fl.NArg()):]); err != nil {
		return err
	}
	if run == "" || fl.NArg() > 0 {
		return errors.New(cardUsage)
	}
	if o.Cwd != "" {
		abs, err := filepath.Abs(o.Cwd)
		if err != nil {
			return err
		}
		o.Cwd = abs
	}
	o.Local = localHost(home)
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	o.Now = time.Now()
	s, err := card.Build(ctx, &brainclient.Client{BaseURL: *brain, Token: tok}, run, o)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, s)
	return err
}

// localHost is this host as the hook sees it. No config means no roots:
// every cwd, --cwd included, is refused.
func localHost(home string) card.Local {
	var l card.Local
	l.Host, _ = os.Hostname()
	if hc, err := config.LoadHook(home); err == nil {
		l.Roots, l.Policy = hc.Roots, hc.Policy
		if hc.Host.Name != "" {
			l.Host = hc.Host.Name
		}
	}
	return l
}

// pruneCmd deletes the refs/wip/<run> refs of --cwd's repository (the
// current folder by default) whose run ended over --older-than ago.
func pruneCmd(home string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("card prune", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", operatorTokenFile(home), "operator token file (the local gate of the prune)")
	readTok := fl.String("read-token-file", agentTokenFile(home), "read-capable token file for the brain (default: the agent token)")
	age := fl.String("older-than", "7d", "prune runs that ended longer ago than this (Go duration or Nd)")
	var o card.PruneOptions
	fl.StringVar(&o.Cwd, "cwd", ".", "work tree whose refs/wip/* are pruned")
	fl.BoolVar(&o.DryRun, "dry-run", false, "print what would be removed, remove nothing")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(pruneUsage)
	}
	var err error
	if o.OlderThan, err = parseAge(*age); err != nil {
		return err
	}
	if o.Cwd, err = filepath.Abs(o.Cwd); err != nil {
		return err
	}
	o.Local = localHost(home)
	if _, err := operatorTokenFrom(home, *tokenFile, "card prune"); err != nil {
		return err
	}
	// The brain call is a CapRead GET: the operator token stays off the wire.
	tok, err := config.ReadSecret(*readTok)
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	o.Now = time.Now()
	return card.Prune(ctx, &brainclient.Client{BaseURL: *brain, Token: tok}, o, out)
}

// parseAge is a positive Go duration, or a whole number of days ("7d").
func parseAge(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		var days int
		if _, err = fmt.Sscanf(n, "%d", &days); err == nil && fmt.Sprint(days) == n {
			d = time.Duration(days) * 24 * time.Hour
		} else {
			err = errors.New("bad days")
		}
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--older-than %q: want a positive duration like 7d or 36h", s)
	}
	return d, nil
}
