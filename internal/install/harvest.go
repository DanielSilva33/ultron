package install

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const harvestVar = "ULTRON_HARVEST"

// harvestLine is the brain's harvest switch in a compose file. The variable
// of the shell comes before the value that is written there.
var harvestLine = regexp.MustCompile(`(\n +ULTRON_HARVEST: \$\{ULTRON_HARVEST:-)(on|off)(\})`)

// setHarvest gives a compose file, a kept one too, the switch of p. A version
// from before the switch has no such line and stays as it is.
func setHarvest(file string, p config.Place) string {
	return harvestLine.ReplaceAllString(file, "${1}"+or(p.Harvest, "off")+"${3}")
}

// harvestFormat prints the switch of a container and no other variable.
const harvestFormat = `{{range .Config.Env}}{{if eq . "ULTRON_HARVEST=on"}}on{{else if eq . "ULTRON_HARVEST=off"}}off{{end}}{{end}}`

// harvestWish is what the key and the variable of this shell say now.
type harvestWish struct{ want, who string }

func (b Brain) harvestWish() (harvestWish, error) {
	key, env := b.place().Harvest, os.Getenv(harvestVar)
	keyIs := "brain.harvest is " + or(key, "not set")
	switch {
	case env == "on" || env == "off":
		return harvestWish{env, harvestVar + " of this shell, for this start only: " + keyIs}, nil
	case env != "":
		return harvestWish{}, fmt.Errorf("%s is %q in this shell, want on or off", harvestVar, env)
	case key == "":
		return harvestWish{"off", keyIs}, nil
	}
	return harvestWish{key, "brain.harvest"}, nil
}

// harvestRuns is the switch the brain's container has, "" when it was made
// without one: such a brain has it off.
func (b Brain) harvestRuns(ctx context.Context) (string, error) {
	runs, err := b.Docker(ctx, "container", "inspect", "--format", harvestFormat, b.container("brain"))
	if err == nil && runs != "" && runs != "on" && runs != "off" {
		err = fmt.Errorf("docker says %q", runs)
	}
	if err != nil {
		return "", fmt.Errorf("whether %s has the harvest on cannot be read: %w", b.container("brain"), err)
	}
	return runs, nil
}

// harvestMoves reports whether the brain that is there has to be started
// again for w, whoever gave it the switch it has.
func (b Brain) harvestMoves(ctx context.Context, w harvestWish) (bool, error) {
	runs, err := b.harvestRuns(ctx)
	if err != nil {
		return false, fmt.Errorf("nothing was touched: %w", err)
	}
	if runs = or(runs, "off"); runs != w.want {
		fmt.Fprintf(b.Out, "the brain has the harvest %s; asked for is harvest: %s (%s)\n", runs, w.want, w.who)
		return true, nil
	}
	if !b.Yes {
		fmt.Fprintf(b.Out, "harvest: %s (%s)\n", runs, w.who)
	}
	return false, nil
}

// HarvestDrift is how the switch of the brain that is there differs from what
// the key and the variable ask for now, "" where it does not. mend is the start
// that gives this brain what they ask for, also where nothing differs yet.
func (b Brain) HarvestDrift(ctx context.Context) (what, mend string, err error) {
	w, werr := b.harvestWish()
	runs, err := b.harvestRuns(ctx)
	mend = b.ultron() + " brain up"
	if err == nil && runs == "" { // its compose file has no switch to set
		mend = b.ultron() + " install --brain --from <the ultron repository> --yes"
	}
	if err = cmp.Or(werr, err); err != nil || or(runs, "off") == w.want {
		return "", mend, err
	}
	return fmt.Sprintf("the brain has the harvest %s, and asked for is %s (%s)", or(runs, "off"), w.want, w.who), mend, nil
}

// harvestIs ends a start, one that failed too: it prints the switch the
// container has now, never the wish. A brain that has a switch and not the one
// of w is an error; only one that has it on is to be stopped, since what is
// typed goes on being read.
func (b Brain) harvestIs(ctx context.Context, w harvestWish, failed error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	runs, err := b.harvestRuns(ctx)
	switch {
	case err != nil && failed != nil: // there may be no container
		return failed
	case err != nil:
		return fmt.Errorf("the brain runs, but %w", err)
	case or(runs, "off") == w.want:
		fmt.Fprintf(b.Out, "harvest: %s (%s)\n", w.want, w.who)
	case runs == "":
		fmt.Fprintf(b.Out, "harvest: off, though on was asked for (%s): this brain was started from a compose file from before the switch, `%s install --brain --from <the ultron repository> --yes` puts in one that has it\n", w.who, b.ultron())
	default:
		verb, does := "down", "stops it"
		if runs != "on" {
			verb, does = "up", "starts it again with it on"
		}
		return errors.Join(failed, fmt.Errorf("the brain has the harvest %s, and asked for is %s (%s): `%s brain %s` %s", runs, w.want, w.who, b.ultron(), verb, does))
	}
	return failed
}

// harvestBack gives the version an install goes back to the switch of now.
func (b Brain) harvestBack(name string) error {
	file, err := os.ReadFile(b.composeFile(name))
	if err != nil {
		return err
	}
	if set := setHarvest(string(file), b.place()); set != string(file) {
		return writeCompose(b.composeFile(name), set)
	}
	return nil
}
