package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"

	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/eval/planted"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const harvestUsage = "usage: ultron harvest eval --set planted|FILE --engine fm|claude|fake|replay [--answers FILE] [--synthetic] [--limit N]\n       ultron harvest try [--limit N] [--brain URL]"

// claudeEvalCalls is all a measuring run may ask of the plan.
const claudeEvalCalls = 120

func harvestMain(args []string) error {
	if len(args) == 0 || args[0] != "eval" && args[0] != "try" {
		return errors.New(harvestUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if args[0] == "try" {
		home, err := config.Home()
		if err != nil {
			return err
		}
		u, err := user.Current() // as the fence resolves it
		if err != nil {
			return err
		}
		return harvestTry(ctx, home, u.HomeDir, filepath.Join(u.HomeDir, ".claude", "projects"), args[1:], os.Stdout)
	}
	return harvestEvalCmd(ctx, args[1:], os.Stdout)
}

// harvestEvalCmd measures an engine on turns whose answer is known. It
// writes to a scratch database only, and never to the brain.
func harvestEvalCmd(ctx context.Context, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("harvest eval", flag.ContinueOnError)
	setName := fl.String("set", "", "planted, or a file in the planted set's shape")
	name := fl.String("engine", "", "fm (the Mac's own model), claude (haiku, synthetic turns only), fake (the set's own answers) or replay (--answers)")
	answers := fl.String("answers", "", "replay: the rows file an earlier run of the same set left")
	synthetic := fl.Bool("synthetic", false, "claude: you say that every turn of FILE was made up; they leave this machine")
	limit := fl.Int("limit", 0, "the first N cases only")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *setName == "" || *name == "" || fl.NArg() > 0 || *limit < 0 || (*name == "replay") != (*answers != "") {
		return errors.New(harvestUsage)
	}
	set, err := harvest.Planted()
	if *setName != "planted" {
		var b []byte
		if b, err = os.ReadFile(*setName); err == nil {
			set, err = harvest.ReadPlanted(b)
		}
	}
	if err != nil {
		return err
	}
	o := planted.Options{Set: set, SetName: *setName, Name: *name, Limit: *limit}
	switch *name {
	case "fake":
		o.Engine = harvest.Fake{Set: set}
	case "fm":
		o.Engine, o.MaxInput = &harvest.Fm{}, harvest.FmInput
		if _, err := os.Stat(harvest.FmBin); err != nil {
			return fmt.Errorf("%w: the fm engine needs %s, the Mac's own model", harvest.ErrNoEngine, harvest.FmBin)
		}
	case "claude":
		// No fence stands around it yet: synthetic words only.
		if *setName != "planted" && !*synthetic {
			return errors.New("harvest eval: until it has its fence, the claude engine reads the planted set only, or a file you say is made up (--synthetic)")
		}
		if *setName != "planted" {
			fmt.Fprintf(out, "--synthetic: every turn of %s goes to the claude engine as made up, on your word\n", *setName)
		}
	case "replay":
		if o.Engine, err = planted.Answers(set, *answers); err != nil {
			return err
		}
	default:
		return errors.New(harvestUsage)
	}
	st, err := planted.Open(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	o.Dir, o.Register = st.Dir, planted.Register(st.Pool)
	if *name == "claude" {
		o.Engine = &harvest.Claude{Fence: func(_ string, argv ...string) []string { return argv }, Env: os.Environ(), Model: "haiku",
			Dir: st.Dir, Cap: claudeEvalCalls, Hold: func() error { return nil }}
	}
	rep, err := planted.Run(ctx, st.Svc, o)
	rep.Print(out)
	rows, ferr := os.CreateTemp("", "ultron-harvest-eval-*.json") // 0600
	if ferr == nil {
		ferr = errors.Join(rows.Close(), rep.Save(rows.Name()))
	}
	if ferr != nil {
		return errors.Join(err, ferr)
	}
	fmt.Fprintf(out, "rows, with their texts (mode 0600): %s\n", rows.Name())
	return err
}
