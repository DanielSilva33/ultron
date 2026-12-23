package runstart

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type store struct {
	runs  []domain.RunStart
	moves []domain.StartMove
}

func (s *store) RunStarts(context.Context) ([]domain.RunStart, error) { return s.runs, nil }
func (s *store) Predated(_ context.Context, slack time.Duration) (domain.Predated, error) {
	return domain.Predated{Sessions: int(slack / time.Second), MainRuns: 2, Projects: 3}, nil
}
func (s *store) MoveStarts(_ context.Context, m []domain.StartMove) (int, error) {
	s.moves = append(s.moves, m...)
	return len(m), nil
}

var t0 = time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)

func after(d time.Duration) *time.Time { v := t0.Add(d); return &v }

func TestStartsJudgesByTheOldestProof(t *testing.T) {
	const h, m, s = time.Hour, time.Minute, time.Second
	const copied, unknown = true, false
	for name, c := range map[string]struct {
		live, event, call *time.Time
		inherited         bool
		to                *time.Time
		verdict           string // what corrects it, or why nothing does
		early             int
	}{
		"live start":                {after(h), after(h), after(h + s), unknown, after(h), "start", 1},
		"live start, no call":       {after(h), after(h), nil, unknown, after(h), "start", 0},
		"live start at the slack":   {after(5 * s), after(5 * s), nil, copied, nil, "right", 0},
		"live start past the slack": {after(6 * s), after(6 * s), nil, unknown, after(6 * s), "start", 0},
		"call only":                 {nil, nil, after(h), copied, after(h), "usage", 1},
		"call at its slack":         {nil, nil, after(2 * m), copied, nil, "right", 0},
		"call after its own event":  {nil, after(h - 10*m), after(h), copied, after(h - 10*m), "usage", 1},
		"call before its own event": {nil, after(h + m), after(h), copied, after(h), "usage", 1},
		"slow call, event in time":  {nil, after(m), after(h), copied, nil, "right", 1},
		// What a new backfill stores for a run whose first call was slow.
		"slow call, own start":       {nil, nil, after(3 * m), unknown, after(3 * m), "usage_not_inherited", 1},
		"events only":                {nil, after(h), nil, copied, after(h), "events_only", 0},
		"call before the live start": {after(2 * h), after(2 * h), after(h), copied, after(h), "usage_over_start", 1},
		"call at the live slack":     {after(h), after(h), after(h - 5*s), unknown, after(h), "start", 1},
		"call past the live slack":   {after(h), after(h), after(h - 6*s), unknown, after(h - 6*s), "usage_over_start", 1},
		"event before live start":    {after(2 * h), after(h), after(2*h + s), copied, after(h), "event_over_start", 1},
		"right, resumed later":       {after(2 * h), after(2 * h), after(s), unknown, nil, "right", 0},
		"right, slow first call":     {after(0), after(0), after(3 * m), unknown, nil, "right", 1},
		"stored later than both":     {after(-h), after(-h), after(-m), unknown, after(-h), "late", 0},
		"stored later than its call": {nil, after(0), after(-5 * m), unknown, after(-5 * m), "late", 0},
		"late, a hook saw it start":  {after(0), after(0), after(-6 * s), unknown, after(-6 * s), "late", 0},
		"late at the slack":          {nil, after(0), after(-5 * s), unknown, nil, "right", 0},
		"no proof":                   {nil, nil, nil, copied, nil, "no_evidence", 0},
	} {
		svc := Service{Read: &store{runs: []domain.RunStart{{Run: "a", Stored: t0, LiveStart: c.live, FirstEvent: c.event, FirstCall: c.call, Inherited: c.inherited}}}}
		got, err := svc.Starts(context.Background())
		if err != nil || got.Runs != 1 || got.Early != c.early || got.Right+len(got.Fixes)+len(got.Looks) != 1 {
			t.Errorf("%s: %+v, %v", name, got, err)
			continue
		}
		verdict, to := "right", (*time.Time)(nil)
		if len(got.Fixes) == 1 {
			verdict, to = got.Fixes[0].By, &got.Fixes[0].To
		} else if len(got.Looks) == 1 {
			verdict, to = got.Looks[0].Why, got.Looks[0].To
		}
		if len(got.Fixes) == 1 && got.Fixes[0].Called != (c.call != nil) {
			t.Errorf("%s: called = %t", name, got.Fixes[0].Called)
		}
		if verdict != c.verdict || (to == nil) != (c.to == nil) || to != nil && !to.Equal(*c.to) {
			t.Errorf("%s: %s to %v, want %s to %v", name, verdict, to, c.verdict, c.to)
		}
	}
}

// Inherited lists a copied start whatever the verdict: one within the slack
// of its own events is right, and still a copy. Empty is [], not null: null
// is a brain that does not know the field.
func TestStartsListsTheInherited(t *testing.T) {
	s := Service{Read: &store{runs: []domain.RunStart{
		{Run: "fix", Stored: t0, FirstCall: after(time.Hour), Inherited: true}, {Run: "own", Stored: t0, FirstCall: after(time.Second)}, {Run: "near", Stored: t0, FirstCall: after(time.Second), Inherited: true}}}}
	if got, err := s.Starts(context.Background()); err != nil || strings.Join(got.Inherited, ",") != "fix,near" {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := (Service{Read: &store{}}).Starts(context.Background()); err != nil || got.Inherited == nil {
		t.Errorf("none: %+v, %v", got, err)
	}
}

func TestStartsListsTheWidestGapFirst(t *testing.T) {
	s := Service{Read: &store{runs: []domain.RunStart{
		{Run: "small", Stored: t0, LiveStart: after(time.Minute)}, {Run: "b", Stored: t0, LiveStart: after(time.Hour)}, {Run: "a", Stored: t0, LiveStart: after(time.Hour)}}}}
	got, err := s.Starts(context.Background())
	if err != nil || got.Predated != (api.Predated{Sessions: 5, MainRuns: 2, Projects: 3}) || len(got.Fixes) != 3 || got.Fixes[0].Run+got.Fixes[1].Run+got.Fixes[2].Run != "absmall" {
		t.Errorf("%+v, %v", got, err)
	}
	s = Service{Read: &store{runs: []domain.RunStart{{Run: "none", Stored: t0},
		{Run: "small", Stored: t0, LiveStart: after(2 * time.Hour), FirstCall: after(time.Hour)}, {Run: "wide", Stored: t0, LiveStart: after(3 * time.Hour), FirstCall: after(2 * time.Hour)}, {Run: "late", Stored: t0, FirstCall: after(-90 * time.Minute)}}}}
	if got, err = s.Starts(context.Background()); err != nil || len(got.Looks) != 4 || got.Looks[0].Run+got.Looks[1].Run+got.Looks[2].Run+got.Looks[3].Run != "widelatesmallnone" {
		t.Errorf("%+v, %v", got.Looks, err)
	}
}

func TestMoveRefusesABadRequestWhole(t *testing.T) {
	good := api.StartMove{Run: "a", From: t0, To: t0.Add(time.Hour)}
	many := make([]api.StartMove, api.MaxStartMoves+1)
	for i := range many {
		many[i] = good
		many[i].Run = strings.Repeat("x", 1+i%100) + strings.Repeat("y", i/100)
	}
	for name, m := range map[string][]api.StartMove{
		"none": nil, "too many": many, "no run": {{From: t0, To: t0}}, "NUL": {{Run: "a\x00", From: t0, To: t0}},
		"no from": {{Run: "a", To: t0}}, "no to": {{Run: "a", From: t0}}, "twice": {good, good},
	} {
		st := &store{}
		if _, err := (Service{Write: st}).Move(context.Background(), api.StartMovesRequest{Moves: m}); !errors.Is(err, ErrInvalid) || len(st.moves) != 0 {
			t.Errorf("%s: %v, wrote %v", name, err, st.moves)
		}
	}
	st := &store{}
	if r, err := (Service{Write: st}).Move(context.Background(), api.StartMovesRequest{Moves: []api.StartMove{good}}); err != nil || r.Moved != 1 || st.moves[0] != domain.StartMove(good) {
		t.Errorf("%+v, %v", r, err)
	}
}
