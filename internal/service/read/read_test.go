package read

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

type fakeStore struct {
	f     api.RunFilter
	runs  []api.AgentRun
	usage map[string]api.Tokens
	since time.Time
	limit int
}

func (s *fakeStore) Projects(_ context.Context, _ api.ProjectWindow, n int) ([]api.ProjectSummary, error) {
	s.limit = n
	return nil, nil
}
func (s *fakeStore) Project(context.Context, string, api.ProjectWindow) (api.ProjectSummary, bool, error) {
	return api.ProjectSummary{}, false, nil
}
func (s *fakeStore) Sessions(context.Context, string, int) ([]api.Session, error) { return nil, nil }
func (s *fakeStore) ToolRuns(context.Context, string, int) ([]api.ToolRun, error) { return nil, nil }
func (s *fakeStore) Runs(_ context.Context, f api.RunFilter) ([]api.AgentRun, error) {
	s.f = f
	return s.runs, nil
}
func (s *fakeStore) UsageByDay(_ context.Context, since time.Time) (map[string]api.Tokens, error) {
	s.since = since
	return s.usage, nil
}
func (s *fakeStore) SessionUsage(_ context.Context, session string) ([]api.UsageBucket, error) {
	return []api.UsageBucket{{Agent: session}}, nil
}

func (s *fakeStore) RunDetail(_ context.Context, id string, n int) (api.RunDetail, bool, error) {
	s.limit = n
	return api.RunDetail{Run: api.AgentRun{ID: id}}, id == "agent-1", nil
}
func (s *fakeStore) Limits(_ context.Context, now time.Time) (api.Limits, error) {
	s.since = now
	return api.Limits{Meters: []api.LimitMeter{}}, nil
}

var now = time.Date(2026, 12, 17, 15, 4, 5, 0, time.UTC)

func TestRunsValidates(t *testing.T) {
	st := &fakeStore{}
	s := Service{Store: st, Now: func() time.Time { return now }}
	ctx := context.Background()
	for name, q := range map[string]RunQuery{
		"status":   {Status: "stopped"},
		"both":     {Live: true, Stale: true},
		"project":  {Project: "a/b"},
		"model":    {Model: "op us"},
		"session":  {Session: "s 1"},
		"q long":   {Q: strings.Repeat("x", 65)},
		"q ctl":    {Q: "a\x00"},
		"q C1":     {Q: "a\u009b31m"},
		"slug C1":  {Project: "demo\u0085app"},
		"limit":    {Limit: MaxRunLimit + 1},
		"cursor":   {Cursor: "!!"},
		"cursor 2": {Cursor: "bm90LWEtY3Vyc29y"},
	} {
		if _, _, err := s.Runs(ctx, q); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := s.Runs(ctx, RunQuery{Live: true}); err != nil || st.f.Limit != DefaultLimit || !st.f.LiveSince.Equal(now.Add(-LiveWindow)) {
		t.Errorf("defaults: %+v %v", st.f, err)
	}
	if _, _, err := s.Runs(ctx, RunQuery{Status: "killed"}); err != nil || st.f.Status != "killed" {
		t.Errorf("killed is a status: %+v %v", st.f, err)
	}
	want := api.StaleCutoffs{Quiet: now.Add(-10 * time.Minute), OpenTool: now.Add(-time.Hour), KilledSince: now.Add(-24 * time.Hour)}
	if _, _, err := s.Runs(ctx, RunQuery{Stale: true}); err != nil || st.f.Stale == nil || *st.f.Stale != want || st.f.LiveSince != nil {
		t.Errorf("stale default: %+v %v", st.f.Stale, err)
	}
	s.StaleAfter, s.StaleOpenToolAfter = 3*time.Minute, 20*time.Minute
	want = api.StaleCutoffs{Quiet: now.Add(-3 * time.Minute), OpenTool: now.Add(-20 * time.Minute), KilledSince: now.Add(-24 * time.Hour)}
	if _, _, err := s.Runs(ctx, RunQuery{Stale: true}); err != nil || *st.f.Stale != want {
		t.Errorf("stale configured: %+v %v", st.f.Stale, err)
	}
	if _, err := s.Project(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing project: %v", err)
	}
}

// A full page yields a cursor that decodes back to its last run.
func TestRunsCursorRoundTrip(t *testing.T) {
	started := now.Add(-time.Hour).Add(123 * time.Nanosecond)
	st := &fakeStore{runs: []api.AgentRun{{ID: "x"}, {ID: "agent-1", StartedAt: started}}}
	s := Service{Store: st, Now: func() time.Time { return now }}
	_, next, err := s.Runs(context.Background(), RunQuery{Limit: 2})
	if err != nil || next == "" {
		t.Fatalf("next %q %v", next, err)
	}
	if _, _, err := s.Runs(context.Background(), RunQuery{Limit: 3, Cursor: next}); err != nil {
		t.Fatal(err)
	}
	if st.f.After == nil || st.f.After.ID != "agent-1" || !st.f.After.StartedAt.Equal(started) {
		t.Errorf("after: %+v", st.f.After)
	}
	if _, next, _ := s.Runs(context.Background(), RunQuery{Limit: 3}); next != "" {
		t.Errorf("short page has a cursor")
	}
}

func TestSpendFillsSevenDays(t *testing.T) {
	st := &fakeStore{usage: map[string]api.Tokens{"2026-12-17": {Input: 3}, "2026-12-11": {Output: 4}}}
	s := Service{Store: st, Now: func() time.Time { return now }}
	sp, err := s.Spend(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Daily) != 7 || sp.Daily[0].Day != "2026-12-11" || sp.Daily[6].Day != "2026-12-17" ||
		sp.TodayTokens.Input != 3 || sp.WeekTokens != (api.Tokens{Input: 3, Output: 4}) || sp.TodayUSD != nil {
		t.Errorf("spend: %+v", sp)
	}
	if !st.since.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("since %v", st.since)
	}
	if _, err := s.Projects(context.Background(), 0); err != nil || st.limit != MaxProjects {
		t.Errorf("projects default limit %d (ULT-06's CLI reads one page)", st.limit)
	}
}

func TestLimitsReadsAsOfNow(t *testing.T) {
	st := &fakeStore{}
	s := Service{Store: st, Now: func() time.Time { return now.In(time.FixedZone("x", 3600)) }}
	if _, err := s.Limits(context.Background()); err != nil || !st.since.Equal(now) || st.since.Location() != time.UTC {
		t.Errorf("limits as of %v (want %v UTC): %v", st.since, now, err)
	}
}

func TestRunValidatesAndMapsMissing(t *testing.T) {
	st := &fakeStore{}
	s := Service{Store: st}
	ctx := context.Background()
	if d, err := s.Run(ctx, "agent-1"); err != nil || d.Run.ID != "agent-1" || st.limit != cardEvents {
		t.Errorf("found: %+v %v (events %d)", d, err, st.limit)
	}
	if _, err := s.Run(ctx, "agent-2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	for _, id := range []string{"", "a b", strings.Repeat("x", 129)} {
		if _, err := s.Run(ctx, id); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestSessionUsageValidatesID(t *testing.T) {
	svc := Service{Store: &fakeStore{}}
	for _, id := range []string{"", "a b", strings.Repeat("s", 129)} {
		if _, err := svc.SessionUsage(context.Background(), id); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", id, err)
		}
	}
	if b, err := svc.SessionUsage(context.Background(), "s-1"); err != nil || len(b) != 1 || b[0].Agent != "s-1" {
		t.Fatalf("%+v %v", b, err)
	}
}
