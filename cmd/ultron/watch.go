package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

var watchEvery = 30 * time.Second // a variable so that a test need not wait

// runWatch starts the previous binary on the watch and waits for it. The
// child writes to out itself and gets no kill, only the Ctrl-C passed on: it
// outlives an install killed under it.
func runWatch(ctx context.Context, bin string, args []string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the new version is current, but nothing watches it: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("the watch did not end green, see above: %w", err)
	}
	return nil
}

func watchMain(args []string) error {
	ctx, stop := untilStopped()
	defer stop()
	return watchCmd(ctx, args, launchctl, os.Stdout)
}

// watchCmd is what `install --watch` runs with the previous binary. Like
// rollback it asks for no token.
func watchCmd(ctx context.Context, args []string, launchctl func(...string) error, out io.Writer) error {
	fl := flag.NewFlagSet("watch", flag.ContinueOnError)
	expect := fl.String("expect", "", "the version just installed")
	dur := fl.Duration("for", 30*time.Minute, "how long")
	every := fl.Duration("every", watchEvery, "time between two checks")
	since := fl.String("since", "", "the time of the swap, RFC 3339 (default now)")
	probe := fl.Bool("probe", false, "exit 0: this binary can watch")
	lf := addLayoutFlags(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *probe {
		return nil
	}
	if fl.NArg() > 0 || *expect == "" || *dur <= 0 || *every <= 0 {
		return errors.New("watch: needs --expect VERSION, and no other argument (`ultron install --watch 30m` runs it)")
	}
	swapped := time.Now()
	if *since != "" {
		var err error
		if swapped, err = time.Parse(time.RFC3339Nano, *since); err != nil {
			return err
		}
	}
	l, restart, err := lf.layout(launchctl, out)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if me, err := os.Stat(self); err == nil {
		if it, err := os.Stat(l.Binary(*expect)); err == nil && os.SameFile(me, it) {
			return errors.New("watch: a version cannot watch itself, run the previous binary")
		}
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	w := install.Watch{Layout: l, Expect: *expect, For: *dur, Every: *every, Since: swapped, Spool: config.SpoolDir(home),
		Checker: install.Checker{Setup: writeFixtureConfig, Bench: installBench, Current: self, Out: out}, Restart: restart, Out: out}
	if restart != nil && launchctl("print", agentServiceTarget(home)) == nil {
		w.Cursor = brainCursor(home)
	} else {
		fmt.Fprintln(out, "no agent daemon runs from here: the spool's draining is not checked")
	}
	return w.Run(ctx)
}

// brainCursor asks the brain as the agent daemon does.
func brainCursor(home string) func(context.Context, string, int64) (int64, error) {
	return func(ctx context.Context, file string, size int64) (int64, error) {
		tok, err := config.ReadSecret(config.TokenPath(home, domain.ClassEdge))
		if err != nil {
			return 0, err
		}
		u, err := config.LoadUser(home)
		if err != nil {
			return 0, err
		}
		host := u.Host.Name
		if host == "" {
			if host, err = os.Hostname(); err != nil {
				return 0, err
			}
		}
		c := &brainclient.Client{BaseURL: brainURL(), Token: tok,
			Host: host, HostKind: or(u.Host.Kind, defaultHostKind()), HTTP: &http.Client{Timeout: 10 * time.Second}}
		return c.Cursor(ctx, file, size)
	}
}
