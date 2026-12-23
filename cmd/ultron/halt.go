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

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

const haltUsage = "usage: ultron halt [--hard] [--reason TEXT] | ultron resume"

func haltMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return haltCmd(home, args, time.Now(), os.Stdout)
}

// haltScope is printed where the operator sets or reads the switch.
const haltScope = `A halt refuses NEW agents in every project on this Mac, Explore included, except projects set to off and sessions run with ULTRON_OFF=1, and turns every session brief into one line.
It stops nothing that runs. A message to a working agent passes; send it to the agent's name. By id it is refused when Ultron lists the agent as finished: one woken by name that has no event yet, or one closed while it still worked.
A message that wakes a finished agent passes too when Ultron cannot tell: sent to a name, or while its state is missing.
To lift it run "ultron resume" (operator token); with the token lost, delete the file $ULTRON_HOME/halt.
`

// haltCmd sets or clears the halt switch: a file in the home, so it works
// with the brain and the edge agent down. While it is set, the session
// brief is one line that says so and the hook refuses every new agent (haltScope says what it does not).
// Both directions are the human's: an agent that could halt could
// also stall every project.
func haltCmd(home string, args []string, now time.Time, out io.Writer) error {
	fl := flag.NewFlagSet("halt", flag.ContinueOnError)
	clear := fl.Bool("clear", false, "remove the halt switch (same as `ultron resume`)")
	reason := fl.String("reason", "", "why, one line")
	hard := fl.Bool("hard", false, "also kill what `ultron lane run` started, its executor included")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if (*clear || *reason != "") && fl.NArg() > 0 || *clear && (*reason != "" || *hard) {
		return errors.New(haltUsage)
	}
	if _, err := operatorToken(home, "halt"); err != nil {
		return err
	}
	store := sessionfile.Store{Home: home}
	if *clear {
		was, err := store.ClearHalt()
		if err != nil {
			return err
		}
		if !was {
			fmt.Fprintln(out, "not halted")
			return nil
		}
		fmt.Fprintln(out, "halt cleared: new agents may start again in every project it held, and the next session start gets the brief again")
		return nil
	}
	h, err := store.SetHalt(now, or(*reason, strings.Join(fl.Args(), " ")))
	if err != nil && *hard { // a full disk keeps no session alive
		return errors.Join(fmt.Errorf("the halt is NOT set, so launchd starts a service again within a minute: ultron lane service stop PROJECT: %w", err),
			haltLanes(context.Background(), home, out))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "halted at %s (%s)\n"+haltScope,
		h.At.Format(time.RFC3339), or(h.Reason, "no reason given"))
	if *hard {
		fmt.Fprintln(out, "--hard: what the lane runs is killed now, its executors included. After `ultron resume`, start `ultron lane run` again.")
		return haltLanes(context.Background(), home, out)
	}
	fmt.Fprintln(out, "A lane session that runs goes on to its end: \"ultron halt --hard\" kills it.")
	return nil
}
