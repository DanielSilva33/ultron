package stream

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestHubDropsFullSubscriberWithoutBlocking(t *testing.T) {
	h := NewHub(2, 2)
	slow, _ := h.Subscribe()
	fast, _ := h.Subscribe()
	if _, err := h.Subscribe(); err != ErrFull {
		t.Fatalf("third subscriber: %v", err)
	}
	for i := range 3 {
		h.Publish([]byte{byte('a' + i)})
		<-fast.C
	}
	if h.Len() != 1 || h.Dropped() != 1 {
		t.Fatalf("len %d dropped %d", h.Len(), h.Dropped())
	}
	n := 0
	for range slow.C {
		n++
	}
	if n != 2 {
		t.Errorf("slow got %d buffered events before its channel closed", n)
	}
	h.Unsubscribe(slow) // after a drop: no double close
	h.Close()
	if _, ok := <-fast.C; ok {
		t.Error("close left a subscriber open")
	}
	if _, err := h.Subscribe(); err != ErrClosed {
		t.Errorf("subscribe after close: %v", err)
	}
}

type fakeLoader struct {
	mu     sync.Mutex
	runs   map[string]api.AgentRun
	tools  map[string]api.ToolRun
	limits api.Limits
	calls  int
}

func (f *fakeLoader) Limits(context.Context, time.Time) (api.Limits, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.limits, nil
}

func (f *fakeLoader) RunsByID(_ context.Context, ids []string) ([]api.AgentRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var out []api.AgentRun
	for _, id := range ids {
		if r, ok := f.runs[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeLoader) ToolRunsByID(_ context.Context, ids []string) ([]api.ToolRun, error) {
	var out []api.ToolRun
	for _, id := range ids {
		if r, ok := f.tools[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func next(t *testing.T, s *Sub) map[string]any {
	t.Helper()
	select {
	case ev := <-s.C:
		var m map[string]any
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	case <-time.After(time.Second):
		t.Fatal("no event within 1 s")
		return nil
	}
}

func TestFeedSequence(t *testing.T) {
	ended := time.Date(2026, 12, 17, 10, 0, 9, 0, time.UTC)
	l := &fakeLoader{runs: map[string]api.AgentRun{"a1": {ID: "a1", Status: "running"}},
		tools: map[string]api.ToolRun{"e1": {ID: "e1"}}}
	h := NewHub(4, 16)
	f := NewFeed(h, l, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)

	f.Committed([]string{"a1"}, nil) // no subscriber: nothing is loaded
	time.Sleep(50 * time.Millisecond)
	l.mu.Lock()
	if l.calls != 0 {
		t.Errorf("loaded with no subscriber")
	}
	l.mu.Unlock()

	s, _ := h.Subscribe()
	f.Committed([]string{"a1"}, []string{"e1"})
	if m := next(t, s); m["type"] != api.EventRunStarted || m["run"].(map[string]any)["id"] != "a1" {
		t.Errorf("first: %v", m)
	}
	if m := next(t, s); m["type"] != api.EventToolFinished {
		t.Errorf("tool: %v", m)
	}
	// A Stop that closed an open call as denied moves tool_denied live.
	l.mu.Lock()
	l.runs["a1"] = api.AgentRun{ID: "a1", Status: "running", ToolDenied: 2}
	l.mu.Unlock()
	f.Committed([]string{"a1"}, nil)
	if m := next(t, s); m["type"] != api.EventRunProgress || m["run_id"] != "a1" || m["status"] != "running" || m["tool_denied"] != float64(2) {
		t.Errorf("progress: %v", m)
	}
	l.mu.Lock()
	l.runs["a1"] = api.AgentRun{ID: "a1", Status: "done", EndedAt: &ended}
	l.mu.Unlock()
	f.Committed([]string{"a1"}, nil)
	if m := next(t, s); m["type"] != api.EventRunProgress {
		t.Errorf("progress before finish: %v", m)
	}
	if m := next(t, s); m["type"] != api.EventRunFinished || m["status"] != "done" {
		t.Errorf("finished: %v", m)
	}
	// Usage lags behind Stop: a later commit of a finished run is progress
	// only, never a second run.started or run.finished.
	f.Committed([]string{"a1"}, nil)
	if m := next(t, s); m["type"] != api.EventRunProgress || m["run_id"] != "a1" {
		t.Errorf("commit after finish: %v", m)
	}
	select {
	case ev := <-s.C:
		t.Errorf("extra event after finish: %s", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}
}

// Committed runs on the ingest path: it must return at once even when the
// worker is not draining.
func TestFeedCommittedNeverBlocks(t *testing.T) {
	f := NewFeed(NewHub(1, 1), &fakeLoader{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	start := time.Now()
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	for range 1000 {
		f.Committed(ids, ids)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("1000 commits took %v", d)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs)+len(f.tools) > maxPending {
		t.Errorf("pending set grew past its cap")
	}
}

// The reaper's killed is a finish; a revived run (open again) is announced
// again when it ends for real.
func TestFeedKilledFinishesAndRevives(t *testing.T) {
	seen := time.Date(2026, 12, 17, 10, 0, 9, 0, time.UTC)
	l := &fakeLoader{runs: map[string]api.AgentRun{"a1": {ID: "a1", Status: "running"}}}
	h := NewHub(4, 16)
	f := NewFeed(h, l, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	s, _ := h.Subscribe()
	set := func(r api.AgentRun) {
		l.mu.Lock()
		l.runs["a1"] = r
		l.mu.Unlock()
		f.Committed([]string{"a1"}, nil)
	}
	set(api.AgentRun{ID: "a1", Status: "running"})
	if m := next(t, s); m["type"] != api.EventRunStarted {
		t.Fatalf("started: %v", m)
	}
	set(api.AgentRun{ID: "a1", Status: "killed", EndedAt: &seen})
	next(t, s) // progress
	if m := next(t, s); m["type"] != api.EventRunFinished || m["status"] != "killed" {
		t.Fatalf("killed: %v", m)
	}
	set(api.AgentRun{ID: "a1", Status: "running"})
	if m := next(t, s); m["type"] != api.EventRunProgress || m["status"] != "running" {
		t.Fatalf("revived: %v", m)
	}
	set(api.AgentRun{ID: "a1", Status: "done", EndedAt: &seen})
	next(t, s) // progress
	if m := next(t, s); m["type"] != api.EventRunFinished || m["status"] != "done" {
		t.Fatalf("finished after revive: %v", m)
	}
}

// A late SubagentStop turns a killed run into done with ended_at unchanged:
// the last run.finished must carry the final status.
func TestFeedKilledThenDoneReFinishes(t *testing.T) {
	seen := time.Date(2026, 12, 17, 10, 0, 9, 0, time.UTC)
	l := &fakeLoader{runs: map[string]api.AgentRun{}}
	h := NewHub(4, 16)
	f := NewFeed(h, l, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	s, _ := h.Subscribe()
	set := func(r api.AgentRun) {
		l.mu.Lock()
		l.runs["a1"] = r
		l.mu.Unlock()
		f.Committed([]string{"a1"}, nil)
	}
	set(api.AgentRun{ID: "a1", Status: "killed", EndedAt: &seen})
	next(t, s) // started
	if m := next(t, s); m["type"] != api.EventRunFinished || m["status"] != "killed" {
		t.Fatalf("killed: %v", m)
	}
	set(api.AgentRun{ID: "a1", Status: "done", EndedAt: &seen})
	next(t, s) // progress
	if m := next(t, s); m["type"] != api.EventRunFinished || m["status"] != "done" {
		t.Fatalf("killed then done: %v", m)
	}
	set(api.AgentRun{ID: "a1", Status: "done", EndedAt: &seen})
	next(t, s) // progress
	select {
	case ev := <-s.C:
		t.Errorf("same final status finished twice: %s", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestFeedLimitsUpdated(t *testing.T) {
	l := &fakeLoader{limits: api.Limits{Meters: []api.LimitMeter{{ID: "anthropic-plan", Windows: []api.LimitWindow{{Minutes: 10080}}}}}}
	h := NewHub(4, 16)
	f := NewFeed(h, l, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	s, _ := h.Subscribe()
	f.LimitsChanged()
	m := next(t, s)
	meters, _ := m["limits"].(map[string]any)["meters"].([]any)
	if m["type"] != api.EventLimitsUpdated || len(meters) != 1 || meters[0].(map[string]any)["id"] != "anthropic-plan" {
		t.Errorf("limits.updated: %v", m)
	}
	f.Committed([]string{"none"}, nil) // a run commit alone never re-sends limits
	select {
	case ev := <-s.C:
		t.Errorf("extra event: %s", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}
}

// TE-03a: a crossing reaches the existing feed as a tool.finished frame
// named after its main run's project.
func TestFeedPublishesCtxNotice(t *testing.T) {
	l := &fakeLoader{runs: map[string]api.AgentRun{"sess-1": {ID: "sess-1", ProjectSlug: "demo-app"}}}
	h := NewHub(4, 16)
	f := NewFeed(h, l, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	s, _ := h.Subscribe()
	f.CtxNotices([]domain.CtxNotice{{MessageID: "msg_1", Session: "sess-1", Ctx: 132_000, Threshold: 120_000}})
	m := next(t, s)
	tr, _ := m["tool_run"].(map[string]any)
	if m["type"] != api.EventToolFinished || tr["id"] != "ctx:msg_1" || tr["project_slug"] != "demo-app" ||
		tr["cmd_head"] != "main sess-1 ctx 132k > 120k: checkpoint + /clear" || tr["exit_code"] != nil {
		t.Fatalf("notice frame: %v", m)
	}
}
