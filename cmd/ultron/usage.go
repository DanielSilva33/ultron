package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/migrations"
)

// usageCmd holds brain-side usage verbs. They run in the brain's context
// (its env and database role, like migrate), never over HTTP: the brain has
// no admin capability to put a write like this behind.
func usageCmd(args []string) error {
	if len(args) == 0 || args[0] != "reset-ctx" {
		return errors.New("usage: ultron usage reset-ctx --harness VERSION [--dry-run]")
	}
	fl := flag.NewFlagSet("usage reset-ctx", flag.ContinueOnError)
	harness := fl.String("harness", "", "reset the ctx of the rows computed under this exact harness version")
	dry := fl.Bool("dry-run", false, "print the rows that would reset, by ctx_method; write nothing")
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() > 0 || !domain.ValidHarnessVersion(*harness) {
		return errors.New("usage: ultron usage reset-ctx --harness VERSION [--dry-run]")
	}
	cfg, err := config.LoadBrain(os.Getenv)
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := open(ctx, cfg.DatabaseURL, cfg.DatabasePasswordFile)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.CheckSchema(ctx, pool, migrations.FS); err != nil {
		return err
	}
	n, err := postgres.Projector{Pool: pool}.ResetCtx(ctx, *harness, *dry)
	if err != nil {
		return err
	}
	printReset(os.Stdout, *harness, *dry, n)
	return nil
}

func printReset(out io.Writer, harness string, dry bool, n map[string]int64) {
	verb := "reset"
	if dry {
		verb = "would reset"
	}
	var total int64
	for _, m := range slices.Sorted(maps.Keys(n)) {
		total += n[m]
		fmt.Fprintf(out, "%s %s=%d\n", verb, m, n[m])
	}
	fmt.Fprintf(out, "%s %d rows of harness %s", verb, total, harness)
	if !dry && total > 0 {
		fmt.Fprint(out, "; re-ship with `ultron backfill --session ID`")
	}
	fmt.Fprintln(out)
}
