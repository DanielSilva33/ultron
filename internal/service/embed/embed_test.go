package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
)

type fakeStore struct {
	mu     sync.Mutex
	chunks []domain.EmbedChunk
	stored map[int64]bool
	rest   int64 // chunks that have their vector and are not listed
	kept   []string
	// goneOnce fails the next store as a chunk deleted in flight.
	goneOnce bool
}

func (f *fakeStore) PendingEmbeddings(_ context.Context, _ string, after int64, limit int) ([]domain.EmbedChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.EmbedChunk
	for _, c := range f.chunks {
		if c.ID > after && !f.stored[c.ID] && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeStore) StoreEmbeddings(_ context.Context, _ domain.EmbedSpace, vs []domain.ChunkVector) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.goneOnce {
		f.goneOnce = false
		return fmt.Errorf("store embeddings: %w", domain.ErrChunkGone)
	}
	for _, v := range vs {
		if f.stored == nil {
			f.stored = map[int64]bool{}
		}
		f.stored[v.ChunkID] = true
	}
	return nil
}

func (f *fakeStore) EmbeddedShare(context.Context, string) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rest + int64(len(f.stored)), f.rest + int64(len(f.chunks)), nil
}

func (f *fakeStore) PruneEmbeddings(_ context.Context, keep []string) (int64, error) {
	f.kept = keep
	return 0, nil
}

type fakeEmbedder struct {
	texts []string
	down  atomic.Bool
	block bool
}

func (f *fakeStore) has(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stored[id]
}

func (f *fakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.down.Load() {
		return nil, errors.New("connection refused")
	}
	f.texts = append(f.texts, texts...)
	return make([][]float32, len(texts)), nil
}

var space = domain.EmbedSpace{Model: "m-a", Dim: 4}

func TestSyncNeverEmbedsAFlaggedChunk(t *testing.T) {
	key := "sk-ant-" + "api03-abcdefghijklmnop"
	st := &fakeStore{chunks: []domain.EmbedChunk{
		{ID: 1, Header: "docs/a.md · A", Body: "clean text"},
		{ID: 2, Header: "docs/a.md · B", Body: "the key is " + key},
		{ID: 3, Header: "docs/a.md · " + key, Body: "clean body, flagged header"},
	}}
	em := &fakeEmbedder{}
	s := &Service{Queries: em, Store: st, Space: space, Keep: []string{"m-a+none"}}
	got, err := s.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Embedded != 1 || got.Flagged != 2 {
		t.Errorf("stats %+v, want 1 embedded and 2 flagged", got)
	}
	if want := []string{"docs/a.md · A\nclean text"}; !slices.Equal(em.texts, want) {
		t.Errorf("the embedder read %q, want only %q", em.texts, want)
	}
	if strings.Contains(strings.Join(em.texts, "\n"), key) || st.stored[2] || st.stored[3] {
		t.Error("a flagged chunk reached the embedder or the store")
	}
	if want := []string{"m-a", "m-a+none"}; !slices.Equal(st.kept, want) {
		t.Errorf("prune kept %v, want %v", st.kept, want)
	}
}

func TestEmbeddedTextFollowsTheHeaderVariant(t *testing.T) {
	c := domain.EmbedChunk{Title: "Guide", Heading: "Setup > Keys", Header: "docs/a.md · Guide · Setup > Keys", Body: "body"}
	for variant, want := range map[string]string{
		"": "docs/a.md · Guide · Setup > Keys\nbody", domain.HeaderFull: "docs/a.md · Guide · Setup > Keys\nbody",
		domain.HeaderTitle: "Guide · Setup > Keys\nbody", domain.HeaderHeading: "Setup > Keys\nbody", domain.HeaderNone: "body",
	} {
		if got := c.Text(variant); got != want {
			t.Errorf("variant %q: %q, want %q", variant, got, want)
		}
	}
	if k := (domain.EmbedSpace{Model: "m", Header: domain.HeaderNone, Dim: 4}).Key(); k != "m+none" {
		t.Errorf("key %q, want m+none", k)
	}
	if err := (domain.EmbedSpace{Model: "m", Header: "other", Dim: 4}).Valid(); !errors.Is(err, domain.ErrEmbedSpace) {
		t.Errorf("unknown variant: %v", err)
	}
}

func TestQueryGivesUpAtItsTimeout(t *testing.T) {
	s := &Service{Queries: &fakeEmbedder{block: true}, Space: space, QueryTimeout: 30 * time.Millisecond}
	start := time.Now()
	_, err := s.Query(context.Background(), domain.LexicalQuery{Text: "q"})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Errorf("err %v after %v, want the deadline", err, time.Since(start))
	}
}

func TestRunEmbedsOnceTheEmbedderIsBack(t *testing.T) {
	st := &fakeStore{chunks: []domain.EmbedChunk{{ID: 1, Body: "text"}}}
	em := &fakeEmbedder{}
	em.down.Store(true)
	s := &Service{Queries: em, Store: st, Space: space, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.Init()
	ctx, cancel := context.WithCancel(context.Background())
	tick, done := make(chan time.Time), make(chan struct{})
	go func() { s.Run(ctx, tick); close(done) }()
	tick <- time.Time{} // taken only after the first, failed pass
	if st.has(1) {
		t.Fatal("stored while the embedder was down")
	}
	em.down.Store(false)
	tick <- time.Time{}
	tick <- time.Time{} // the pass after the embedder came back is over
	cancel()
	<-done
	if !st.has(1) {
		t.Error("the chunk was not embedded after the embedder came back")
	}
}

// refusingServer answers like llama-server, but 500s any request with an
// input containing bad; it counts the requests that carried bad.
func refusingServer(t *testing.T, bad string, badCalls *atomic.Int32) *embedder.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		var data []map[string]any
		for i, s := range req.Input {
			if strings.Contains(s, bad) {
				badCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data = append(data, map[string]any{"index": i, "embedding": []float32{1, 0, 0, 0}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m-a", "data": data})
	}))
	t.Cleanup(srv.Close)
	c, err := embedder.New(srv.URL, "m-a", 4, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSyncSkipsAChunkTheEmbedderRefusesAndBacksOff(t *testing.T) {
	st := &fakeStore{}
	for id := int64(1); id <= 20; id++ {
		st.chunks = append(st.chunks, domain.EmbedChunk{ID: id, Body: fmt.Sprintf("chunk %d", id)})
	}
	st.chunks[2].Body = "poison"
	var badCalls atomic.Int32
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &Service{Queries: refusingServer(t, "poison", &badCalls), Store: st, Space: space, Now: func() time.Time { return now }}
	got, err := s.Sync(context.Background())
	if err != nil || got.Embedded != 19 || got.Skipped != 1 {
		t.Fatalf("stats %+v, %v: want 19 embedded and the poison chunk skipped", got, err)
	}
	if st.has(3) || !st.has(1) || !st.has(4) || !st.has(20) {
		t.Errorf("stored: 1 %v, 3 %v, 4 %v, 20 %v: want all but 3", st.has(1), st.has(3), st.has(4), st.has(20))
	}
	calls := badCalls.Load()
	if got, err = s.Sync(context.Background()); err != nil || got.Deferred != 1 || got.Skipped != 0 || badCalls.Load() != calls {
		t.Errorf("the next pass: %+v, %v, %d new poison requests: want it deferred, not retried", got, err, badCalls.Load()-calls)
	}
	now = now.Add(retryBase + time.Second)
	if got, err = s.Sync(context.Background()); err != nil || got.Skipped != 1 || badCalls.Load() == calls {
		t.Errorf("past the backoff: %+v, %v: want one more try", got, err)
	}
	calls = badCalls.Load()
	now = now.Add(retryBase + time.Second) // the second backoff is 2x
	if got, _ = s.Sync(context.Background()); got.Deferred != 1 || badCalls.Load() != calls {
		t.Errorf("inside the doubled backoff: %+v: want it deferred", got)
	}
}

func TestSyncFailsWhenTheEmbedderRefusesAWholePage(t *testing.T) {
	st := &fakeStore{chunks: []domain.EmbedChunk{{ID: 1, Body: "x a"}, {ID: 2, Body: "x b"}}}
	var badCalls atomic.Int32
	s := &Service{Queries: refusingServer(t, "x", &badCalls), Store: st, Space: space}
	if got, err := s.Sync(context.Background()); !errors.Is(err, domain.ErrEmbedRefused) || got.Skipped != 0 {
		t.Errorf("every text refused: %+v, %v: want the pass to fail, nothing skipped", got, err)
	}
}

func TestSyncGoesOnPastAChunkDeletedInFlight(t *testing.T) {
	st := &fakeStore{goneOnce: true}
	for id := int64(1); id <= 20; id++ {
		st.chunks = append(st.chunks, domain.EmbedChunk{ID: id, Body: "text"})
	}
	s := &Service{Queries: &fakeEmbedder{}, Store: st, Space: space}
	if got, err := s.Sync(context.Background()); err != nil || got.Embedded != 4 || !st.has(20) || st.has(1) {
		t.Fatalf("pass with a page lost to a deleted chunk: %+v, %v: want the next page stored", got, err)
	}
	if got, err := s.Sync(context.Background()); err != nil || got.Embedded != 16 {
		t.Errorf("the pass the upsert kicks: %+v, %v: want the lost page", got, err)
	}
}
