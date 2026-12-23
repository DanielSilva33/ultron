package memory

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// tear cuts the last line of the month to its first keep bytes, as a crash in
// the middle of the append leaves it, and returns what is left of the line.
func tear(t *testing.T, s *Service, keep int) (path string, left []byte) {
	t.Helper()
	path = filepath.Join(s.journalDir(), "2026-12.jsonl")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.LastIndexByte(b[:len(b)-1], '\n') + 1
	if err := os.Truncate(path, int64(start+keep)); err != nil {
		t.Fatal(err)
	}
	return path, b[start : start+keep]
}

// journaled writes a line that reaches the journal and not the database.
func journaled(t *testing.T, s *Service) {
	t.Helper()
	real := s.Store
	s.Store = &failOnce{Store: real}
	if _, err := s.Remember(ctx, op, lesson("Torn", "The line the crash cuts.")); !errors.Is(err, ErrPending) {
		t.Fatalf("anchor: %v", err)
	}
	s.Store = real
}

func setAside(t *testing.T, s *Service) (all [][]byte) {
	t.Helper()
	names, err := journal.Torn(s.journalDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Stat(n); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", n, fi.Mode())
		}
		all = append(all, b)
	}
	return all
}

// A crash in the middle of an append stops no later write: the database never
// saw that line, and its bytes are kept.
func TestATornLastLineIsSetAside(t *testing.T) {
	for name, next := range map[string]func(*Service) error{
		"a start": func(s *Service) error { s.Close(); return s.Open(ctx) },
		"a write under the writer that is open": func(s *Service) error {
			return second(s.Remember(ctx, op, lesson("First after", "The first write behind the tear.")))
		},
		"a replay": func(s *Service) error { s.Close(); return second(s.Replay(ctx, op, false)) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			history(t, s)
			before := s.Status(ctx)
			var left []byte
			if strings.Contains(name, "open") {
				left = []byte(`{"seq":11,"ts":"2026-`)
				f, err := os.OpenFile(filepath.Join(s.journalDir(), "2026-12.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
				if err == nil {
					_, err = f.Write(left)
				}
				if err = errors.Join(err, f.Close()); err != nil {
					t.Fatal(err)
				}
			} else {
				journaled(t, s)
				_, left = tear(t, s, 40)
			}
			if st := s.Status(ctx); st.State != "broken" || st.JournalSeq != 10 || st.DBSeq != 10 {
				t.Fatalf("anchor: %+v", st)
			}
			if err := next(s); err != nil {
				t.Fatalf("a torn last line stops the memory: %v", err)
			}
			must(t)(s.Remember(ctx, op, lesson("After", "A write behind the tear.")))
			st := s.Status(ctx)
			if st.State != "ok" || st.JournalSeq != st.DBSeq || st.Rows <= before.Rows {
				t.Errorf("status %+v, before %+v", st, before)
			}
			if got := setAside(t, s); len(got) != 1 || !bytes.Equal(got[0], left) {
				t.Errorf("set aside %q, want %q", got, left)
			}
		})
	}
}

// headAt is a database whose head is not the journal's.
type headAt struct {
	Store
	seq int64
	sum string
	err error
}

func (h headAt) Head(context.Context) (int64, string, error) { return h.seq, h.sum, h.err }

// What is in doubt is refused with the way out, and no byte moves.
func TestATornLastLineInDoubtStays(t *testing.T) {
	for name, tc := range map[string]struct {
		head func(s *Service, st api.MemoryStatus) Store
		edit func(t *testing.T, path string)
		want string
	}{
		"the database is past it": {head: func(s *Service, st api.MemoryStatus) Store { return headAt{s.Store, 11, "x", nil} },
			want: "the database is at seq 11"},
		"another chain": {head: func(s *Service, st api.MemoryStatus) Store { return headAt{s.Store, 10, "x", nil} }, want: "diverged"},
		"no database": {head: func(s *Service, st api.MemoryStatus) Store {
			return headAt{s.Store, 0, "", errors.New("connection refused")}
		}, want: "connection refused"},
		"a broken line in the middle too": {edit: func(t *testing.T, path string) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			b[bytes.IndexByte(b, '\n')+10] ^= 1
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: "chain broken at 2026-12.jsonl:2"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			history(t, s)
			st := s.Status(ctx)
			journaled(t, s)
			path, _ := tear(t, s, 40)
			if tc.edit != nil {
				tc.edit(t, path)
			}
			if tc.head != nil {
				s.Store = tc.head(s, st)
			}
			s.Close()
			before := journalBytes(t, s)
			for verb, err := range map[string]error{"open": s.Open(ctx), "remember": second(s.Remember(ctx, op, lesson("After", "Behind the tear.")))} {
				if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: %v, want %q", verb, err, tc.want)
				}
				if tc.edit == nil && !strings.Contains(err.Error(), "docs/memory.md") {
					t.Errorf("%s names no way out: %v", verb, err)
				}
			}
			if !bytes.Equal(journalBytes(t, s), before) || len(setAside(t, s)) != 0 {
				t.Error("a journal in doubt was changed")
			}
		})
	}
}
