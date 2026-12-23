package e2e

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/reaper"
)

// ULT-09 Verify, minus the real agent: a subagent that went quiet is killed
// by one reaper pass and `ultron runs --stale` (brainclient.ListRuns) lists
// it as killed; one that moved later stays running. The reaper's clock is
// pinned 11 minutes after the quiet run's last event.
func TestQuietAgentIsListedAsStale(t *testing.T) {
	b, cancel := readBrainFor(t)
	defer cancel()
	quiet := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	line := func(id, agent string, ts time.Time) string {
		return fmt.Sprintf(`{"v":1,"id":"%032x","ts":"%s","event":"PreToolUse","session":"sess-reap","agent":"%s","agent_type":"backend-dev","project":"demo-app","tier":"standard","tool":"Bash"}`,
			id, ts.Format(time.RFC3339Nano), agent)
	}
	lines := []string{line("1", "agent-quiet", quiet), line("2", "agent-busy", quiet.Add(5*time.Minute))}
	end := int64(0)
	for _, l := range lines {
		end += int64(len(l) + 1)
	}
	res, err := b.edge.Send(context.Background(), api.IngestRequest{Host: "mac-1", HostKind: "mac", File: "2026-12-17.jsonl", End: end, Lines: lines})
	if err != nil || res.Accepted != 2 {
		t.Fatalf("ingest %+v %v", res, err)
	}

	r := reaper.Service{Store: postgres.Reaper{Pool: b.app}, Notify: b.feed, Log: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now: func() time.Time { return quiet.Add(11 * time.Minute) }}
	pass, err := r.Pass(context.Background())
	if err != nil || strings.Join(pass.IDs, ",") != "agent-quiet" {
		t.Fatalf("pass %+v %v", pass, err)
	}

	c := &brainclient.Client{BaseURL: b.srv.URL, Token: b.read}
	stale, err := c.ListRuns(context.Background(), brainclient.RunsQuery{Stale: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, run := range stale {
		got[run.ID] = run.Status
	}
	// agent-busy is running and an hour old by the read API's real clock, so
	// it is a stale candidate too; the reaper (pinned clock) left it running.
	if got["agent-quiet"] != "killed" || got["agent-busy"] != "running" {
		t.Errorf("stale runs %v", got)
	}
}
