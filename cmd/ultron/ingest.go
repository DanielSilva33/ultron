package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// ingest replays spool files from byte 0. The brain dedups by event id, so a
// replay is harmless; the cursor never moves back.
func ingest(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("ingest", flag.ContinueOnError)
	brain := brainFlag(fl)
	// config.json names this host; without one, the hostname and OS decide.
	u, _ := config.LoadUser(home)
	host := fl.String("host", u.Host.Name, "host id (default: config.json host.name, else the hostname)")
	kind := fl.String("host-kind", or(u.Host.Kind, defaultHostKind()), "mac | homelab | cloud")
	tokenFile := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() == 0 {
		return errors.New("usage: ultron ingest [flags] SPOOL_FILE...")
	}
	if *host == "" {
		h, err := os.Hostname()
		if err != nil {
			return err
		}
		*host = h
	}
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := &brainclient.Client{BaseURL: *brain, Token: tok, Host: *host, HostKind: *kind}
	for _, f := range fl.Args() {
		st, err := c.ShipFile(ctx, f, 0)
		fmt.Printf("%s: batches=%d lines=%d accepted=%d duplicate=%d rejected=%d cursor=%d\n",
			f, st.Batches, st.Lines, st.Accepted, st.Duplicate, st.Rejected, st.Cursor)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
	}
	return nil
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
