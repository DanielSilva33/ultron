package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	docsvc "github.com/DanielSilva33/ultron/internal/service/docs"
	embedsvc "github.com/DanielSilva33/ultron/internal/service/embed"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	ingestsvc "github.com/DanielSilva33/ultron/internal/service/ingest"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	memsvc "github.com/DanielSilva33/ultron/internal/service/memory"
	readsvc "github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/service/reaper"
	reportsvc "github.com/DanielSilva33/ultron/internal/service/report"
	"github.com/DanielSilva33/ultron/internal/service/retention"
	"github.com/DanielSilva33/ultron/internal/service/runstart"
	searchsvc "github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/service/searchlog"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
	"github.com/DanielSilva33/ultron/internal/service/stream"
	turnsvc "github.com/DanielSilva33/ultron/internal/service/turns"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
	"github.com/DanielSilva33/ultron/web"
)

// reapEvery is the reaper's pass interval; ULTRON_REAP_AFTER is its threshold.
const reapEvery = time.Minute

// itemEvery is how often expired claims and due transient blocks are looked for.
const itemEvery = time.Minute

// sweepEvery is the retention sweep interval for limit samples.
const sweepEvery = time.Hour

// embedEvery retries the embed pass (an embedder that was down); a doc
// upsert wakes it at once. embedTimeout bounds one embedder request.
const (
	embedEvery   = time.Minute
	embedTimeout = 2 * time.Minute
)

// expireEvery is how often undecided proposals past domain.ProposalTTL are
// expired; the TTL is 30 days, so an hour of lag is nothing.
const expireEvery = time.Hour

func serve(args []string) error {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	if err := fl.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadBrain(os.Getenv)
	if err != nil {
		return err
	}
	if _, err := config.LoadRouting(cfg.ConfigFile); err != nil {
		return fmt.Errorf("routing: %w", err)
	}
	docRoots, err := config.LoadIndexScopes(cfg.IndexFile)
	if err != nil {
		return fmt.Errorf("index allowlist: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	if len(docRoots) == 0 {
		log.Warn("no doc roots: the doc route refuses every doc", "fix", "run `ultron index`, then restart the brain")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	hashes, err := config.ReadTokenHashes(cfg.TokenHashesFile)
	if err != nil {
		return fmt.Errorf("token hashes (run `ultron token init`): %w", err)
	}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		return err
	}
	pool, err := open(ctx, cfg.DatabaseURL, cfg.DatabasePasswordFile)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.CheckSchema(ctx, pool, migrations.FS); err != nil {
		return err
	}

	roURL, roPW, err := readOnlyURL(cfg)
	if err != nil {
		return err
	}
	ro, err := open(ctx, roURL, roPW)
	if err != nil {
		return fmt.Errorf("read-only pool: %w", err)
	}
	defer ro.Close()
	if err := postgres.CheckReadOnly(ctx, ro); err != nil {
		return err
	}
	reader := postgres.Reader{Pool: ro}
	hub := stream.NewHub(16, 64)
	feed := stream.NewFeed(hub, reader, log)
	go feed.Run(ctx)

	var ui fs.FS = web.FS()
	if cfg.UIDir != "" {
		ui = os.DirFS(cfg.UIDir)
	}
	pr := postgres.Projector{Pool: pool, Gauge: domain.CtxGauge{Threshold: cfg.CtxNoticeTokens}}
	reapTick := time.NewTicker(reapEvery)
	defer reapTick.Stop()
	reap := reaper.Service{Store: postgres.Reaper{Pool: pool}, Notify: feed, Log: log, Now: time.Now, After: cfg.ReapAfter,
		OpenToolAfter: cfg.ReapOpenToolAfter}
	go reap.Run(ctx, reapTick.C)
	itemTick := time.NewTicker(itemEvery)
	defer itemTick.Stop()
	items := &itemsvc.Sweeper{Store: postgres.Item{Pool: pool}, Log: log, Lease: cfg.ItemLease, Hold7d: cfg.ItemHold7d, Grace: cfg.ReapAfter, Every: itemEvery}
	itemDone := make(chan struct{})
	go func() { defer close(itemDone); items.Run(ctx, itemTick.C) }()
	defer func() { stop(); <-itemDone }() // before the pool's Close
	sweepTick := time.NewTicker(sweepEvery)
	defer sweepTick.Stop()
	sweep := retention.Service{Sweep: postgres.Retention{Pool: pool}.SweepLimitSamples, Log: log, Now: time.Now}
	go sweep.Run(ctx, sweepTick.C)
	// The search log: ULTRON_SEARCH_LOG_DAYS 0 records nothing, and what is
	// there still ages out at the default.
	searchLog := postgres.SearchLog{Pool: pool}
	searches := searchlog.Reader{Log: reader, Purge: searchLog, Now: time.Now}
	var logger httpapi.SearchLogger
	if cfg.SearchLogDays > 0 {
		recorder := searchlog.New(searchLog, log, searchlog.QueueSize)
		defer recorder.Close() // before the pool's: Close writes what is queued
		logger, searches.Lost = recorder, recorder.Lost
	}
	logTick := time.NewTicker(sweepEvery)
	defer logTick.Stop()
	logSweep := retention.Service{Table: "search_log", Sweep: searchLog.Sweep, Log: log, Now: time.Now,
		Keep: time.Duration(cmp.Or(cfg.SearchLogDays, domain.SearchLogDays)) * 24 * time.Hour}
	go logSweep.Run(ctx, logTick.C)
	turnTick := time.NewTicker(sweepEvery)
	defer turnTick.Stop()
	purger := turnsvc.Purger{Store: postgres.Turns{Pool: pool}, Now: time.Now}
	go purger.Run(ctx, turnTick.C, cfg.TurnRetention, log)
	ing := ingestsvc.Service{P: pr, U: pr, L: pr, Notify: feed, LimitsNotify: feed, CtxNotify: feed, Log: log}
	// A memory store that fails its checks does not stop the brain: telemetry
	// keeps flowing and memory writes are refused with the reason.
	mem := &memsvc.Service{Store: postgres.Memory{Pool: pool}, Dir: cfg.MemoryDir, Log: log, HarvestOn: cfg.Harvest}
	if err := mem.Open(ctx); err != nil {
		log.Error("memory_store_unavailable", "error", err.Error())
	}
	defer mem.Close()
	// Stopped and waited for before Close, so no pass outlives the journal.
	expTick := time.NewTicker(expireEvery)
	defer expTick.Stop()
	expCtx, stopExpiry := context.WithCancel(ctx)
	expDone := make(chan struct{})
	go func() { defer close(expDone); mem.RunExpiry(expCtx, expTick.C) }()
	defer func() { stopExpiry(); <-expDone }()
	liveRoots := &config.IndexScopes{Path: cfg.IndexFile, OnError: func(err error) { log.Error("index allowlist", "err", err) }}
	docs := docsvc.Service{Store: postgres.Docs{Pool: pool}, Search: reader, Roots: docRoots, Live: liveRoots}
	// The vector leg: off without an embedder, degraded while it is down.
	var vecLeg searchsvc.VectorLeg
	if cfg.EmbedURL != "" {
		// One request holds at most a page of chunks; a query has its own, shorter bound.
		client, err := embedder.NewOnNet(cfg.EmbedURL, cfg.EmbedModel, domain.EmbedDim, embedTimeout, cfg.EmbedNet)
		if err != nil {
			return err
		}
		em := &embedsvc.Service{Queries: client, Store: postgres.Embeddings{Pool: pool}, Search: reader,
			Space: domain.EmbedSpace{Model: cfg.EmbedModel, Dim: domain.EmbedDim}, Log: log}
		em.Init()
		embedTick := time.NewTicker(embedEvery)
		defer embedTick.Stop()
		go em.Run(ctx, embedTick.C)
		docs.Changed, vecLeg = em.Kick, em
	}
	log.Info("vector leg", "embedder", cfg.EmbedURL != "", "model", cfg.EmbedModel)
	// Search reads through ultron_ro only.
	searcher := searchsvc.Service{Docs: docs, Store: reader, Items: reader, Memory: postgres.Memory{Pool: reader.Pool}, Vector: vecLeg, Log: log,
		Front: &searchsvc.Now{Store: reader, Notes: func() ([]domain.StateNote, error) {
			n, err := config.ReadStateNotes(config.StateNotesPath(cfg.IndexFile))
			return slices.Concat(slices.Collect(maps.Values(n.Roots))...), err
		}}}
	cards := itemsvc.Service{Store: postgres.Item{Pool: pool}, Read: postgres.Item{Pool: ro}, Seen: &itemsvc.Presence{}}
	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: httpapi.NewRouter(httpapi.Deps{
			Log: log, Auth: authn, Owner: &auth.Owner{Store: postgres.Owner{Pool: pool}}, DB: postgres.Pinger{Pool: pool},
			AllowedHosts: cfg.AllowedHosts, AllowedOrigins: cfg.AllowedOrigins,
			UI: ui, Version: build().Version, Dirty: build().Dirty, Built: build().Built,
			Ingest: ing, Usage: ing, Limits: ing,
			Docs: docs, Turns: turnsvc.Service{Store: postgres.Turns{Pool: pool}},
			Search:    searcher,
			SearchLog: logger, Searches: searches,
			Report:     reportsvc.Service{Store: reader, Search: searcher, Roots: docs.Allowed, SearchLog: cfg.SearchLogDays > 0, Now: time.Now},
			TurnPurge:  purger,
			TurnSearch: searchsvc.Turns{Store: reader},
			Read: readsvc.Service{Store: reader, StaleAfter: cfg.ReapAfter,
				StaleOpenToolAfter: cfg.ReapOpenToolAfter}, Stream: hub,
			Starts: runstart.Service{Read: reader, Write: pr},
			Memory: mem,
			// Item writes go through ultron_app; the board is read as ultron_ro.
			Items: cards, Ideas: cards, ItemNotify: feed, ItemLease: cfg.ItemLease,
			Signals: signalsvc.Service{Store: postgres.Item{Pool: pool}},
			Gate:    gatesvc.Service{Store: postgres.Item{Pool: pool}},
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	srv.RegisterOnShutdown(hub.Close)
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("brain_started", "listen", cfg.Listen, "version", build().Version, "ui", ui != nil, "classes", len(hashes),
		"reap_after", cfg.ReapAfter.String(), "reap_open_tool_after", cfg.ReapOpenToolAfter.String(), "item_lease", cfg.ItemLease.String(), "ctx_notice_tokens", cfg.CtxNoticeTokens, "doc_roots", len(docRoots))

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdown)
	log.Info("brain_stopped")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func migrate(args []string) error {
	fl := flag.NewFlagSet("migrate", flag.ContinueOnError)
	if err := fl.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadBrain(os.Getenv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx := context.Background()
	pool, err := open(ctx, cfg.DatabaseURL, cfg.DatabasePasswordFile)
	if err != nil {
		return err
	}
	defer pool.Close()
	start := time.Now()
	applied, err := postgres.Migrate(ctx, pool, migrations.FS)
	log.Info("migrations", "applied", applied, "duration_ms", time.Since(start).Milliseconds(), "error", errString(err))
	if err != nil {
		return err
	}
	// A missing file leaves the role's password as is (no login until set).
	for role, file := range map[string]string{"ultron_app": cfg.AppPasswordFile, "ultron_ro": cfg.ROPasswordFile} {
		pw, err := config.ReadSecret(file)
		if errors.Is(err, fs.ErrNotExist) {
			log.Warn("role_password_missing", "role", role, "file", file)
			continue
		}
		if err != nil {
			return err
		}
		if err := postgres.SetRolePassword(ctx, pool, role, pw); err != nil {
			return fmt.Errorf("set %s password: %w", role, err)
		}
		log.Info("role_password_set", "role", role)
	}
	return nil
}

// readOnlyURL derives the ultron_ro connection from the brain's own URL, or
// takes ULTRON_RO_DATABASE_URL. A URL that acts through a role parameter is
// refused: the read pool would log in as the writer's login, which can SET ROLE
// back, so the read-only check would prove nothing.
func readOnlyURL(cfg config.Brain) (url, passwordFile string, err error) {
	raw, passwordFile := cfg.DatabaseURL, cfg.ROPasswordFile
	if v := os.Getenv("ULTRON_RO_DATABASE_URL"); v != "" {
		raw = v
	}
	u, err := neturl.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("parse database url: %w", err)
	}
	q := u.Query()
	switch {
	case raw != cfg.DatabaseURL:
	case q.Get("role") != "":
		return "", "", errors.New("the database url acts through a role: set ULTRON_RO_DATABASE_URL to an ultron_ro login")
	default:
		u.User = neturl.User("ultron_ro")
	}
	q.Set("default_transaction_read_only", "on")
	u.RawQuery = q.Encode()
	return u.String(), passwordFile, nil
}

// open connects and waits up to 30 s for the database to answer.
func open(ctx context.Context, url, passwordFile string) (*pgxpool.Pool, error) {
	pool, err := postgres.Open(ctx, url, passwordFile)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := postgres.WaitReady(wait, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
