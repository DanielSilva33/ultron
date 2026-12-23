package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// TE-01f: the TTL split is stored, a re-ship fills a row stored without it
// and never lowers it, and SessionUsage sums the calls of the session's
// runs by run, model and prompt size, matching the run totals.
func TestReaderSessionUsage(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	split := func(w5, w1 int64) *domain.CacheSplit { return &domain.CacheSplit{W5m: w5, W1h: w1} }
	rows := []domain.UsageRow{
		// m1 again, as seeded (unsplit), now with its split: the re-ship fills it.
		{MessageID: "m1", Model: "opus", Session: "sess-1", TS: t0, Input: 10, Output: 20, CacheCreation: 30, CacheRead: 40, CacheSplit: split(30, 0)},
		{MessageID: "m10", Model: "opus", Session: "sess-1", TS: t0, Input: 1, Output: 5, CacheCreation: 300, CacheRead: 200_000, CacheSplit: split(0, 300)},
		{MessageID: "m11", Model: "sonnet", Session: "sess-1", Agent: "agent-1", TS: t0, CacheCreation: 50, CacheSplit: split(50, 0)},
		// The agent's row stored under another session still is the agent's.
		{MessageID: "m12", Model: "sonnet", Session: "sess-other", Agent: "agent-1", TS: t0, Input: 7},
		// An agent with no run in the session is not the session's.
		{MessageID: "m13", Model: "opus", Session: "sess-1", Agent: "agent-ghost", TS: t0, Input: 1000},
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	lower := rows[1]
	lower.CacheSplit = split(0, 10)
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{lower}); err != nil {
		t.Fatal(err)
	}
	got, err := Reader{Pool: ro}.SessionUsage(ctx, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []api.UsageBucket{
		{Agent: "", Model: "opus", Calls: 1, Input: 10, Output: 20, CacheRead: 40, CacheWrite: 30, W5m: 30},
		{Agent: "", Model: "opus", Long: true, Calls: 1, Input: 1, Output: 5, CacheRead: 200_000, CacheWrite: 300, W1h: 300},
		{Agent: "agent-1", Model: "sonnet", Calls: 3, Input: 8, Output: 2, CacheRead: 4, CacheWrite: 53, W5m: 50, Unsplit: 3},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	runs, err := Reader{Pool: ro}.Runs(ctx, api.RunFilter{Session: "sess-1", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var rt, bt api.Tokens
	for _, r := range runs {
		rt.Input, rt.Output, rt.CacheRead, rt.CacheWrite = rt.Input+r.Tokens.Input, rt.Output+r.Tokens.Output, rt.CacheRead+r.Tokens.CacheRead, rt.CacheWrite+r.Tokens.CacheWrite
	}
	for _, b := range got {
		bt.Input, bt.Output, bt.CacheRead, bt.CacheWrite = bt.Input+b.Input, bt.Output+b.Output, bt.CacheRead+b.CacheRead, bt.CacheWrite+b.CacheWrite
	}
	if rt != bt {
		t.Fatalf("runs %+v, buckets %+v", rt, bt)
	}
	if b, err := (Reader{Pool: ro}).SessionUsage(ctx, "sess-none"); err != nil || b == nil || len(b) != 0 {
		t.Fatalf("no session: %+v %v", b, err)
	}
	// Both TTL columns or neither.
	_, err = app.Exec(ctx, `INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
		cache_creation_tokens, cache_read_tokens, cache_write_5m_tokens) VALUES ('m_bad', 'mac-1', 'sess-1', 'opus', now(), 0, 0, 5, 0, 5)`)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.ConstraintName != "api_usage_cache_ttl_check" {
		t.Fatalf("half a split: %v", err)
	}
}

// TE-01f m1: each arm of SessionUsage reaches api_usage through an index
// keyed on its own condition (an OR with an IN sublink filters a full scan).
func TestSessionUsageUsesIndexes(t *testing.T) {
	ro, _ := readDB(t)
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, ro, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+sessionUsageSQL, "sess-1", api.LongPrompt)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		text := strings.Join(lines, "\n")
		if strings.Contains(text, "Seq Scan") {
			t.Errorf("sequential scan\n%s", text)
		}
		for idx, cond := range map[string]string{
			"api_usage_agent_tokens_idx": "Index Cond: (agent_id = r.id)",
			"api_usage_main_tokens_idx":  "Index Cond: (session_id = 'sess-1'::text)",
			"agent_run_session_idx":      "Index Cond: (session_id = 'sess-1'::text)",
		} {
			at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, idx) })
			if at < 0 || at+1 >= len(lines) || !strings.Contains(lines[at+1], cond) {
				t.Errorf("%s without %q\n%s", idx, cond, text)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
