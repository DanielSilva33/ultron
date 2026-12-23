package postgres

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// TE-03a: a main-session call above 120k raises exactly one notice in the
// call that ingests it; a later call above 120k raises none; a drop below
// the re-arm line and a new crossing raise again. Subagent calls never do.
func TestProjectUsageCtxGauge(t *testing.T) {
	ro, app := readDB(t)
	ctx := context.Background()
	p := Projector{Pool: app, Gauge: domain.CtxGauge{Threshold: domain.DefaultCtxNoticeTokens}}
	i := 0
	callIn := func(session, agent string, ctxTokens int64) domain.UsageRow {
		i++
		return domain.UsageRow{MessageID: fmt.Sprintf("msg_g%03d", i), Model: "claude-opus-x", Session: session, Agent: agent,
			TS: t0.Add(time.Duration(i) * time.Minute), Input: 2, CacheRead: ctxTokens - 2 - 1000, CacheCreation: 1000, Output: 50}
	}
	call := func(agent string, ctxTokens int64) domain.UsageRow { return callIn("sess-1", agent, ctxTokens) }
	ingest := func(rows ...domain.UsageRow) []domain.CtxNotice {
		t.Helper()
		res, err := p.ProjectUsage(ctx, "mac-1", "mac", rows)
		if err != nil {
			t.Fatal(err)
		}
		return res.Notices
	}
	notices := func() map[string]int64 {
		t.Helper()
		rs, err := Reader{Pool: ro}.Runs(ctx, api.RunFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int64{}
		for _, r := range rs {
			if r.CtxNotice != nil {
				out[r.ID] = r.CtxNotice.CtxTokens
			}
		}
		return out
	}

	if n := ingest(call("", 90_000), call("agent-1", 150_000)); len(n) != 0 {
		t.Fatalf("below the line, or a subagent: %+v", n)
	}
	cross := call("", 132_000)
	if n := ingest(cross); len(n) != 1 || n[0].MessageID != cross.MessageID || n[0].Ctx != 132_000 || n[0].Threshold != 120_000 {
		t.Fatalf("crossing: %+v", n)
	}
	if n := ingest(call("", 140_000), call("", 110_000), call("", 125_000)); len(n) != 0 {
		t.Fatalf("still above the re-arm line: %+v", n)
	}
	// A /clear: a call under 100k, then one past 120k again, in one batch
	// that arrives out of order: the gauge folds them by ts.
	drop := call("", 30_000)
	again := call("", 121_000)
	if n := ingest(again, drop); len(n) != 1 || n[0].MessageID != again.MessageID {
		t.Fatalf("re-cross: %+v", n)
	}
	cross2 := callIn("sess-2", "", 130_000)
	if n := ingest(cross2); len(n) != 1 || n[0].Session != "sess-2" {
		t.Fatalf("sess-2 crossing: %+v", n)
	}
	if got, want := notices(), map[string]int64{"sess-1": 121_000, "sess-2": 130_000}; !maps.Equal(got, want) {
		t.Fatalf("runs read: notices %v, want %v", got, want)
	}

	// A replay after a re-arm: only a first insert folds into the gauge.
	if n := ingest(call("", 30_000)); len(n) != 0 {
		t.Fatalf("re-arm: %+v", n)
	}
	if n := ingest(cross); len(n) != 0 {
		t.Fatalf("replay after a re-arm: %+v", n)
	}
	// A re-armed session and an ended run show no notice.
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(30, "SessionEnd", "sess-2", "", nil)}, 100, 200)); err != nil {
		t.Fatal(err)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("runs read after a re-arm and an end: notices %v", got)
	}

	var stored []string
	rows, err := app.Query(ctx, `SELECT message_id || ':' || ctx_tokens || '>' || threshold FROM ctx_notice ORDER BY ts`)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	want := []string{cross.MessageID + ":132000>120000", again.MessageID + ":121000>120000", cross2.MessageID + ":130000>120000"}
	if !slices.Equal(stored, want) {
		t.Fatalf("ctx_notice %v, want %v", stored, want)
	}

	off := Projector{Pool: app}
	if res, err := off.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{callIn("sess-off", "", 500_000)}); err != nil || len(res.Notices) != 0 {
		t.Fatalf("gauge off: %+v %v", res, err)
	}
}

// Two batches of a new session's crossing calls in overlapping
// transactions (a live ship and a backfill) raise one notice, not two.
func TestCtxGaugeOverlappingBatches(t *testing.T) {
	_, app := readDB(t)
	ctx := context.Background()
	rows := []domain.UsageRow{
		{MessageID: "msg_race1", Model: "claude-opus-x", Session: "sess-race", TS: t0, Input: 2, CacheRead: 130_000},
		{MessageID: "msg_race2", Model: "claude-opus-x", Session: "sess-race", TS: t0.Add(time.Minute), Input: 2, CacheRead: 131_000},
	}
	if _, err := (Projector{Pool: app}).ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	p := Projector{Pool: app, Gauge: domain.CtxGauge{Threshold: domain.DefaultCtxNoticeTokens}}
	tx1, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx)
	n1, err := p.gauge(ctx, tx1, rows[:1])
	if err != nil || len(n1) != 1 {
		t.Fatalf("first batch: %+v %v", n1, err)
	}
	type result struct {
		n   []domain.CtxNotice
		err error
	}
	done := make(chan result, 1)
	pid := make(chan int32, 1)
	go func() {
		var r result
		r.err = pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			var b int32
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&b); err != nil {
				pid <- 0
				return err
			}
			pid <- b
			var err error
			r.n, err = p.gauge(ctx, tx, rows[1:])
			return err
		})
		done <- r
	}()
	// The second batch must block on the first before the first commits.
	b := <-pid
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := app.QueryRow(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, b).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second batch never waited on the first")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || len(r.n) != 0 {
		t.Fatalf("second batch: %+v %v", r.n, r.err)
	}
	var stored int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM ctx_notice WHERE session_id = 'sess-race'`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("ctx_notice rows %d %v", stored, err)
	}
}

// The runs read reaches ctx_notice through its session index.
func TestRunsCtxNoticeUsesIndex(t *testing.T) {
	ro, _ := readDB(t)
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, ro, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+runSelect+"\nWHERE r.id = ANY($1)", []string{"sess-1"})
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "ctx_notice_session_idx") })
		if at < 0 || at+1 >= len(lines) || !strings.Contains(lines[at+1], "Index Cond: (session_id = r.session_id)") {
			t.Errorf("ctx_notice without its index\n%s", strings.Join(lines, "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
