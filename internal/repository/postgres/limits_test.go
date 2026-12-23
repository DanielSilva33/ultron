package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func limitsDB(t *testing.T) (app, ro *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	if _, err := Migrate(context.Background(), db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	return db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
}

func limit(meter domain.Meter, minutes int, util float64, resets time.Time, at time.Time) domain.LimitSample {
	return domain.LimitSample{Meter: meter, WindowMinutes: minutes, Utilization: util, ResetsAt: &resets, SampledAt: at}
}

func TestLimitsLatestPerWindow(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	p, rd := Projector{Pool: app}, Reader{Pool: ro}

	empty, err := rd.Limits(ctx, t0)
	if b, _ := json.Marshal(empty); err != nil || string(b) != `{"meters":[]}` {
		t.Fatalf("empty: %s %v", b, err)
	}
	first := []domain.LimitSample{
		limit(domain.MeterAnthropicPlan, 300, 40, t0.Add(2*time.Hour), t0),
		limit(domain.MeterAnthropicPlan, 10080, 80, t0.Add(48*time.Hour), t0),
		limit(domain.MeterOpenAIPlan, 10080, 12.5, t0.Add(-time.Minute), t0.Add(-time.Hour)), // past its reset
	}
	res, err := p.ProjectLimits(ctx, first)
	if err != nil || res.Accepted != 3 || !res.Changed {
		t.Fatalf("first: %+v %v", res, err)
	}
	// Idempotent retry: nothing new, no change to announce.
	if res, err := p.ProjectLimits(ctx, first); err != nil || res.Accepted != 0 || res.Duplicate != 3 || res.Changed {
		t.Fatalf("retry: %+v %v", res, err)
	}
	// An older sample arriving late is stored but is not the latest.
	if res, err := p.ProjectLimits(ctx, []domain.LimitSample{limit(domain.MeterAnthropicPlan, 300, 99, t0, t0.Add(-time.Minute))}); err != nil || res.Accepted != 1 || res.Changed {
		t.Fatalf("older: %+v %v", res, err)
	}
	// A newer seven-day-only sample moves that window alone.
	if res, err := p.ProjectLimits(ctx, []domain.LimitSample{limit(domain.MeterAnthropicPlan, 10080, 120, t0.Add(48*time.Hour), t0.Add(time.Minute))}); err != nil || !res.Changed {
		t.Fatalf("newer: %+v %v", res, err)
	}

	got, err := rd.Limits(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `{"meters":[` +
		`{"id":"anthropic-plan","sampled_at":"2026-12-17T10:01:00Z","windows":[` +
		`{"minutes":300,"utilization":40,"resets_at":"2026-12-17T12:00:00Z","sampled_at":"2026-12-17T10:00:00Z"},` +
		`{"minutes":10080,"utilization":120,"resets_at":"2026-12-19T10:00:00Z","sampled_at":"2026-12-17T10:01:00Z"}]},` +
		`{"id":"openai-plan","sampled_at":"2026-12-17T09:00:00Z","windows":[` +
		`{"minutes":10080,"utilization":null,"resets_at":"2026-12-17T09:59:00Z","sampled_at":"2026-12-17T09:00:00Z"}]}]}`
	if string(b) != want {
		t.Errorf("limits\n got %s\nwant %s", b, want)
	}
}

func TestLimitSampleConstraints(t *testing.T) {
	app, _ := limitsDB(t)
	ctx := context.Background()
	for name, s := range map[string]domain.LimitSample{
		"meter none":  limit(domain.MeterNone, 300, 1, t0, t0),
		"window 0":    limit(domain.MeterAnthropicPlan, 0, 1, t0, t0),
		"window huge": limit(domain.MeterAnthropicPlan, domain.MaxWindowMinutes+1, 1, t0, t0),
		"negative":    limit(domain.MeterAnthropicPlan, 300, -1, t0, t0),
	} {
		if _, err := (Projector{Pool: app}).ProjectLimits(ctx, []domain.LimitSample{s}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	noReset := domain.LimitSample{Meter: domain.MeterAnthropicPlan, WindowMinutes: 300, Utilization: 1, SampledAt: t0}
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, []domain.LimitSample{noReset}); err != nil {
		t.Errorf("null resets_at: %v", err)
	}
}

func TestLimitsReadUsesIndex(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, []domain.LimitSample{limit(domain.MeterAnthropicPlan, 300, 1, t0, t0)}); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, ro, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+limitsSQL, t0)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if text := strings.Join(lines, "\n"); !strings.Contains(text, "limit_sample_latest_idx") || strings.Contains(text, "Seq Scan") {
			t.Errorf("plan does not use limit_sample_latest_idx\n%s", text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLimitSampleGrants(t *testing.T) {
	_, ro := limitsDB(t)
	_, err := ro.Exec(context.Background(), `INSERT INTO limit_sample (meter, window_minutes, utilization, sampled_at) VALUES ('anthropic-plan', 300, 1, now())`)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("ultron_ro inserted a limit sample: %v", err)
	}
}

// A sample with no reset time is never stale: the CASE must not null it.
func TestLimitsReadKeepsUtilizationWithoutReset(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	s := domain.LimitSample{Meter: domain.MeterAnthropicPlan, WindowMinutes: 300, Utilization: 37, SampledAt: t0}
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, []domain.LimitSample{s}); err != nil {
		t.Fatal(err)
	}
	got, err := (Reader{Pool: ro}).Limits(ctx, t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if want := `{"meters":[{"id":"anthropic-plan","sampled_at":"2026-12-17T10:00:00Z","windows":[{"minutes":300,"utilization":37,"resets_at":null,"sampled_at":"2026-12-17T10:00:00Z"}]}]}`; string(b) != want {
		t.Errorf("limits\n got %s\nwant %s", b, want)
	}
}
