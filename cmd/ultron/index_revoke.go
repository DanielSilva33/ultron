package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// revokeRoots writes what is left of the list when discovery stopped at a
// folder it cannot read. The count is all it prints: a name may be denied.
func revokeRoots(home string, known, standing []config.IndexRoot) error {
	n := len(known) - len(standing)
	if n == 0 {
		return nil
	}
	if _, err := config.WriteIndexRoots(config.IndexRootsPath(home), config.Index{Roots: standing}); err != nil {
		return fmt.Errorf("index roots: %w", err)
	}
	fmt.Printf("revoked: roots=%d (disabled, denied or opted out since the last run)\n", n)
	return nil
}

// purgeUnseen is --purge for that run. Nothing was looked for, so a name in
// enable that nothing excludes counts as enabled.
func purgeUnseen(brain, tokenFile, name string, x config.Index, got discover.Found) error {
	is := func(r config.IndexRoot) bool { return strings.EqualFold(r.Name, name) }
	listed := func(r config.IndexRoot) bool { return is(r) && !docindex.Denied(r.Root, docindex.DenyList(x.Deny)) }
	if slices.ContainsFunc(x.Roots, listed) || slices.ContainsFunc(got.Standing, is) ||
		slices.ContainsFunc(got.Missing, func(n string) bool { return strings.EqualFold(n, name) }) {
		return fmt.Errorf("--purge: root %q is still enabled; take it out of index.roots or index.discover.enable first", name)
	}
	return purgeRoot(brain, tokenFile, name)
}

// purgeRoot empties one root the roots file no longer lists.
func purgeRoot(brain, tokenFile, name string) error {
	tok, err := edgeToken(tokenFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	n, err := docindex.Purge(ctx, &brainclient.Client{BaseURL: brain, Token: tok}, name)
	fmt.Println(docindex.Printable(name, fmt.Sprintf("purged: root=%s docs=%d", name, n)))
	return err
}

func edgeToken(file string) (string, error) {
	tok, err := config.ReadSecret(file)
	if err != nil {
		return "", fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	return tok, nil
}
