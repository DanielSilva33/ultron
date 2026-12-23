//go:build ui

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/service/stream"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
	"github.com/DanielSilva33/ultron/web"
)

// The fixture session's runs: the main run is the session, the subagent run
// is SubagentStart.json's agent_id.
const (
	realSession  = "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90"
	realSubagent = "a1b2c3d4e5f6a7b8c"
)

// realExpect is what web/e2e/real.mjs asserts on the rendered UI.
type realExpect struct {
	Project  string                 `json:"project"`
	Runs     []realRun              `json:"runs"`
	Meters   map[string][]realGauge `json:"meters"`
	Provider string                 `json:"provider"`
	Item     realItem               `json:"item"`
}

// realItem is one item as its card shows it: the newest run's agent and the
// tokens of all its runs.
type realItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Agent  string `json:"agent"`
	Tokens int64  `json:"tokens"`
}

// realGauge is one window's gauge: its label and the utilization it reads.
type realGauge struct {
	Window string `json:"window"`
	Used   string `json:"used"`
}

type realRun struct {
	Agent  string `json:"agent"`
	Tokens int64  `json:"tokens"`
}

// The UI build served by the real brain (embedded web/dist, -tags ui) over
// a throwaway utest-pg database renders a replayed session: its project, 2
// agents with their token totals, each meter's gauges with their window
// labels and replayed utilization, the
// provider column, and no console error (ULT-11 Verify).
func TestRealBrainUI(t *testing.T) {
	pw := os.Getenv("ULTRON_PLAYWRIGHT")
	if pw == "" {
		t.Skip("ULTRON_PLAYWRIGHT not set")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("node not on PATH")
	}
	ui := web.FS()
	if ui == nil {
		t.Fatal("no embedded UI: run npm run build in web/ first")
	}

	db := pgtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	edgeTok, _ := auth.Generate(domain.ClassEdge)
	agentTok, _ := auth.Generate(domain.ClassAgent)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(edgeTok), domain.ClassAgent: auth.Hash(agentTok)})
	if err != nil {
		t.Fatal(err)
	}

	// Wired as serve.go wires it: ingest as ultron_app, reads and the feed as ultron_ro.
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	reader := postgres.Reader{Pool: ro}
	hub := stream.NewHub(4, 64)
	feed := stream.NewFeed(hub, reader, log)
	go feed.Run(ctx)
	pr := postgres.Projector{Pool: app}
	ing := ingest.Service{P: pr, U: pr, L: pr, Notify: feed, LimitsNotify: feed}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: log, Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{srv.Listener.Addr().String()}, AllowedOrigins: []string{"http://" + srv.Listener.Addr().String()},
		UI: ui, Version: "e2e",
		Ingest: ing, Usage: ing, Limits: ing,
		Read: read.Service{Store: reader}, Stream: hub,
		Items: itemsvc.Service{Store: postgres.Item{Pool: app}, Read: postgres.Item{Pool: ro}},
	})
	srv.Start()
	defer srv.Close()
	defer hub.Close()
	c := &brainclient.Client{BaseURL: srv.URL, Token: edgeTok, Host: "mac-1", HostKind: "mac"}

	// Replay one session through the real ingest routes, an hour back so
	// every run has ended and the day's spool file holds all of it.
	now := time.Now().UTC()
	start := now.Truncate(time.Hour).Add(-time.Hour)
	if st, err := c.ShipFile(ctx, spoolFixturesAt(t, start), 0); err != nil || st.Rejected != 0 || st.Accepted == 0 {
		t.Fatalf("ship spool: %+v %v", st, err)
	}

	ts := start.Add(30 * time.Second).Format(time.RFC3339Nano)
	usage := []api.UsageRow{
		{MessageID: "msg_main_1", Model: "claude-opus-5", Session: realSession, TS: ts, Input: 120, Output: 80, CacheRead: 300, CacheCreation: 40},
		{MessageID: "msg_main_2", Model: "claude-opus-5", Session: realSession, TS: ts, Input: 10, Output: 25},
		{MessageID: "msg_sub_1", Model: "claude-opus-5", Session: realSession, Agent: realSubagent, TS: ts, Input: 60, Output: 90, CacheRead: 200},
	}
	expect := realExpect{
		Project: edge.FixtureProject,
		Runs: []realRun{
			{Agent: "main", Tokens: 120 + 80 + 300 + 40 + 10 + 25},
			{Agent: "backend-dev", Tokens: 60 + 90 + 200},
		},
		Meters: map[string][]realGauge{
			"anthropic-plan": {{Window: "5h", Used: "40%"}, {Window: "7d", Used: "20%"}},
			"openai-plan":    {{Window: "7d", Used: "30%"}},
		},
		Provider: "claude-code",
		// Both runs work in the worktree of DEMO-1; the subagent started last.
		Item: realItem{ID: "DEMO-1", Title: "Track one: the board", Agent: "backend-dev", Tokens: 575 + 350},
	}
	if res, err := c.SendUsage(ctx, usage); err != nil || res.Accepted != len(usage) {
		t.Fatalf("usage: %+v %v", res, err)
	}

	sampled := now.Add(-time.Minute).Format(time.RFC3339Nano)
	reset := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	for _, req := range []api.LimitsRequest{
		{Meter: "anthropic-plan", SampledAt: sampled, Windows: []api.LimitWindowIn{
			{Minutes: 300, Utilization: 40, ResetsAt: reset(3 * time.Hour)},
			{Minutes: 10080, Utilization: 20, ResetsAt: reset(72 * time.Hour)},
		}},
		{Meter: "openai-plan", SampledAt: sampled, Windows: []api.LimitWindowIn{
			{Minutes: 10080, Utilization: 30, ResetsAt: reset(96 * time.Hour)},
		}},
	} {
		if _, err := c.SendLimits(ctx, req); err != nil {
			t.Fatalf("limits %s: %v", req.Meter, err)
		}
	}

	// A real item row for the board: proposed by an agent over the API. The
	// replayed runs already name it, so the row takes them.
	body := strings.NewReader(`{"op":"propose","project":"` + expect.Project + `","id":"` + expect.Item.ID + `","title":"` + expect.Item.Title + `","goal":"One board.\n<b>Six columns.</b>"}`)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+api.ItemsPath, body)
	req.Header.Set("Authorization", "Bearer "+agentTok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(httpapi.ClientHeader, "e2e")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if msg, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusCreated {
		t.Fatalf("propose: %s %s", res.Status, msg)
	}

	want, _ := json.Marshal(expect)
	tmp, _ := chromeTmp(t)
	out, err := runRealScript(ctx, realScriptBound, "TMPDIR="+tmp, "ULTRON_E2E_BASE="+srv.URL+"/", "ULTRON_E2E_TOKEN="+agentTok, "ULTRON_E2E_EXPECT="+string(want))
	t.Logf("real.mjs:\n%s", out)
	if err != nil {
		t.Fatalf("real.mjs: %v", err)
	}
}

// realScriptBound backs up real.mjs's own 10 s waits: on a timeout the
// script fails and closes Chrome long before this fires.
const realScriptBound = 60 * time.Second

// runRealScript runs web/e2e/real.mjs with extra env. On timeout node gets
// SIGTERM, which Playwright answers by closing the browser it launched
// (Chrome runs in its own process group, out of reach of a kill on node's);
// a SIGKILL would orphan Chrome. WaitDelay then bounds the wait for node,
// and the SIGKILL it sends is why callers reap with chromeTmp.
func runRealScript(ctx context.Context, bound time.Duration, env ...string) ([]byte, error) {
	runCtx, stop := context.WithTimeout(ctx, bound)
	defer stop()
	script, _ := filepath.Abs(filepath.Join("..", "..", "web", "e2e", "real.mjs"))
	cmd := exec.CommandContext(runCtx, "node", script)
	cmd.Dir = filepath.Dir(script)
	cmd.Env = append(os.Environ(), env...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	return cmd.CombinedOutput()
}

// A real.mjs run cut short by the harness's bound leaves no Chrome behind.
// The brain never answers, so the script is stuck in page.goto when the
// context ends; each run's Chrome profile sits under its own TMPDIR, which
// names its processes.
func TestRealBrainUITimeoutKillsChrome(t *testing.T) {
	if os.Getenv("ULTRON_PLAYWRIGHT") == "" {
		t.Skip("ULTRON_PLAYWRIGHT not set")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("node not on PATH")
	}
	hang := make(chan struct{})
	var asked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(hang)
	tmp, chrome := chromeTmp(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runRealScript(ctx, time.Minute, "TMPDIR="+tmp, "ULTRON_E2E_BASE="+srv.URL+"/", "ULTRON_E2E_TOKEN=x")
		done <- err
	}()
	// Anchor: Chrome is up and stuck on the brain before the timeout fires.
	if waitEvery(t, 30*time.Second, chromeProbe, func() bool { return asked.Load() && len(chrome()) > 0 }) < 0 {
		t.Fatalf("Chrome never reached the brain (asked=%v, pids %v)", asked.Load(), chrome())
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("real.mjs passed against a brain that never answers")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("real.mjs outlived its WaitDelay")
	}
	// Chrome may need a moment to reap its helpers after node exits.
	if waitEvery(t, 5*time.Second, chromeProbe, func() bool { return len(chrome()) == 0 }) < 0 {
		t.Fatalf("Chrome survived the timeout: pids %v", chrome())
	}
}

// chromeProbe spaces the pgrep forks out.
const chromeProbe = 100 * time.Millisecond

// chromeTmp gives a real.mjs run its own TMPDIR, which holds Chrome's profile
// and so names its processes. Cleanup SIGKILLs any left: a node SIGKILLed by
// WaitDelay never closed its browser.
func chromeTmp(t *testing.T) (tmp string, chrome func() []int) {
	t.Helper()
	tmp, err := os.MkdirTemp("", "ultron-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	chrome = func() []int {
		out, _ := exec.Command("pgrep", "-f", tmp+"/").Output()
		var pids []int
		for _, f := range strings.Fields(string(out)) {
			if pid, err := strconv.Atoi(f); err == nil {
				pids = append(pids, pid)
			}
		}
		return pids
	}
	t.Cleanup(func() {
		for _, pid := range chrome() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = os.RemoveAll(tmp)
	})
	return tmp, chrome
}
