// Package embed is the vector leg of the doc index: it embeds stored
// chunks in the background and answers a query with exact KNN.
package embed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

type Store interface {
	PendingEmbeddings(ctx context.Context, key string, after int64, limit int) ([]domain.EmbedChunk, error)
	StoreEmbeddings(ctx context.Context, space domain.EmbedSpace, vs []domain.ChunkVector) error
	PruneEmbeddings(ctx context.Context, keep []string) (int64, error)
	EmbeddedShare(ctx context.Context, key string) (have, all int64, err error)
}

type Searcher interface {
	SearchVector(ctx context.Context, q domain.VectorQuery) ([]domain.LexicalHit, error)
}

// DefaultQueryTimeout bounds a query's embedding: past it the search
// answers without the vector leg (p95 of one embed is ~40 ms, ADR-0004).
const DefaultQueryTimeout = 2 * time.Second

// page is how many chunks are read and stored at once. One embed request
// carries fewer: as many as fit in batchBytes, about one full piece (230 ms on
// the CPU, ADR-0004), because a question waits for the one in flight.
const (
	page       = 16
	batchBytes = 1600
)

// giveWay bounds how long one batch waits for the questions before it.
const giveWay = DefaultQueryTimeout

type Service struct {
	Queries Embedder
	// Passages embeds chunks; nil is Queries. The eval puts a disk cache here.
	Passages Embedder
	Store    Store
	Search   Searcher
	Space    domain.EmbedSpace
	// Keep names other spaces Sync does not prune (the eval sweep's variants).
	Keep         []string
	QueryTimeout time.Duration
	Log          *slog.Logger
	Now          func() time.Time
	wake         chan struct{}
	mu           sync.Mutex
	refused      map[int64]refusal
	passing      atomic.Bool   // the embedder answered a batch of the running pass
	sparse       atomic.Bool   // the space lacks more than a tenth, counted before each page
	asking       int           // questions at the embedder
	quiet        chan struct{} // closed when the last of them has its answer
}

// Stats is one Sync pass. Flagged chunks hold what the secret scanner
// refuses today; they are never sent to the embedder. Skipped chunks the
// embedder refused this pass; Deferred ones wait out their backoff.
type Stats struct{ Embedded, Flagged, Pruned, Skipped, Deferred int }

// A refused chunk is retried after retryBase, doubling up to retryMax.
const (
	retryBase = 5 * time.Minute
	retryMax  = 24 * time.Hour
)

type refusal struct {
	fails int
	next  time.Time
}

// filling: a pass is at work on a cold index or a new model, and what it stored
// so far is no ranking. It reads two flags and asks nothing.
func (s *Service) filling() bool { return s.passing.Load() && s.sparse.Load() }

// Query embeds the raw query text and ranks sections by cosine.
func (s *Service) Query(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	if s.filling() {
		return nil, domain.ErrIndexing
	}
	d := s.QueryTimeout
	if d == 0 {
		d = DefaultQueryTimeout
	}
	ectx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	behind := s.passing.Load()
	vs, err := s.ask(ectx, q.Text)
	if err != nil {
		if (behind || s.passing.Load()) && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%w: %w", domain.ErrIndexing, err)
		}
		return nil, err
	}
	return s.Search.SearchVector(ctx, domain.VectorQuery{Space: s.Space, Vec: vs[0], Scopes: q.Scopes, Shared: q.Shared,
		Superseded: q.Superseded, Roots: q.Roots, Limit: q.Limit})
}

// ask embeds a question; until it returns the pass starts no batch.
func (s *Service) ask(ctx context.Context, text string) ([][]float32, error) {
	s.mu.Lock()
	if s.asking == 0 {
		s.quiet = make(chan struct{})
	}
	s.asking++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.asking--; s.asking == 0 {
			close(s.quiet)
		}
	}()
	return s.Queries.Embed(ctx, []string{text})
}

// yield waits until no question is at the embedder, for giveWay at most:
// questions without end slow the pass, they do not stop it.
func (s *Service) yield(ctx context.Context) {
	s.mu.Lock()
	n, quiet := s.asking, s.quiet
	s.mu.Unlock()
	if n == 0 {
		return
	}
	select {
	case <-quiet:
	case <-time.After(giveWay):
	case <-ctx.Done():
	}
}

// Sync drops the vectors of spaces no longer kept (a model change re-embeds
// everything), then embeds every chunk that has no vector in this space. A
// chunk is scanned again first: the index may predate a scanner rule, and a
// vector outlives nothing but is one more copy of what the text says.
func (s *Service) Sync(ctx context.Context) (Stats, error) {
	var st Stats
	defer s.passing.Store(false)
	if err := s.Space.Valid(); err != nil {
		return st, err
	}
	gone, err := s.Store.PruneEmbeddings(ctx, append([]string{s.Space.Key()}, s.Keep...))
	if err != nil {
		return st, err
	}
	st.Pruned = int(gone)
	em := s.Passages
	if em == nil {
		em = s.Queries
	}
	for after := int64(0); ; {
		pend, err := s.Store.PendingEmbeddings(ctx, s.Space.Key(), after, page)
		if err != nil {
			return st, err
		}
		if len(pend) == 0 {
			return st, nil
		}
		// Each page: an index run may replace the chunks while the pass is on.
		have, all, err := s.Store.EmbeddedShare(ctx, s.Space.Key())
		if err != nil {
			return st, err
		}
		s.sparse.Store(have*10 < all*9)
		after = pend[len(pend)-1].ID
		var texts []string
		var vs []domain.ChunkVector
		now := s.now()
		for _, c := range pend {
			if s.waiting(c.ID, now) {
				st.Deferred++
				continue
			}
			text := c.Text(s.Space.Header)
			if scanner.ScanDoc(text) != "" {
				st.Flagged++
				continue
			}
			texts = append(texts, text)
			vs = append(vs, domain.ChunkVector{ChunkID: c.ID})
		}
		if len(texts) == 0 {
			continue
		}
		out, vs, err := s.embedPage(ctx, em, texts, vs, now, &st)
		if err != nil {
			return st, err
		}
		if len(vs) == 0 {
			continue
		}
		for i := range vs {
			vs[i].V = out[i]
		}
		if err := s.Store.StoreEmbeddings(ctx, s.Space, vs); errors.Is(err, domain.ErrChunkGone) {
			// The upsert that deleted it kicks a pass, which takes the rest of this page.
			continue
		} else if err != nil {
			return st, err
		}
		s.mu.Lock()
		for _, v := range vs {
			delete(s.refused, v.ChunkID)
		}
		s.mu.Unlock()
		st.Embedded += len(vs)
	}
}

// batch is how many of texts the next request carries, at least one.
func batch(texts []string) int {
	size := len(texts[0])
	for i, t := range texts[1:] {
		if size += len(t); size > batchBytes {
			return i + 1
		}
	}
	return len(texts)
}

// embedPage embeds a page in small batches and gives way to the questions
// before each. A refused batch goes again one text at a time, so one text the
// embedder refuses for good does not stall every later chunk. It keeps what
// passed and backs off each refused chunk. A page refused whole is the
// server, not its inputs: the pass fails.
func (s *Service) embedPage(ctx context.Context, em Embedder, texts []string, vs []domain.ChunkVector, now time.Time,
	st *Stats) ([][]float32, []domain.ChunkVector, error) {
	var out [][]float32
	var kept []domain.ChunkVector
	type refused struct {
		id  int64
		err error
	}
	var bad []refused
	for i, alone := 0, 0; i < len(texts); {
		n := 1
		if i >= alone {
			n = batch(texts[i:])
		}
		s.yield(ctx)
		v, err := em.Embed(ctx, texts[i:i+n])
		switch {
		case err == nil:
			s.passing.Store(true)
			out, kept = append(out, v...), append(kept, vs[i:i+n]...)
		case !errors.Is(err, domain.ErrEmbedRefused):
			return nil, nil, err
		case n > 1:
			alone = i + n
			continue
		default:
			bad = append(bad, refused{vs[i].ChunkID, err})
		}
		i += n
	}
	if len(texts) > 1 && len(kept) == 0 {
		return nil, nil, bad[0].err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = map[int64]refusal{}
	}
	for _, b := range bad {
		r := s.refused[b.id]
		r.fails++
		r.next = now.Add(min(retryBase<<(min(r.fails, 10)-1), retryMax))
		s.refused[b.id] = r
		st.Skipped++
		if s.Log != nil {
			// The chunk id and the error class only: never the text.
			s.Log.Warn("embed skipped a chunk the embedder refuses", "chunk", b.id, "error", b.err.Error(), "fails", r.fails, "retry_at", r.next)
		}
	}
	return out, kept, nil
}

func (s *Service) waiting(id int64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.refused[id]
	return ok && now.Before(r.next)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Kick asks Run for a pass now; a doc upsert calls it.
func (s *Service) Kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Init must run before Kick or Run.
func (s *Service) Init() { s.wake = make(chan struct{}, 1) }

// Run syncs at start, on every Kick and on every tick, until ctx ends. A
// failed pass (embedder down) is logged once per state change and retried
// on the next tick.
func (s *Service) Run(ctx context.Context, tick <-chan time.Time) {
	down := false
	for {
		st, err := s.Sync(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !down:
			s.Log.Warn("embed pass failed; until one passes a search may go by words, or miss the vectors of new text", "error", err.Error(), "embedded", st.Embedded)
		case err == nil && (down || st.Embedded+st.Pruned+st.Skipped > 0):
			s.Log.Info("embed pass", "embedded", st.Embedded, "flagged", st.Flagged, "pruned", st.Pruned, "skipped", st.Skipped, "deferred", st.Deferred)
		}
		down = err != nil
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-tick:
		}
	}
}
