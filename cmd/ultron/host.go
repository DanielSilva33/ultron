package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/host"
)

const hostPoll = 20 * time.Second

func hostMain(args []string) error {
	ctx, stop := signalContext()
	defer stop()
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	read := func(ctx context.Context) host.Sample { return host.Read(ctx, userHome) }
	return hostCmd(ctx, args, read, newWaiter(hostPoll, os.Stdout, os.Stderr))
}

func hostCmd(ctx context.Context, args []string, read func(context.Context) host.Sample, w *waiter) error {
	wait := len(args) > 0 && args[0] == "wait"
	if wait {
		args = args[1:]
	}
	b := host.DefaultBounds()
	fl := flag.NewFlagSet("host", flag.ContinueOnError)
	fl.Float64Var(&b.PressureSwapGB, "pressure-swap", b.PressureSwapGB, "GB of swap with which a memory warning counts")
	fl.Float64Var(&b.SwapGB, "swap", b.SwapGB, "GB of swap in use")
	fl.Float64Var(&b.LoadPerCore, "load", b.LoadPerCore, "5-minute load average for each core")
	fl.IntVar(&b.SpeedPct, "heat", b.SpeedPct, "strain when heat holds the CPU under this percent of its speed")
	fl.Float64Var(&b.DiskGB, "disk", b.DiskGB, "strain when fewer GB than this are free")
	fl.DurationVar(&b.CriticalFor, "critical-for", b.CriticalFor, "how long critical memory has to hold")
	fl.DurationVar(&b.PressureFor, "pressure-for", b.PressureFor, "how long a memory warning with swap has to hold")
	fl.DurationVar(&b.SwapFor, "swap-for", b.SwapFor, "how long the swap has to hold")
	fl.DurationVar(&b.LoadFor, "load-for", b.LoadFor, "how long the load has to hold")
	fl.DurationVar(&b.HeatFor, "heat-for", b.HeatFor, "how long the heat has to hold")
	fl.DurationVar(&b.DiskFor, "disk-for", b.DiskFor, "how long the full disk has to hold")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New("usage: ultron host [wait] [--swap GB] [--load N] [--disk GB] ... (-h lists every bound)")
	}
	if !wait {
		return printHost(w.out, host.Checks(read(ctx), b))
	}
	return w.until(ctx, hostHolds(func() []host.Check { return host.Checks(read(ctx), b) }, w.errw))
}

func printHost(out io.Writer, cs []host.Check) error {
	known := 0
	for _, c := range cs {
		state := "ok  "
		switch {
		case c.Err != nil:
			state = "?   "
		case c.Over:
			state = "OVER"
		}
		if c.Err == nil {
			known++
		}
		hold := ""
		if c.For > 0 {
			hold = " for " + span(c.For)
		}
		fmt.Fprintf(out, "%s  %-15s  %-32s  bound: %s%s\n", state, c.Name, c.Value, c.Bound, hold)
	}
	if known == 0 {
		return errors.New("nothing about this host could be read")
	}
	return nil
}

func hostHolds(look func() []host.Check, errw io.Writer) func(time.Time) (string, string, error) {
	var holds host.Holds
	unknown := map[string]bool{}
	return func(now time.Time) (string, string, error) {
		cs := look()
		if c, ok := holds.Look(cs, now); ok {
			held := ""
			if c.For > 0 {
				held = " for " + span(c.For)
			}
			return fmt.Sprintf("%s: %s, the bound is %s%s", c.Name, c.Value, c.Bound, held), "", nil
		}
		var state []string
		known := 0
		for _, c := range cs {
			if c.Err == nil {
				known++
			} else if !unknown[c.Name] {
				fmt.Fprintf(errw, "%s %s %s: not watched until it is back\n", now.Format("15:04"), c.Name, c.Value)
			}
			unknown[c.Name] = c.Err != nil
			state = append(state, c.Name+" "+c.Value)
		}
		if known == 0 {
			return "", "", errors.New("nothing about this host can be read: " + strings.Join(state, "; "))
		}
		return "", strings.Join(state, "; "), nil
	}
}
