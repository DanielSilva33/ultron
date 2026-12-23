package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/service/stream"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// tsShape mirrors one interface of web/src/api/types.ts: field → JSON kind
// ("string", "number", "object", "array"), "|null" when TS allows null.
type tsShape map[string]string

var (
	tsProject = tsShape{"slug": "string", "root_path": "string", "tier": "string|null", "host_id": "string",
		"first_seen": "string|null", "last_seen": "string|null", "live_agents": "number", "runs_today": "number",
		"spend_today_usd": "number", "spend_week_usd": "number", "tokens_week": "number"}
	tsSession = tsShape{"id": "string", "project_slug": "string", "host_id": "string", "channel": "string",
		"model": "string", "harness": "string", "backend": "string|null", "started_at": "string", "ended_at": "string|null"}
	tsAgentRun = tsShape{"id": "string", "session_id": "string", "project_slug": "string", "host_id": "string",
		"item": "string|null", "agent": "string", "model": "string", "effort": "string", "harness": "string", "backend": "string|null", "status": "string",
		"started_at": "string", "ended_at": "string|null", "tokens": "object", "cost_usd": "number", "tool_calls": "number", "tool_denied": "number"}
	tsTokens  = tsShape{"input": "number", "output": "number", "cache_read": "number", "cache_write": "number"}
	tsToolRun = tsShape{"id": "string", "run_id": "string", "project_slug": "string", "cmd_head": "string",
		"exit_code": "number", "duration_ms": "number", "raw_bytes": "number", "kept_bytes": "number",
		"filter": "string", "raw_state": "string", "started_at": "string"}
	tsLimits      = tsShape{"meters": "array"}
	tsLimitMeter  = tsShape{"id": "string", "sampled_at": "string", "windows": "array"}
	tsLimitWindow = tsShape{"minutes": "number", "utilization": "number|null", "resets_at": "string|null", "sampled_at": "string"}
	tsSpend       = tsShape{"today_usd": "number", "week_usd": "number", "daily": "array"}
	tsSpendDay    = tsShape{"day": "string", "usd": "number"}
	tsBoardItem   = tsShape{"id": "string", "title": "string", "project_slug": "string", "column": "string",
		"agent": "string|null", "tokens": "number", "run_id": "string|null"}

	// Contract deltas for ULT-11: where the server is null (no source yet, or
	// a nullable column) and types.ts is not, or a field is renamed.
	nullDelta = map[string]bool{
		"Project.root_path": true, "Project.spend_today_usd": true, "Project.spend_week_usd": true,
		"Session.channel": true, "Session.model": true,
		"AgentRun.model": true, "AgentRun.effort": true, "AgentRun.cost_usd": true,
		"ToolRun.run_id": true, "ToolRun.cmd_head": true, "ToolRun.exit_code": true, "ToolRun.duration_ms": true,
		"ToolRun.raw_bytes": true, "ToolRun.kept_bytes": true, "ToolRun.filter": true, "ToolRun.raw_state": true,
		"SpendSummary.today_usd": true, "SpendSummary.week_usd": true, "SpendDay.usd": true,
		"BoardItem.column": true,
	}
	missingDelta = map[string]bool{"Project.host_id": true} // the server sends "host" (ULT-06)
)

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case bool:
		return "boolean"
	}
	return "?"
}

// conforms checks every types.ts field of obj; it returns the deltas used.
func conforms(t *testing.T, name string, obj any, s tsShape) map[string]bool {
	t.Helper()
	used := map[string]bool{}
	m, ok := obj.(map[string]any)
	if !ok {
		t.Fatalf("%s: not an object: %v", name, obj)
	}
	for f, want := range s {
		key := name + "." + f
		v, present := m[f]
		if !present {
			if !missingDelta[key] {
				t.Errorf("%s missing", key)
			}
			used[key] = true
			continue
		}
		k := kind(v)
		base, nullable := strings.CutSuffix(want, "|null")
		switch {
		case k == base, k == "null" && nullable:
		case k == "null" && nullDelta[key]:
			used[key] = true
		default:
			t.Errorf("%s: %s, types.ts says %s", key, k, want)
		}
	}
	return used
}

type readBrain struct {
	app   *pgxpool.Pool
	feed  *stream.Feed
	srv   *httptest.Server
	read  string // agent token
	edge  *brainclient.Client
	usage *brainclient.Client
}

// readBrainFor wires the brain as serve does: ingest as ultron_app, reads and
// the stream feed as ultron_ro.
func readBrainFor(t *testing.T) (*readBrain, context.CancelFunc) {
	t.Helper()
	db := pgtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	if err := postgres.CheckReadOnly(ctx, ro); err != nil {
		t.Fatal(err)
	}
	edgeTok, _ := auth.Generate(domain.ClassEdge)
	agentTok, _ := auth.Generate(domain.ClassAgent)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(edgeTok), domain.ClassAgent: auth.Hash(agentTok)})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	reader := postgres.Reader{Pool: ro}
	hub := stream.NewHub(4, 64)
	feed := stream.NewFeed(hub, reader, log)
	go feed.Run(ctx)
	pr := postgres.Projector{Pool: app}
	ing := ingest.Service{P: pr, U: pr, L: pr, Notify: feed, LimitsNotify: feed}
	clock := pinnedDay().Add(readClockAfter)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.WriteTimeout = 3 * time.Second // an ingest on a loaded Mac takes more than half a second, and its answer was cut
	srv.Start()
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: log, Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL},
		Ingest: ing, Usage: ing, Limits: ing, Read: read.Service{Store: reader, Now: func() time.Time { return clock }}, Stream: hub,
		Items: itemsvc.Service{Store: postgres.Item{Pool: app}, Read: postgres.Item{Pool: ro}},
	})
	t.Cleanup(srv.Close)
	c := &brainclient.Client{BaseURL: srv.URL, Token: edgeTok, Host: "mac-1", HostKind: "mac"}
	return &readBrain{app: app, feed: feed, srv: srv, read: agentTok, edge: c, usage: c}, cancel
}

func (b *readBrain) get(t *testing.T, path string) any {
	t.Helper()
	r, _ := http.NewRequest(http.MethodGet, b.srv.URL+path, nil)
	r.Header.Set("Authorization", "Bearer "+b.read)
	r.Header.Set(httpapi.ClientHeader, "e2e")
	res, err := b.srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, res.StatusCode, body)
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return v
}

// spoolFixtures runs every hook fixture through the hook into a spool file.
func spoolFixtures(t *testing.T) string {
	t.Helper()
	return spoolFixturesAt(t, pinnedDay())
}

// spoolFixturesAt stamps the fixtures from day on and writes them to its
// day file.
func spoolFixturesAt(t *testing.T, day time.Time) string {
	t.Helper()
	dir := t.TempDir()
	names, payloads := edge.Fixtures()
	for i, p := range payloads {
		now := day.Add(time.Duration(i) * time.Second)
		o := edge.Options{SpoolDir: dir, Roots: []string{edge.FixtureRoot}, Policy: edge.FixturePolicy(), Host: "mac-1", Start: now, Now: func() time.Time { return now }}
		if wrote, err := edge.RunHook(bytes.NewReader(p), o); !wrote || err != nil {
			t.Fatalf("%s: wrote=%v err=%v", names[i], wrote, err)
		}
	}
	return spool.Path(dir, day)
}

// The e2e spool replayed through ingest yields read routes whose bodies
// parse as the UI's types, modulo the listed deltas, and the stream
// delivers an event within 1 s of the ingest commit.
func TestReadAPIServesTheUIContract(t *testing.T) {
	b, cancel := readBrainFor(t)
	defer cancel()

	r, _ := http.NewRequest(http.MethodGet, b.srv.URL+"/v1/stream", nil)
	r.Header.Set("Authorization", "Bearer "+b.read)
	r.Header.Set(httpapi.ClientHeader, "e2e")
	res, err := b.srv.Client().Do(r)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("stream: %v %v", res, err)
	}
	defer res.Body.Close()
	frames := make(chan map[string]any, 256)
	go func() {
		br := bufio.NewReader(res.Body)
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				close(frames)
				return
			}
			if d, ok := strings.CutPrefix(l, "data: "); ok {
				var m map[string]any
				if json.Unmarshal([]byte(d), &m) == nil {
					frames <- m
				}
			}
		}
	}()

	stats, err := b.edge.ShipFile(context.Background(), spoolFixtures(t), 0)
	if err != nil || stats.Accepted == 0 {
		t.Fatalf("ship: %+v %v", stats, err)
	}
	committed := time.Now()
	var first map[string]any
	select {
	case first = <-frames:
	case <-time.After(time.Second):
		t.Fatal("no stream event within 1 s of the ingest commit")
	}
	t.Logf("first event %v after commit: %s", time.Since(committed).Round(time.Millisecond), first["type"])
	if first["type"] != api.EventRunStarted {
		t.Errorf("first event: %v", first["type"])
	}
	conforms(t, "AgentRun", first["run"], tsAgentRun)

	// Usage for the fixture session makes tokens non-zero.
	session := first["run"].(map[string]any)["session_id"].(string)
	if _, err := b.usage.SendUsage(context.Background(), []api.UsageRow{{MessageID: "msg_1", Model: "claude-x", Session: session,
		TS: pinnedDay().Format(time.RFC3339Nano), Input: 5, Output: 7}}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-frames:
		if m["type"] != api.EventRunProgress && m["type"] != api.EventRunStarted && m["type"] != api.EventToolFinished && m["type"] != api.EventRunFinished {
			t.Errorf("event type outside the UI union: %v", m["type"])
		}
	case <-time.After(time.Second):
		t.Fatal("no stream event within 1 s of the usage commit")
	}
	// The 3 s server WriteTimeout must not have cut the stream: a commit
	// after it must still arrive, with its own token count.
	time.Sleep(3300 * time.Millisecond)
	if _, err := b.usage.SendUsage(context.Background(), []api.UsageRow{{MessageID: "msg_2", Model: "claude-x", Session: session,
		TS: pinnedDay().Format(time.RFC3339Nano), Input: 1, Output: 13}}); err != nil {
		t.Fatal(err)
	}
	for late := false; !late; {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("stream closed after the write timeout")
			}
			tk, _ := m["tokens"].(map[string]any)
			late = m["type"] == api.EventRunProgress && tk["output"] == float64(20)
		case <-time.After(time.Second):
			t.Fatal("no stream event after the write timeout")
		}
	}

	// A new limits reading is announced once; its retry is silent.
	reading := api.LimitsRequest{Meter: "anthropic-plan", SampledAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
		Windows: []api.LimitWindowIn{
			{Minutes: 300, Utilization: 12, ResetsAt: pinnedDay().Add(-24 * time.Hour).Format(time.RFC3339)}, // past its reset
			{Minutes: 10080, Utilization: 81.5, ResetsAt: time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)},
		}}
	sevenDayOnly := api.LimitsRequest{Meter: "openai-plan", SampledAt: reading.SampledAt, Windows: reading.Windows[1:]}
	for _, req := range []api.LimitsRequest{reading, reading, sevenDayOnly} {
		if _, err := b.edge.SendLimits(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	var updates []map[string]any
	for quiet := false; !quiet; {
		select {
		case m := <-frames:
			if m["type"] == api.EventLimitsUpdated {
				updates = append(updates, m)
			}
		case <-time.After(300 * time.Millisecond):
			quiet = true
		}
	}
	if len(updates) == 0 || len(updates) > 2 {
		t.Fatalf("limits.updated sent %d times for two changes and one retry", len(updates))
	}
	last := updates[len(updates)-1]["limits"]
	conforms(t, "Limits", last, tsLimits)
	if n := len(last.(map[string]any)["meters"].([]any)); n != 2 {
		t.Errorf("limits.updated carries %d meters", n)
	}

	used := map[string]bool{}
	merge := func(m map[string]bool) {
		for k := range m {
			used[k] = true
		}
	}
	projects := b.get(t, "/v1/projects").(map[string]any)["projects"].([]any)
	if len(projects) == 0 {
		t.Fatal("no projects")
	}
	for _, p := range projects {
		merge(conforms(t, "Project", p, tsProject))
	}
	slug := projects[0].(map[string]any)["slug"].(string)
	detail := b.get(t, "/v1/projects/"+url.PathEscape(slug)).(map[string]any)
	merge(conforms(t, "Project", detail["project"], tsProject))
	for _, s := range detail["sessions"].([]any) {
		merge(conforms(t, "Session", s, tsSession))
	}
	tools := detail["tool_runs"].([]any)
	if len(tools) == 0 {
		t.Error("no tool runs")
	}
	for _, x := range tools {
		merge(conforms(t, "ToolRun", x, tsToolRun))
	}
	runs := b.get(t, "/v1/runs?live=1&limit=50").([]any)
	all := b.get(t, "/v1/runs").([]any)
	if len(all) < 2 {
		t.Errorf("runs: %d", len(all))
	}
	var tokens int64
	for _, x := range append(runs, all...) {
		merge(conforms(t, "AgentRun", x, tsAgentRun))
		tk := x.(map[string]any)["tokens"]
		conforms(t, "Tokens", tk, tsTokens)
		tokens += int64(tk.(map[string]any)["input"].(float64))
	}
	if tokens == 0 {
		t.Error("usage never reached a run's tokens")
	}
	lim := b.get(t, "/v1/limits")
	merge(conforms(t, "Limits", lim, tsLimits))
	var stale, fresh int
	for _, m := range lim.(map[string]any)["meters"].([]any) {
		merge(conforms(t, "LimitMeter", m, tsLimitMeter))
		for _, w := range m.(map[string]any)["windows"].([]any) {
			merge(conforms(t, "LimitWindow", w, tsLimitWindow))
			if w.(map[string]any)["utilization"] == nil {
				stale++
			} else {
				fresh++
			}
		}
	}
	if stale != 1 || fresh != 2 {
		t.Errorf("limits: %d stale and %d fresh windows, want 1 and 2", stale, fresh)
	}
	spend := b.get(t, "/v1/spend")
	merge(conforms(t, "SpendSummary", spend, tsSpend))
	daily := spend.(map[string]any)["daily"].([]any)
	if len(daily) != 7 {
		t.Errorf("daily: %d days", len(daily))
	}
	for _, d := range daily {
		merge(conforms(t, "SpendDay", d, tsSpendDay))
	}
	for _, x := range b.get(t, "/v1/board").([]any) {
		merge(conforms(t, "BoardItem", x, tsBoardItem))
	}
	t.Logf("deltas exercised: %d of %d", len(used), len(nullDelta)+len(missingDelta))
}
