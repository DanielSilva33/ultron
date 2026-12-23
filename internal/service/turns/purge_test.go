package turns

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type fakePurge struct {
	got    []domain.TurnPurge
	cutoff []time.Time
}

func (f *fakePurge) PurgeTurns(_ context.Context, w domain.TurnPurge, _ bool) (int64, error) {
	f.got = append(f.got, w)
	return 3, nil
}

func (f *fakePurge) SweepTurns(_ context.Context, c time.Time) (int64, error) {
	f.cutoff = append(f.cutoff, c)
	return 0, nil
}

func TestPurgeTakesExactlyOneSelector(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	f := &fakePurge{}
	p := Purger{Store: f, Now: func() time.Time { return now }}
	for name, r := range map[string]api.TurnPurgeRequest{
		"none":    {},
		"two":     {Session: "s-1", Project: "demo-app"},
		"future":  {Before: "2026-12-03"},
		"no date": {Before: "last week"},
		"session": {Session: "a b"},
		"project": {Project: "../x"},
	} {
		if _, err := p.Purge(context.Background(), r); !errors.Is(err, ErrInvalid) || len(f.got) != 0 {
			t.Errorf("%s: err %v, store calls %d", name, err, len(f.got))
		}
	}
	if res, err := p.Purge(context.Background(), api.TurnPurgeRequest{Before: "2026-12-01"}); err != nil || res.Turns != 3 || !f.got[0].Before.Equal(now.AddDate(0, 0, -1)) {
		t.Fatalf("before = %+v, %v, %+v", res, err, f.got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p.Run(ctx, nil, 0, log)
	if len(f.cutoff) != 0 {
		t.Fatal("retention 0 deleted turns")
	}
	p.Run(ctx, nil, 48*time.Hour, log)
	if len(f.cutoff) != 1 || !f.cutoff[0].Equal(now.AddDate(0, 0, -2)) {
		t.Fatalf("cutoff = %v", f.cutoff)
	}
}
