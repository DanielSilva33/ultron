package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/limits"
	"github.com/DanielSilva33/ultron/internal/edge/shipper"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	usageadapter "github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// agent is the edge daemon: it ships the spool, transcript usage and plan
// limits to the brain and runs the memory checks until SIGTERM. launchd keeps it running (deploy/launchd).
func agent(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("agent", flag.ContinueOnError)
	brain := brainFlag(fl)
	// config.json names this host, as for ingest; without one, the hostname and OS decide.
	u, _ := config.LoadUser(home)
	host := fl.String("host", u.Host.Name, "host id (default: config.json host.name, else the hostname)")
	kind := fl.String("host-kind", or(u.Host.Kind, defaultHostKind()), "mac | homelab | cloud")
	tokenFile := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	spoolDir := fl.String("spool", config.SpoolDir(home), "spool directory")
	transcripts := fl.String("transcripts", filepath.Join(userHome, ".claude", "projects"), "Claude Code transcripts root; empty disables usage")
	state := fl.String("state", filepath.Join(home, "state", "usage-cursors.json"), "transcript cursor file")
	sig := fl.String("signal", checksBoard, "project a failing check is reported to as a signal, or when the brain does not know it one it does; a lane's goes to its own project; empty only logs both")
	debug := fl.Bool("debug", false, "log every shipped batch")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *host == "" {
		if *host, err = os.Hostname(); err != nil {
			return err
		}
	}
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	stopped, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(stopped)
	defer cancel()
	c := &brainclient.Client{BaseURL: *brain, Token: tok, Host: *host, HostKind: *kind,
		HTTP: &http.Client{Timeout: 10 * time.Second}}
	log.Info("agent_started", "version", build().Version, "brain", *brain, "usage", *transcripts != "")

	var wg sync.WaitGroup
	var once sync.Once // the first half that fails names the error
	var failed error
	run := func(f func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := f(ctx)
			if err != nil {
				once.Do(func() { failed = err })
				cancel() // one half failing stops the other: launchd restarts both
			}
		}()
	}
	run((&shipper.Shipper{Dir: *spoolDir, Client: c, Log: log, RefusedPath: config.SpoolRefusedPath(home)}).Run)
	if *transcripts != "" {
		pol := func() ([]string, domain.Policy, error) {
			hc, err := config.LoadHook(home)
			return hc.Roots, hc.Policy, err
		}
		run((&usageadapter.Adapter{Root: *transcripts, StatePath: *state, Client: c, Log: log, Policy: pol}).Run)
	}
	if *transcripts != "" {
		run((&turns.Loop{Pass: turnPass(home, *transcripts, config.TurnsDir(home), c), Log: log, Enabled: func() (bool, error) {
			u, err := config.LoadUser(home)
			if err != nil {
				return false, errors.New("config.json cannot be read")
			}
			t, err := u.TurnsConfig()
			return t.Enabled, err
		}}).Run)
	}
	if *transcripts != "" {
		run(harvestLoop(home, userHome, *transcripts, c, harvestSpent(home, userHome, c, log), log).Run)
	}
	// A bad source is skipped, never fatal: `ultron doctor -limits` names it.
	srcs, err := u.LimitSources(home)
	if err != nil {
		log.Warn("limits_config_invalid", "error", err.Error())
	}
	if len(srcs) > 0 {
		lr := &limits.Reader{Client: c, Log: log}
		for _, s := range srcs {
			lr.Sources = append(lr.Sources, limits.Source{Path: s.Path, Shape: s.Shape, Meter: s.Meter})
		}
		run(lr.Run)
	}
	gw := governorWriter(home, *brain)
	gw.Log = log
	run(gw.Run)
	run(newLaneWatch(home, userHome, *brain, strings.ToLower(*sig), log).Run)
	run(newSiteWatch(home, *brain, strings.ToLower(*sig), c.ItemLive, log).Run)
	run(newCheckLoop(home, *brain, strings.ToLower(*sig), log).Run)
	wg.Wait()
	if failed != nil {
		return failed
	}
	log.Info("agent_stopped")
	return nil
}
