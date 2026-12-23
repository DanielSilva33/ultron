// Package searchleg is the eval leg over the fused search: the lexical
// leg's scratch index, ranked by the service behind POST /v1/search, with
// the vector leg the brain runs when an embedder is given. It passes a
// golden query's own scope list, so the project-to-scopes rule of the route
// is not what it measures. Tokens are those of the index lines.
package searchleg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/embed"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// ErrNoEmbedder: the config needs a vector leg and the run has none.
var ErrNoEmbedder = errors.New("search leg: no embedder: pass --embedder fake, or set " + EnvURL + " and " + EnvModel)

// Headers are the embedded-text variants a sweep may ask for.
var Headers = []string{domain.HeaderFull, domain.HeaderTitle, domain.HeaderHeading, domain.HeaderNone}

// Embedder is the model behind the vector leg. Model is the space's id: two
// runs share stored and cached vectors only under the same id.
type Embedder struct {
	Model string
	E     embed.Embedder
}

// Index is one scratch index every config of a run ranks over. Each header
// variant is its own vector space in it, embedded on first use.
type Index struct {
	*lexical.Leg
	emb    *Embedder
	spaces map[string]*embed.Service
	// Reranker is the second stage a config may name; nil: none can.
	Reranker *Reranker
	// Classes maps a root name to its class, for a config whose fusion weighs
	// it (domain.FuseConfig.RootStrength).
	Classes map[string]string
	// Embedded is called after a variant's pass (the CLI prints it).
	Embedded func(header string, st embed.Stats, took time.Duration)
}

// NewIndex indexes c like the lexical leg; the memory tables stay empty.
// emb nil: only configs without a vector leg can run.
func NewIndex(ctx context.Context, c *eval.Corpus, emb *Embedder) (*Index, error) {
	l, err := lexical.New(ctx, c)
	if err != nil {
		return nil, err
	}
	return &Index{Leg: l, emb: emb, spaces: map[string]*embed.Service{}}, nil
}

// HasEmbedder reports whether a config with a vector leg can run.
func (ix *Index) HasEmbedder() bool { return ix.emb != nil }

// vector returns the embed service of a header variant, syncing it once:
// the same Sync the brain runs, so a flagged chunk is never embedded here
// either.
func (ix *Index) vector(ctx context.Context, header string) (*embed.Service, error) {
	if ix.emb == nil {
		return nil, ErrNoEmbedder
	}
	if header == "" {
		header = domain.HeaderFull
	}
	if s, ok := ix.spaces[header]; ok {
		return s, nil
	}
	var keep []string
	for _, h := range Headers {
		keep = append(keep, domain.EmbedSpace{Model: ix.emb.Model, Header: h}.Key())
	}
	s := &embed.Service{Queries: ix.emb.E, Store: postgres.Embeddings{Pool: ix.Pool()}, Search: postgres.Reader{Pool: ix.Pool()},
		Space: domain.EmbedSpace{Model: ix.emb.Model, Header: header, Dim: domain.EmbedDim}, Keep: keep}
	t0 := time.Now()
	st, err := s.Sync(ctx)
	if err != nil {
		return nil, fmt.Errorf("search leg: embed header %s: %w", header, err)
	}
	if ix.Embedded != nil {
		ix.Embedded(header, st, time.Since(t0))
	}
	ix.spaces[header] = s
	return s, nil
}

// Config is one ranking over the index. The zero Tune with Vector set is
// the live search.
type Config struct {
	Name   string
	Vector bool   // false: the service has no vector leg and answers degraded
	Header string // the embedded-text variant; "" is the stored contract
	// Reranker is the second stage's model id; "" is the first stage alone.
	Reranker string
	Tune     search.Tuning
}

// Leg is the search service under one config.
type Leg struct {
	name string
	svc  search.Service
	rr   *legReranker
}

func (l *Leg) Name() string { return l.name }

// Ranker builds cfg's leg. A failed vector leg is an error, never a
// degraded answer scored as the hybrid.
func (ix *Index) Ranker(ctx context.Context, cfg Config) (*Leg, error) { return ix.ranker(ctx, cfg, 0) }

// ranker: limit above 0 lets the doc leg answer that deep (the miss analysis).
func (ix *Index) ranker(ctx context.Context, cfg Config, limit int) (*Leg, error) {
	r := postgres.Reader{Pool: ix.Pool()}
	d := ix.Docs()
	d.Limit = limit
	roots := d.Allowed()
	for name, c := range ix.Classes {
		if root, ok := roots[name]; ok {
			root.Class = c
			roots[name] = root
		}
	}
	d.Live = roots
	svc := search.Service{Docs: d, Store: r, Memory: postgres.Memory{Pool: ix.Pool()}, Tune: cfg.Tune}
	if cfg.Vector {
		v, err := ix.vector(ctx, cfg.Header)
		if err != nil {
			return nil, err
		}
		svc.Vector = v
		svc.Tune.Strict = true
	}
	l := &Leg{name: cfg.Name, svc: svc}
	if cfg.Reranker != "" {
		if ix.Reranker == nil || ix.Reranker.Model != cfg.Reranker {
			return nil, fmt.Errorf("%w (config %s wants %q)", ErrNoReranker, cfg.Name, cfg.Reranker)
		}
		// Strict: a failed reranker is an error, never the first stage scored as the second.
		l.rr = &legReranker{c: ix.Reranker.Cache}
		l.svc.Rerank, l.svc.Tune.Strict, l.svc.Tune.RerankWait = l.rr, true, rerankWait
	}
	return l, nil
}

// QueryText is the text the search embeds for a golden query.
func QueryText(text string) string { return strings.TrimSpace(text) }

func (l *Leg) Rank(ctx context.Context, r eval.Request, k int) ([]eval.Hit, error) {
	hits, err := l.svc.Rank(ctx, search.Query{Text: r.Text, Scopes: r.Scope, K: min(k, api.SearchMaxK)})
	if err != nil {
		return nil, err
	}
	out := make([]eval.Hit, 0, len(hits))
	for _, h := range hits {
		out = append(out, eval.Hit{Anchor: h.ID, Tokens: eval.EstimateTokens(search.Result(h, r.Text).Line()), Scope: h.Scope})
	}
	// What `ultron search` prints of them by default.
	lines, total := search.Answer(hits, r.Text, api.SearchDefaultK, api.SearchDefaultTokens)
	for i, line := range lines {
		out[i].Answer = eval.EstimateTokens(line.Line())
		total -= out[i].Answer
	}
	if len(lines) > 0 { // the line above the titles
		out[0].Answer += total
	}
	return out, nil
}
