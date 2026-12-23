package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// The sweep deletes samples sampled before the cutoff, in bounded batches,
// across every (meter, window), and keeps the one at the cutoff.
func TestSweepLimitSamplesKeepsAYear(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-domain.LimitSampleRetention)
	ages := []time.Duration{2 * domain.LimitSampleRetention, domain.LimitSampleRetention + time.Hour,
		domain.LimitSampleRetention, domain.LimitSampleRetention - time.Hour, 24 * time.Hour}
	var samples []domain.LimitSample
	for _, m := range domain.LimitMeters {
		for _, w := range []int{300, 10080} {
			for _, a := range ages {
				samples = append(samples, limit(m, w, 1, now, now.Add(-a)))
			}
		}
	}
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, samples); err != nil {
		t.Fatal(err)
	}
	sw := Retention{Pool: app}
	var got []int64
	for {
		n, err := sw.SweepLimitSamples(ctx, cutoff, 3)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, n)
		if n < 3 {
			break
		}
	}
	// 4 keys x 2 expired samples = 8, in batches of at most 3.
	if !slices.Equal(got, []int64{3, 3, 2}) {
		t.Errorf("batches %v, want [3 3 2]", got)
	}
	var left, old int
	if err := ro.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE sampled_at < $1) FROM limit_sample`, cutoff).
		Scan(&left, &old); err != nil {
		t.Fatal(err)
	}
	if left != 12 || old != 0 {
		t.Errorf("left %d rows, %d older than a year; want 12, 0", left, old)
	}
	if n, err := sw.SweepLimitSamples(ctx, cutoff, 3); err != nil || n != 0 {
		t.Errorf("second sweep deleted %d (%v)", n, err)
	}
}

// Each key's sampled_at range is read through limit_sample_latest_idx and
// the delete hits rows by ctid: no Seq Scan, even with the planner pushed.
func TestSweepLimitSamplesUsesIndex(t *testing.T) {
	app, _ := limitsDB(t)
	ctx := context.Background()
	if _, err := (Projector{Pool: app}).ProjectLimits(ctx, []domain.LimitSample{limit(domain.MeterAnthropicPlan, 300, 1, t0, t0)}); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+sweepLimitSQL, t0, 1000)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		text := strings.Join(lines, "\n")
		// A full index scan filtering on sampled_at also names the index: pin the range.
		if !strings.Contains(text, "Index Scan using limit_sample_latest_idx") ||
			!slices.ContainsFunc(lines, keyRange) ||
			!strings.Contains(text, "Tid Scan") ||
			strings.Contains(text, "Seq Scan") || strings.Contains(text, "Bitmap Heap Scan") {
			t.Errorf("sweep plan does not range-scan limit_sample_latest_idx\n%s", text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 0009 grants DELETE on limit_sample to ultron_app, 0017 on chunk and
// lexeme_stat (the doc upsert), 0018 on memory, and nothing wider: no other table, no
// TRUNCATE, nothing to ultron_ro. Privileges are asked of the
// role by name, not of the superuser session behind the test pool.
func TestRetentionGrantIsNarrow(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	rows, err := ro.Query(ctx, `SELECT r.rolname || ':' || c.relname || ':' || p.priv
		FROM pg_class c JOIN pg_namespace s ON s.oid = c.relnamespace
		CROSS JOIN (VALUES ('ultron_app'), ('ultron_ro')) r(rolname)
		CROSS JOIN (VALUES ('DELETE'), ('TRUNCATE')) p(priv)
		WHERE s.nspname = 'public' AND c.relkind IN ('r', 'p') AND has_table_privilege(r.rolname, c.oid, p.priv)
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// memory: purge and replay (ULT-22a); its rows are rebuilt from the journal.
	// chunk_embedding: vectors of a model no longer run (ULT-21b); derived data.
	// search_log, get_log: retention and the purge of a project (ULT-AUD1a).
	want := []string{"ultron_app:chunk:DELETE", "ultron_app:chunk_embedding:DELETE", "ultron_app:get_log:DELETE", "ultron_app:lexeme_stat:DELETE",
		"ultron_app:limit_sample:DELETE", "ultron_app:memory:DELETE", "ultron_app:search_log:DELETE", "ultron_app:turn:DELETE"}
	if !slices.Equal(got, want) {
		t.Errorf("delete/truncate grants %v, want only %v", got, want)
	}
	if _, err := app.Exec(ctx, `DELETE FROM api_usage`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("ultron_app deleted from api_usage: %v", err)
	}
	if _, err := ro.Exec(ctx, `DELETE FROM limit_sample`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("ultron_ro deleted from limit_sample: %v", err)
	}
	// memory_review: a review changes only its status (ULT-22b1).
	rows, err = ro.Query(ctx, `SELECT r.rolname || ':' || a.attname FROM pg_attribute a
		CROSS JOIN (VALUES ('ultron_app'), ('ultron_ro')) r(rolname)
		WHERE a.attrelid = 'memory_review'::regclass AND a.attnum > 0 AND NOT a.attisdropped
		AND has_column_privilege(r.rolname, a.attrelid, a.attnum, 'UPDATE') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, []string{"ultron_app:status"}) {
		t.Errorf("memory_review update grants %v %v, want only ultron_app:status", got, err)
	}
	if _, err := app.Exec(ctx, `UPDATE memory_review SET suspicious = false`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("ultron_app updated memory_review.suspicious: %v", err)
	}
	if _, err := app.Exec(ctx, `UPDATE memory_review SET status = 'open' WHERE false`); err != nil {
		t.Errorf("anchor: ultron_app may update a review's status: %v", err)
	}
}

// keyRange: an index condition that equates the key and bounds sampled_at.
func keyRange(l string) bool {
	return strings.Contains(l, "Index Cond:") && strings.Contains(l, "(meter = ") &&
		strings.Contains(l, "(window_minutes = ") && strings.Contains(l, "(sampled_at < ")
}
