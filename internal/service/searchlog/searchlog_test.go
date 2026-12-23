package searchlog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// fakeStore holds each write until gate lets it through; a nil gate never waits.
type fakeStore struct {
	gate     chan struct{}
	entered  chan struct{}
	searches []domain.SearchEntry
	gets     []domain.GetEntry
	hits     []string
	err      error
}

func (s *fakeStore) wait() {
	if s.gate != nil {
		s.entered <- struct{}{}
		<-s.gate
	}
}

func (s *fakeStore) AddSearch(_ context.Context, e domain.SearchEntry) error {
	s.wait()
	s.searches = append(s.searches, e)
	return s.err
}

func (s *fakeStore) AddGet(_ context.Context, e domain.GetEntry) error {
	s.gets = append(s.gets, e)
	return s.err
}

func (s *fakeStore) Hit(_ context.Context, id string) error {
	s.hits = append(s.hits, id)
	return nil
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// A stuck store holds one entry, the queue holds its size, and the rest is
// dropped and counted while no caller waits.
func TestFullQueueDropsAndCounts(t *testing.T) {
	st := &fakeStore{gate: make(chan struct{}), entered: make(chan struct{}, 8)}
	r := New(st, quiet(), 2)
	r.Search(domain.SearchEntry{Query: "a"})
	<-st.entered // the worker holds it
	var took []bool
	returned := make(chan struct{})
	go func() {
		for _, q := range []string{"b", "c", "d", "e"} {
			took = append(took, r.Search(domain.SearchEntry{Query: q}))
		}
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("a full queue made the caller wait")
	}
	if d, _ := r.Lost(); d != 2 || !took[0] || !took[1] || took[2] || took[3] {
		t.Errorf("took %v, dropped %d; want the first two and 2 dropped", took, d)
	}
	close(st.gate)
	r.Close()
	if len(st.searches) != 3 {
		t.Errorf("wrote %d after Close, want the 3 that had room", len(st.searches))
	}
}

func TestFailedWriteIsCountedAndNeverQuoted(t *testing.T) {
	const marker = "SECRET-MARKER-9f3a"
	var logs bytes.Buffer
	st := &fakeStore{err: errors.Join(errors.New(marker), &pgconn.PgError{Code: "42P01", Message: marker})}
	r := New(st, slog.New(slog.NewJSONHandler(&logs, nil)), 8)
	for range 3 {
		if !r.Search(domain.SearchEntry{Query: marker}) {
			t.Error("a failing store refused an entry")
		}
	}
	r.Close()
	if d, f := r.Lost(); d != 0 || f != 3 {
		t.Errorf("dropped %d, failed %d; want 0, 3", d, f)
	}
	if n := strings.Count(logs.String(), "search_log_failed"); n != 1 || !strings.Contains(logs.String(), "sqlstate 42P01") || strings.Contains(logs.String(), marker) {
		t.Errorf("%d warnings, want one with the class only: %s", n, logs.String())
	}
}

func TestOpeningAMemoryIsAHit(t *testing.T) {
	st := &fakeStore{}
	r := New(st, quiet(), 8)
	r.Search(domain.SearchEntry{Query: "q", IDs: []string{"mem_1", "mem_2"}, Classes: []string{"memory", "memory"}})
	r.Get(domain.GetEntry{What: "mem_2", Class: domain.ResultMemory})
	r.Get(domain.GetEntry{What: "a.md", Class: domain.ResultDoc})
	r.Close()
	if len(st.hits) != 1 || st.hits[0] != "mem_2" || len(st.gets) != 2 {
		t.Errorf("hits %v, gets %d; want mem_2 alone and 2", st.hits, len(st.gets))
	}
}

func TestFlaggedQueryKeepsTheRuleOnly(t *testing.T) {
	st := &fakeStore{}
	r := New(st, quiet(), 8)
	secret := "AKIA" + "IOSFODNN7EXAMPLQ"
	r.Search(domain.SearchEntry{Query: "why does " + secret + " fail"})
	r.Search(domain.SearchEntry{Query: "Why does it fail?"})
	r.Close()
	bad, ok := st.searches[0], st.searches[1]
	if !bad.Flagged || bad.Query == "" || strings.Contains(bad.Query+bad.Key, "why") || strings.Contains(strings.ToLower(bad.Query+bad.Key), strings.ToLower(secret)) {
		t.Errorf("flagged query stored as %+v, want the rule's name", bad)
	}
	if ok.Flagged || ok.Query != "Why does it fail?" || ok.Key != "why does it fail" {
		t.Errorf("clean query stored as %+v", ok)
	}
}

func TestASpokenPasswordIsStoredAsSpoken(t *testing.T) {
	st := &fakeStore{}
	r := New(st, quiet(), 8)
	said := []string{"the password is swordfish", "senha gato123"}
	for _, q := range said {
		r.Search(domain.SearchEntry{Query: q})
	}
	r.Close()
	for i, e := range st.searches {
		if !e.Flagged || e.Query != "spoken" || e.Key != "spoken" {
			t.Errorf("%q stored as %+v, want the rule's name", said[i], e)
		}
	}
	if len(st.searches) != len(said) {
		t.Errorf("stored %d, want %d", len(st.searches), len(said))
	}
}
