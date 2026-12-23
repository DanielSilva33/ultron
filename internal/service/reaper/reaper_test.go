package reaper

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
	cutoffs []domain.ReapCutoffs
	res     domain.ReapResult
	err     error
	done    chan struct{}
}

func (s *fakeStore) Reap(_ context.Context, cutoff domain.ReapCutoffs) (domain.ReapResult, error) {
	s.cutoffs = append(s.cutoffs, cutoff)
	if s.done != nil {
		s.done <- struct{}{}
	}
	return s.res, s.err
}

type fakeNotify struct{ runs [][]string }

func (n *fakeNotify) Committed(runs, _ []string) { n.runs = append(n.runs, runs) }

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func logLines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range bytes.Split(bytes.TrimSpace(b.Bytes()), []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestPassUsesClockAndNotifies(t *testing.T) {
	var logs bytes.Buffer
	st := &fakeStore{res: domain.ReapResult{IDs: []string{"a1", "s1"}, Inactive: 1, SessionEnded: 1}}
	n := &fakeNotify{}
	s := Service{Store: st, Notify: n, Log: slog.New(slog.NewJSONHandler(&logs, nil)),
		Now: func() time.Time { return now }, After: 7 * time.Minute, OpenToolAfter: 45 * time.Minute}
	if _, err := s.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.cutoffs) != 1 || !st.cutoffs[0].Quiet.Equal(now.Add(-7*time.Minute)) ||
		!st.cutoffs[0].OpenTool.Equal(now.Add(-45*time.Minute)) {
		t.Errorf("cutoffs %v", st.cutoffs)
	}
	if len(n.runs) != 1 || len(n.runs[0]) != 2 {
		t.Errorf("notified %v", n.runs)
	}
	l := logLines(t, &logs)
	if len(l) != 1 || l[0]["msg"] != "reaper_pass" || l[0]["killed"] != 2.0 || l[0]["inactive"] != 1.0 ||
		l[0]["session_ended"] != 1.0 || l[0]["level"] != "INFO" {
		t.Errorf("log %v", l)
	}

	// A run linked to its item is news too.
	logs.Reset()
	st.res = domain.ReapResult{Linked: []string{"a2"}}
	if _, err := s.Pass(context.Background()); err != nil || len(n.runs) != 2 || len(n.runs[1]) != 1 {
		t.Errorf("notified %v, %v", n.runs, err)
	}
	if l := logLines(t, &logs); len(l) != 1 || l[0]["linked"] != 1.0 || l[0]["level"] != "INFO" {
		t.Errorf("log %v", l)
	}
	n.runs, st.cutoffs = n.runs[:1], st.cutoffs[:1]

	// Nothing killed: nobody is told, and the line drops to debug.
	logs.Reset()
	st.res = domain.ReapResult{}
	s.After, s.OpenToolAfter = 0, 0
	if _, err := s.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !st.cutoffs[1].Quiet.Equal(now.Add(-domain.DefaultReapAfter)) ||
		!st.cutoffs[1].OpenTool.Equal(now.Add(-domain.DefaultReapOpenToolAfter)) || len(n.runs) != 1 || logs.Len() != 0 {
		t.Errorf("idle pass: cutoff %v notified %d log %q", st.cutoffs[1], len(n.runs), logs.String())
	}

	st.err = errors.New("boom")
	if _, err := s.Pass(context.Background()); err == nil {
		t.Error("store error swallowed")
	}
	if l := logLines(t, &logs); len(l) != 1 || l[0]["level"] != "ERROR" || l[0]["error"] != "boom" {
		t.Errorf("error log %v", l)
	}
}

// Run passes once per tick and returns when ctx ends; ticks are fed by hand.
func TestRunPassesPerTick(t *testing.T) {
	st := &fakeStore{done: make(chan struct{})}
	s := Service{Store: st, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)), Now: func() time.Time { return now }}
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx, ticks); close(stopped) }()
	for range 2 {
		ticks <- now
		<-st.done
	}
	cancel()
	<-stopped
	if len(st.cutoffs) != 2 {
		t.Errorf("passes %d", len(st.cutoffs))
	}
}
