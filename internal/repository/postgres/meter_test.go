package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestMeterSamples(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	reset := t0.Add(5 * time.Hour)
	in := []domain.LimitSample{
		limit(domain.MeterAnthropicPlan, 300, 3, reset, t0.Add(2*time.Minute)),
		limit(domain.MeterAnthropicPlan, 300, 1, reset, t0),
		limit(domain.MeterAnthropicPlan, 300, 2, reset, t0.Add(time.Minute)),
		limit(domain.MeterAnthropicPlan, 300, 9, reset, t0.Add(-time.Hour)),                    // before since
		limit(domain.MeterAnthropicPlan, 300, 9, t0.Add(3*time.Minute), t0.Add(3*time.Minute)), // at its own reset
		limit(domain.MeterAnthropicPlan, 10080, 9, reset, t0),
		limit(domain.MeterOpenAIPlan, 300, 9, reset, t0),
		{Meter: domain.MeterAnthropicPlan, WindowMinutes: 300, Utilization: 9, SampledAt: t0.Add(4 * time.Minute)}, // no reset
	}
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, in); err != nil {
		t.Fatal(err)
	}
	rd := Reader{Pool: ro}
	got, err := rd.MeterSamples(ctx, domain.MeterAnthropicPlan, 300, t0, 10)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, s := range got {
		if s.Utilization != float64(i+1) || !s.SampledAt.Equal(t0.Add(time.Duration(i)*time.Minute)) || !s.ResetsAt.Equal(reset) {
			t.Errorf("sample %d: %+v", i, s)
		}
	}
	// The cap keeps the newest, still oldest first.
	if got, err := rd.MeterSamples(ctx, domain.MeterAnthropicPlan, 300, t0, 2); err != nil || len(got) != 2 || got[0].Utilization != 2 || got[1].Utilization != 3 {
		t.Fatalf("capped: %+v %v", got, err)
	}
}

func TestMeterUsage(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	if _, err := app.Exec(ctx, `INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac')`); err != nil {
		t.Fatal(err)
	}
	const ins = `INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
		cache_creation_tokens, cache_read_tokens, cache_write_5m_tokens, cache_write_1h_tokens, harness, backend)
		VALUES ($1, 'mac-1', 's', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`
	min := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	for _, r := range [][]any{
		{"before", "a", min(-1), 1000, 0, 0, 0, nil, nil, "claude-code", nil},
		{"on-cut-0", "a", min(0), 1, 10, 100, 1000, 60, 40, "claude-code", nil},
		{"in-0", "a", min(5), 2, 20, 200, 2000, nil, nil, "claude-code", "anthropic"}, // no TTL split
		{"other-model", "b", min(6), 4, 0, 0, 0, nil, nil, "claude-code", nil},
		{"on-cut-1", "a", min(10), 8, 0, 0, 0, nil, nil, "claude-code", nil}, // the later bucket
		{"codex", "a", min(11), 1000, 0, 0, 0, nil, nil, "codex", "openai"},
		{"local", "a", min(12), 1000, 0, 0, 0, nil, nil, "claude-code", "ollama"},
		{"on-last-cut", "a", min(30), 1000, 0, 0, 0, nil, nil, "claude-code", nil},
	} {
		if _, err := app.Exec(ctx, ins, r...); err != nil {
			t.Fatal(r[0], err)
		}
	}
	rd := Reader{Pool: ro}
	got, err := rd.MeterUsage(ctx, []time.Time{min(0), min(10), min(20), min(30)})
	if err != nil {
		t.Fatal(err)
	}
	want := []api.MeterBucket{
		{Bucket: 1, MeterUsage: api.MeterUsage{Model: "a", Calls: 2, Input: 3, Output: 30, CacheRead: 3000, W5m: 60, W1h: 40, Unsplit: 200}},
		{Bucket: 1, MeterUsage: api.MeterUsage{Model: "b", Calls: 1, Input: 4}},
		{Bucket: 2, MeterUsage: api.MeterUsage{Model: "a", Calls: 1, Input: 8}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if got, err := rd.MeterUsage(ctx, []time.Time{min(0)}); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("one cut: %+v %v", got, err)
	}
}

func TestMeterReadsUseIndexes(t *testing.T) {
	_, ro := limitsDB(t)
	ctx := context.Background()
	for _, c := range []struct {
		sql, index string
		args       []any
	}{
		{meterSamplesSQL, "limit_sample_latest_idx", []any{domain.MeterAnthropicPlan, 300, t0, 10}},
		{meterUsageSQL, "api_usage_ts_idx", []any{[]time.Time{t0, t0.Add(time.Hour)}, t0, t0.Add(time.Hour)}},
	} {
		err := pgx.BeginFunc(ctx, ro, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+c.sql, c.args...)
			if err != nil {
				return err
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			used, cond := indexScans(lines)
			if used[c.index] != 1 || cond[c.index] != 1 || strings.Contains(strings.Join(lines, "\n"), "Seq Scan") {
				t.Errorf("%s: used %v, cond %v\n%s", c.index, used, cond, strings.Join(lines, "\n"))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
