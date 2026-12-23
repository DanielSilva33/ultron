// Package lexical is the eval leg over the brain's doc index: it indexes a
// set's corpus into a scratch database the way `ultron index` does (the
// edge quarantine, then the service the upsert route uses), then runs the
// lexical OR query for each request.
package lexical

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/migrations"
)

const (
	EnvURL      = scratchdb.EnvURL
	EnvPassword = scratchdb.EnvPassword
)

var ErrNoDatabase = errors.New("lexical leg: set " + EnvURL + " (and " + EnvPassword + "); it indexes into a scratch database there")

type Leg struct {
	svc      docs.Service
	pool     *pgxpool.Pool
	drop     func()
	Database string // the scratch database, dropped on Close
	Skipped  int    // documents the doc route would refuse as too large
	// Quarantined counts what the edge scanner kept out: whole files, and
	// sections of files that were indexed.
	QuarantinedFiles, QuarantinedSections int
	// BM25 rescores with ladder step 2: the lexical-bm25 experiment.
	BM25 bool
}

func (l *Leg) Name() string {
	if l.BM25 {
		return "lexical-bm25"
	}
	return "lexical"
}

// New indexes c into a fresh scratch database.
func New(ctx context.Context, c *eval.Corpus) (l *Leg, err error) {
	url, pwFile := os.Getenv(EnvURL), os.Getenv(EnvPassword)
	if url == "" {
		return nil, ErrNoDatabase
	}
	if err := scratchdb.Check(url, pwFile); err != nil {
		return nil, fmt.Errorf("lexical leg: %w", err)
	}
	admin, err := postgres.Open(ctx, url, pwFile)
	if err != nil {
		return nil, err
	}
	db, err := scratchdb.Create(ctx, admin, url, "ultron_eval_")
	if err != nil {
		admin.Close()
		return nil, fmt.Errorf("lexical leg: scratch database: %w", err)
	}
	l = &Leg{Database: db.Name}
	l.drop = func() {
		if l.pool != nil {
			l.pool.Close()
		}
		_ = db.Drop(context.WithoutCancel(ctx), admin)
		admin.Close()
	}
	defer func() {
		if err != nil {
			l.drop()
		}
	}()
	if l.pool, err = postgres.Open(ctx, db.URL, pwFile); err != nil {
		return nil, err
	}
	if _, err := postgres.Migrate(ctx, l.pool, migrations.FS); err != nil {
		return nil, fmt.Errorf("lexical leg: migrate: %w", err)
	}
	roots := map[string]string{}
	for _, d := range c.Documents {
		name, _, _ := strings.Cut(d.Path, "/")
		roots[name] = d.Scope
	}
	l.svc = docs.Service{Store: postgres.Docs{Pool: l.pool}, Search: postgres.Reader{Pool: l.pool}, Roots: roots}
	for _, d := range c.Documents {
		p := docindex.Prepare(d.Path, d.Text)
		if p.Skip {
			l.QuarantinedFiles++
			continue
		}
		l.QuarantinedSections += len(p.Findings)
		req := api.DocRequest{Path: d.Path, Scope: d.Scope, Body: p.Body}
		if len(req.Body) > api.MaxDocBody || !api.DocRequestFits(req) {
			l.Skipped++
			continue
		}
		if _, err := l.svc.Upsert(ctx, req); err != nil {
			return nil, fmt.Errorf("lexical leg: index %s: %w", d.Path, err)
		}
	}
	return l, nil
}

// Rank takes the k best sections; the query ranks sections, not pieces.
func (l *Leg) Rank(ctx context.Context, r eval.Request, k int) ([]eval.Hit, error) {
	hits, err := l.svc.Query(ctx, domain.LexicalQuery{Text: r.Text, Scopes: r.Scope, Limit: min(k, docs.MaxLimit),
		Superseded: true, BM25: l.BM25})
	if err != nil {
		return nil, err
	}
	out := make([]eval.Hit, 0, len(hits))
	for _, h := range hits {
		out = append(out, eval.Hit{Anchor: h.Anchor(), Tokens: h.Tokens, Scope: h.Scope})
	}
	return out, nil
}

// Docs is the doc service over the scratch index; Pool is its database.
func (l *Leg) Docs() docs.Service { return l.svc }

func (l *Leg) Pool() *pgxpool.Pool { return l.pool }

// Close drops the scratch database.
func (l *Leg) Close() { l.drop() }
