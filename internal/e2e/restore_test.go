package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/edge/shipper"
	"github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// movedBrain is the shipper's client while the database behind the address changes.
type movedBrain struct {
	atomic.Pointer[brainclient.Client]
}

func (m *movedBrain) Cursor(ctx context.Context, path string, size int64) (int64, error) {
	return m.Load().Cursor(ctx, path, size)
}

func (m *movedBrain) ShipFile(ctx context.Context, path string, from int64) (brainclient.Stats, error) {
	return m.Load().ShipFile(ctx, path, from)
}

// docs/operations.md, "Restore the database": after a dump older than the live
// database is put back, the running agent resends nothing by itself; a restart
// brings the events and the runs, and `ultron backfill` the tokens.
func TestAnOlderDumpIsFilledByARestartAndABackfill(t *testing.T) {
	ctx := context.Background()
	live, liveClient, _ := backfillBrain(t)
	restored, restoredClient, _ := backfillBrain(t)

	root := filepath.Join(t.TempDir(), "code")
	cwd := filepath.Join(root, "demo-app")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	pol := domain.Policy{Default: domain.TierStandard}
	policy := func() ([]string, domain.Policy, error) { return []string{root}, pol, nil }
	transcripts, spoolDir := filepath.Join(t.TempDir(), "projects"), filepath.Join(t.TempDir(), "spool")
	appendTo := func(path, line string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	event := func(day, clock, session, name string) {
		n++
		appendTo(filepath.Join(spoolDir, day+".jsonl"), fmt.Sprintf(
			`{"v":1,"id":"%032x","ts":"%sT%sZ","event":"%s","session":"%s","project":"demo-app","tier":"standard"}`, n, day, clock, name, session))
	}
	answer := func(day, clock, session string) {
		n++
		appendTo(filepath.Join(transcripts, strings.NewReplacer("/", "-").Replace(cwd), session+".jsonl"), fmt.Sprintf(
			`{"type":"assistant","sessionId":"%s","cwd":"%s","timestamp":"%sT%sZ","message":{"id":"msg_%d","model":"claude-opus-x","usage":{"input_tokens":7,"output_tokens":10}}}`,
			session, cwd, day, clock, n))
	}
	// One agent: a shipper and a usage reader. A stop ends the shipper's cursors; the usage reader's are a file.
	mac := &movedBrain{}
	start := func() (stop func()) {
		return runShipper(t, &shipper.Shipper{Dir: spoolDir, Client: mac, NoWatch: true, Poll: 10 * time.Millisecond})
	}
	sweep := func(c *brainclient.Client, state string) {
		t.Helper()
		if err := (&usage.Adapter{Root: transcripts, StatePath: state, Client: c, Policy: policy}).Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count := func(p *pgxpool.Pool, table string) (n int) {
		t.Helper()
		if err := p.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	reaches := func(p *pgxpool.Pool, table string, want int) {
		t.Helper()
		if waitFor(t, 10*time.Second, func() bool { return count(p, table) == want }) < 0 {
			t.Fatalf("%s holds %d rows, want %d", table, count(p, table), want)
		}
	}

	// Until the dump: one session, in both databases.
	event("2026-12-01", "10:00:00", "sess-old", "SessionStart")
	answer("2026-12-01", "10:00:05", "sess-old")
	mac.Store(restoredClient.edge)
	stop := start()
	reaches(restored, "run_event", 1)
	stop()
	sweep(restoredClient.edge, filepath.Join(t.TempDir(), "dump.json"))

	// After it, in the live database only: that session ends, another one comes and goes.
	state := filepath.Join(t.TempDir(), "cursors.json")
	mac.Store(liveClient.edge)
	stop = start()
	answer("2026-12-01", "10:00:50", "sess-old")
	event("2026-12-01", "10:01:00", "sess-old", "Stop")
	event("2026-12-01", "10:01:01", "sess-old", "SessionEnd")
	event("2026-12-02", "11:00:00", "sess-new", "SessionStart")
	answer("2026-12-02", "11:00:05", "sess-new")
	event("2026-12-02", "11:01:00", "sess-new", "SessionEnd")
	reaches(live, "run_event", 5)
	sweep(liveClient.edge, state)
	if got := count(live, "api_usage"); got != 3 {
		t.Fatalf("anchor: the live database holds %d calls, want 3", got)
	}

	// The restore, under the agent that runs.
	mac.Store(restoredClient.edge)
	time.Sleep(300 * time.Millisecond) // 30 polls
	if got := count(restored, "run_event"); got != 1 {
		t.Errorf("the running agent resent by itself: %d events, want the dump's 1", got)
	}
	stop()
	stop = start()
	defer stop()
	reaches(restored, "run_event", 5)
	sweep(restoredClient.edge, state)
	if got := count(restored, "api_usage"); got != 1 {
		t.Errorf("a restart alone brought tokens back: %d calls, want the dump's 1", got)
	}

	if _, err := backfill.Backfill(ctx, backfill.Options{Root: transcripts, Roots: []string{root}, Policy: pol,
		Host: "mac-1", HostKind: "mac", Client: restoredClient}); err != nil {
		t.Fatal(err)
	}
	rows := func(p *pgxpool.Pool, query string) string {
		t.Helper()
		var s string
		if err := p.QueryRow(ctx, `SELECT string_agg(r::text, E'\n' ORDER BY r::text) FROM (`+query+`) r`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for what, query := range map[string]string{
		"runs":   `SELECT id, kind, status, started_at, ended_at FROM agent_run`,
		"tokens": `SELECT message_id, session_id, input_tokens, output_tokens FROM api_usage`,
	} {
		if got, want := rows(restored, query), rows(live, query); got != want {
			t.Errorf("%s after the two steps:\n%s\nwant\n%s", what, got, want)
		}
	}
}
