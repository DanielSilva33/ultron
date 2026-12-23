package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

type fakeStore struct {
	cutoffs []time.Time
	limits  []int
	left    int64
	err     error
	done    chan struct{}
}

func (s *fakeStore) SweepLimitSamples(_ context.Context, cutoff time.Time, limit int) (int64, error) {
	s.cutoffs = append(s.cutoffs, cutoff)
	s.limits = append(s.limits, limit)
	if s.done != nil {
		s.done <- struct{}{}
	}
	n := min(s.left, int64(limit))
	s.left -= n
	return n, s.err
}

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func lastLog(t *testing.T, b *bytes.Buffer) map[string]any {
	t.Helper()
	lines := bytes.Split(bytes.TrimSpace(b.Bytes()), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("want one log line, got %q", b.String())
	}
	var m map[string]any
	if err := json.Unmarshal(lines[0], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A pass batches until a short batch, at the one-year cutoff by default.
func TestPassBatchesUntilShort(t *testing.T) {
	var logs bytes.Buffer
	st := &fakeStore{left: 7}
	s := Service{Sweep: st.SweepLimitSamples, Log: slog.New(slog.NewJSONHandler(&logs, nil)), Now: func() time.Time { return now }, Batch: 3}
	n, err := s.Pass(context.Background())
	if err != nil || n != 7 || len(st.limits) != 3 {
		t.Fatalf("deleted %d in %d batches (%v), want 7 in 3", n, len(st.limits), err)
	}
	for _, c := range st.cutoffs {
		if !c.Equal(now.Add(-domain.LimitSampleRetention)) {
			t.Errorf("cutoff %v", c)
		}
	}
	if l := lastLog(t, &logs); l["msg"] != "retention_pass" || l["level"] != "INFO" || l["deleted"] != 7.0 || l["batches"] != 3.0 {
		t.Errorf("log %v", l)
	}

	// Nothing to delete: one batch, debug only.
	logs.Reset()
	if n, err := s.Pass(context.Background()); err != nil || n != 0 || logs.Len() != 0 {
		t.Errorf("idle pass deleted %d (%v) log %q", n, err, logs.String())
	}
}

// MaxBatches bounds one pass; the rest waits for the next tick.
func TestPassIsBounded(t *testing.T) {
	st := &fakeStore{left: 100}
	s := Service{Sweep: st.SweepLimitSamples, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)), Now: func() time.Time { return now },
		Keep: time.Hour, Batch: 10, MaxBatches: 2}
	if n, _ := s.Pass(context.Background()); n != 20 || st.left != 80 {
		t.Errorf("deleted %d, left %d; want 20, 80", n, st.left)
	}
	if !st.cutoffs[0].Equal(now.Add(-time.Hour)) {
		t.Errorf("cutoff %v", st.cutoffs[0])
	}
}

func TestPassLogsError(t *testing.T) {
	var logs bytes.Buffer
	st := &fakeStore{left: 50, err: errors.New("boom")}
	s := Service{Sweep: st.SweepLimitSamples, Log: slog.New(slog.NewJSONHandler(&logs, nil)), Now: func() time.Time { return now }, Batch: 10}
	if _, err := s.Pass(context.Background()); err == nil || len(st.limits) != 1 {
		t.Errorf("error %v after %d batches; want an error after 1", err, len(st.limits))
	}
	if l := lastLog(t, &logs); l["level"] != "ERROR" || l["error"] != "boom" {
		t.Errorf("log %v", l)
	}
}

// Run sweeps at start, before any tick arrives.
func TestRunPassesAtStart(t *testing.T) {
	st := &fakeStore{left: 5, done: make(chan struct{})}
	s := Service{Sweep: st.SweepLimitSamples, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)), Now: func() time.Time { return now }}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx, make(chan time.Time)); close(stopped) }()
	<-st.done
	cancel()
	<-stopped
	if len(st.cutoffs) == 0 || !st.cutoffs[0].Equal(now.Add(-domain.LimitSampleRetention)) || st.left != 0 {
		t.Errorf("cutoffs %v, left %d", st.cutoffs, st.left)
	}
}

// Run passes at start and once per tick, and returns when ctx ends.
func TestRunPassesPerTick(t *testing.T) {
	st := &fakeStore{done: make(chan struct{})}
	s := Service{Sweep: st.SweepLimitSamples, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)), Now: func() time.Time { return now }}
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx, ticks); close(stopped) }()
	<-st.done // the boot pass
	for range 2 {
		ticks <- now
		<-st.done
	}
	cancel()
	<-stopped
	if len(st.cutoffs) != 3 {
		t.Errorf("passes %d", len(st.cutoffs))
	}
}
