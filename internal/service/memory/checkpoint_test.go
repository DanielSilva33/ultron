package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

func heap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func allocated(f func()) int64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return int64(b.TotalAlloc - a.TotalAlloc)
}

// drainStore takes a replay's ops without a database, sampling the live heap
// as they pass: what the service holds while it streams.
type drainStore struct {
	Store
	base, peak int64
	ops        int
}

func (d *drainStore) drain(ops iter.Seq2[domain.MemoryOp, error]) error {
	for _, err := range ops {
		if err != nil {
			return err
		}
		if d.ops++; d.ops%5000 == 0 {
			d.peak = max(d.peak, heap()-d.base)
		}
	}
	return nil
}

func (d *drainStore) ApplyEach(_ context.Context, ops iter.Seq2[domain.MemoryOp, error], _ map[string]bool, _ bool) error {
	return d.drain(ops)
}

func (d *drainStore) Project(_ context.Context, ops iter.Seq2[domain.MemoryOp, error], _ map[string]bool) (have, want []domain.Memory, err error) {
	return nil, nil, d.drain(ops)
}

// ULT-22b2c scope 3: over a journal of 50 000 lines, status, a write and the
// quota read no line once the brain has started, and a replay and a verify
// stream the lines without holding them. Then one byte of the oldest record
// changes, size and mtime kept: the very next status and write refuse it.
func TestServiceCallsOverABigJournalReadNoLine(t *testing.T) {
	const lines, mib = 50_000, 1 << 20
	s, su := newStore(t)
	at := s.now()
	batch := make([]journal.Line, lines)
	for i := range batch {
		m := domain.Memory{ID: fmt.Sprintf("mem_%026d", i), Kind: domain.KindLesson, Scope: "project:demo-app", Title: "Bulk", Lang: "en",
			Body: fmt.Sprintf("Bulk memory %d. %s", i, strings.Repeat("A line of memory. ", 12)), Origin: string(op),
			Tier: domain.TierRecord, Status: domain.MemoryActive, AuthorPrincipal: "class:" + string(op), RecordedAt: at, ValidFrom: at}
		batch[i] = journal.Line{TS: at.Format(journal.TimeLayout), Op: journal.OpRemember, ID: m.ID, By: string(op), Rec: m.JSON()}
	}
	j, err := journal.Start(s.journalDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Init(batch); err != nil {
		t.Fatal(err)
	}
	_, sum := j.Head()
	_ = j.Close()
	batch = nil
	// The rows are not the point: the database only says it applied them.
	if _, err := su.Exec(ctx, `UPDATE memory_journal_head SET seq = $1, sum = $2`, lines, sum); err != nil {
		t.Fatal(err)
	}
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if got := allocated(func() { _, _ = journal.Read(s.journalDir()) }); got < 20*mib {
		t.Fatalf("anchor: reading the journal allocates per line: %d bytes", got)
	}
	// A call's own work (SQL, lint, JSON) is well under 4 MiB, race
	// detector included; one read of this journal is over 20.
	within := func(what string, f func()) {
		t.Helper()
		if got := allocated(f); got > 4*mib {
			t.Errorf("%s allocated %d bytes (want under %d): it read the journal", what, got, 4*mib)
		}
	}
	within("status", func() {
		if st := s.Status(ctx); st.State != "ok" || st.JournalSeq != lines {
			t.Fatalf("status: %+v", st)
		}
	})
	within("a write", func() { must(t)(s.Remember(ctx, op, lesson("After", "A memory written after fifty thousand others."))) })
	propose(t, s, agent, "First", "The first proposal reads the journal once to count the day.", "")
	within("the quota of a second proposal", func() {
		propose(t, s, agent, "Second", "The second proposal counts from what the first one read.", "")
	})

	real := s.Store
	d := &drainStore{Store: real, base: heap()}
	s.Store = d
	if r, err := s.Replay(ctx, op, false); err != nil || r.Seq != lines+3 {
		t.Fatalf("replay: %+v %v", r, err)
	}
	if v := s.Verify(ctx); v.State != "ok" {
		t.Fatalf("verify: %+v", v)
	}
	if d.ops != 2*(lines+3) || d.peak > 2*mib {
		t.Errorf("replay and verify streamed %d ops (want %d) with %d live bytes over the baseline (want under %d)",
			d.ops, 2*(lines+3), d.peak, 2*mib)
	}
	s.Store = real

	names, _ := filepath.Glob(filepath.Join(s.journalDir(), "*.jsonl"))
	if len(names) != 1 {
		t.Fatalf("anchor: one journal file, got %v", names)
	}
	fi, _ := os.Stat(names[0])
	head := make([]byte, 4096)
	f, err := os.OpenFile(names[0], os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.ReadAt(head, 0)
	i := bytes.Index(head, []byte("A line of memory"))
	if i < 0 {
		t.Fatal("anchor: the first record is in the first block")
	}
	if _, err := f.WriteAt([]byte("a"), int64(i)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.Chtimes(names[0], fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.Stat(names[0]); now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		t.Fatal("anchor: size and mtime are as before the edit")
	}
	if st := s.Status(ctx); st.State != "broken" || !strings.Contains(st.Reason, ":1: sum mismatch") {
		t.Errorf("status after an edit of the oldest line: %+v", st)
	}
	if _, err := s.Remember(ctx, op, lesson("Late", "A write after the journal was edited.")); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a write after an edit of the oldest line: %v", err)
	}
	if v := s.Verify(ctx); v.State != "broken" {
		t.Errorf("verify after an edit of the oldest line: %+v", v)
	}
	// An expiry pass with nothing to expire appends no line: the check
	// before it is what refuses.
	if n, err := s.Expire(ctx); !errors.Is(err, ErrUnavailable) || n != 0 {
		t.Errorf("an expiry pass after an edit of the oldest line: %d %v", n, err)
	}
}
