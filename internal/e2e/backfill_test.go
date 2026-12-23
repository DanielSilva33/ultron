package e2e

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/edge/parity"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

type recordNotify struct {
	mu   sync.Mutex
	runs []string
}

func (n *recordNotify) Committed(runs, _ []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.runs = append(n.runs, runs...)
}

func (n *recordNotify) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.runs
	n.runs = nil
	return r
}

type bfClient struct{ edge, read *brainclient.Client }

func (c bfClient) Send(ctx context.Context, r api.IngestRequest) (api.IngestResponse, error) {
	return c.edge.Send(ctx, r)
}
func (c bfClient) SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error) {
	return c.edge.SendUsage(ctx, rows)
}
func (c bfClient) SessionRuns(ctx context.Context, s string) ([]api.AgentRun, error) {
	return c.read.SessionRuns(ctx, s)
}

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// backfillBrain is a brain on a fresh database and the client a backfill uses.
func backfillBrain(t *testing.T) (app *pgxpool.Pool, client bfClient, note *recordNotify) {
	t.Helper()
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app = db.Pool(t, "ultron_app")
	ro := db.Pool(t, "ultron_ro")
	edgeTok, _ := auth.Generate(domain.ClassEdge)
	readTok, _ := auth.Generate(domain.ClassOperator)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(edgeTok), domain.ClassOperator: auth.Hash(readTok)})
	if err != nil {
		t.Fatal(err)
	}
	pr := postgres.Projector{Pool: app}
	note = &recordNotify{}
	ing := ingest.Service{P: pr, U: pr, Notify: note}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{srv.Listener.Addr().String()}, AllowedOrigins: []string{"http://" + srv.Listener.Addr().String()},
		Ingest: ing, Usage: ing, Read: read.Service{Store: postgres.Reader{Pool: ro}},
	})
	srv.Start()
	t.Cleanup(srv.Close)
	client = bfClient{
		edge: &brainclient.Client{BaseURL: srv.URL, Token: edgeTok, Host: "mac-1", HostKind: "mac", Backfill: true},
		read: &brainclient.Client{BaseURL: srv.URL, Token: readTok},
	}
	return app, client, note
}

// A transcript tree backfills into runs with a final status, merges with a
// run the hooks captured without touching its status, keeps off projects
// out entirely, announces nothing on the stream, and replays as a no-op.
func TestBackfillTranscripts(t *testing.T) {
	ctx := context.Background()
	app, client, note := backfillBrain(t)

	root := filepath.Join(t.TempDir(), "code")
	for _, d := range []string{"demo-app", "secret-lab"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pol := domain.Policy{Default: domain.TierStandard, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}}
	on, off := filepath.Join(root, "demo-app"), filepath.Join(root, "secret-lab")
	transcripts := filepath.Join(t.TempDir(), "projects")
	dir := func(cwd string) string { return filepath.Join(transcripts, strings.NewReplacer("/", "-").Replace(cwd)) }
	line := func(session, agent, cwd, ts, msg string, in int) string {
		l := `{"type":"assistant","sessionId":"` + session + `","cwd":"` + cwd + `","timestamp":"2026-12-01T` + ts + `Z"`
		if agent != "" {
			l += `,"agentId":"` + agent + `"`
		}
		if msg == "" {
			return strings.Replace(l, `"assistant"`, `"user"`, 1) + `,"message":{"role":"user","content":"hi"}}`
		}
		return l + `,"message":{"id":"` + msg + `","model":"claude-opus-x","usage":{"input_tokens":` + strconv.Itoa(in) +
			`,"output_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":50}}}`
	}
	sub := func(session, agent string) string {
		return filepath.Join(dir(on), session, "subagents", "agent-"+agent+".jsonl")
	}
	writeFile(t, filepath.Join(dir(on), "sess-hist.jsonl"),
		line("sess-hist", "", on, "10:00:00", "", 0),
		line("sess-hist", "", on, "10:00:02", "msg_h1", 3), line("sess-hist", "", on, "10:00:02", "msg_h1", 3),
		line("sess-hist", "", on, "10:05:00", "msg_h2", 7))
	writeFile(t, sub("sess-hist", "a-done"), line("sess-hist", "a-done", on, "10:01:00", "", 0), line("sess-hist", "a-done", on, "10:02:00", "msg_d1", 5))
	writeFile(t, strings.TrimSuffix(sub("sess-hist", "a-done"), ".jsonl")+".meta.json",
		`{"agentType":"code-reviewer","model":"claude-sonnet-x","description":"Review the secret plan","finished":true}`)
	writeFile(t, sub("sess-hist", "a-lost"), line("sess-hist", "a-lost", on, "10:03:00", "", 0), line("sess-hist", "a-lost", on, "10:04:00", "msg_l1", 2))
	writeFile(t, strings.TrimSuffix(sub("sess-hist", "a-lost"), ".jsonl")+".meta.json", `{"agentType":"backend-dev","finished":false}`)
	writeFile(t, filepath.Join(dir(on), "sess-live.jsonl"),
		line("sess-live", "", on, "11:00:00", "", 0), line("sess-live", "", on, "11:00:30", "msg_v1", 4))
	writeFile(t, filepath.Join(dir(off), "sess-off.jsonl"),
		line("sess-off", "", off, "12:00:00", "", 0), line("sess-off", "", off, "12:00:05", "msg_o1", 9))
	writeFile(t, filepath.Join(dir(on), "sess-mixed.jsonl"),
		line("sess-mixed", "", on, "13:00:00", "", 0), line("sess-mixed", "", off, "13:00:05", "msg_m1", 9))

	// An off main run hides its on-tier subagent; a missing or unreadable
	// main run is closed after its subagents.
	writeFile(t, filepath.Join(dir(off), "sess-offmain.jsonl"),
		line("sess-offmain", "", off, "16:00:00", "", 0), line("sess-offmain", "", off, "16:00:05", "msg_om1", 9))
	writeFile(t, filepath.Join(dir(off), "sess-offmain", "subagents", "agent-om-sub.jsonl"),
		line("sess-offmain", "om-sub", on, "16:01:00", "", 0), line("sess-offmain", "om-sub", on, "16:02:00", "msg_om2", 9))
	writeFile(t, sub("sess-nomain", "n-sub"), line("sess-nomain", "n-sub", on, "14:00:00", "", 0), line("sess-nomain", "n-sub", on, "14:01:00", "msg_n1", 6))
	writeFile(t, filepath.Join(dir(on), "sess-badmain.jsonl"), `{"type":"mode"}`)
	writeFile(t, sub("sess-badmain", "b-sub"), line("sess-badmain", "b-sub", on, "15:00:00", "", 0), line("sess-badmain", "b-sub", on, "15:02:00", "msg_b1", 6))

	// The hooks captured sess-live: idle since 11:00:20, before the
	// transcript's last line.
	live := []string{
		`{"v":1,"id":"` + strings.Repeat("1", 32) + `","ts":"2026-12-01T11:00:10Z","event":"SessionStart","session":"sess-live","project":"demo-app","tier":"standard"}`,
		`{"v":1,"id":"` + strings.Repeat("2", 32) + `","ts":"2026-12-01T11:00:20Z","event":"Stop","session":"sess-live","project":"demo-app","tier":"standard"}`,
	}
	req := api.IngestRequest{Host: "mac-1", HostKind: "mac", File: "2026-12-01.jsonl", Lines: live}
	for _, l := range live {
		req.End += int64(len(l)) + 1
	}
	if _, err := client.edge.Send(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := note.take(); len(got) != 1 {
		t.Fatalf("the live batch is announced: %v", got)
	}

	o := backfill.Options{Root: transcripts, Roots: []string{root}, Policy: pol, Host: "mac-1", HostKind: "mac", Client: client}
	st, err := backfill.Backfill(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sessions != 7 || st.Runs != 11 || st.Off != 4 || st.UnreadableRuns != 1 || st.Live != 1 || st.Events != 13 || st.Accepted != 13 || st.Rejected != 0 {
		t.Errorf("first pass %+v", st)
	}
	if got := note.take(); len(got) != 0 {
		t.Errorf("a backfill announced runs on the stream: %v", got)
	}

	at := func(ts string) time.Time {
		v, _ := time.Parse(time.RFC3339, "2026-12-01T"+ts+"Z")
		return v
	}
	type row struct {
		Status, Kind, Harness string
		Model, AgentType      *string
		Started, Last         time.Time
		Ended                 *time.Time
	}
	runs := map[string]row{}
	rs, err := app.Query(ctx, `SELECT id, status, kind, harness, model, agent_type, started_at, last_seen, ended_at FROM agent_run`)
	if err != nil {
		t.Fatal(err)
	}
	for rs.Next() {
		var id string
		var r row
		if err := rs.Scan(&id, &r.Status, &r.Kind, &r.Harness, &r.Model, &r.AgentType, &r.Started, &r.Last, &r.Ended); err != nil {
			t.Fatal(err)
		}
		runs[id] = r
	}
	rs.Close()
	if len(runs) != 8 {
		t.Errorf("runs %v, want sess-hist, a-done, a-lost, sess-live, sess-nomain, n-sub, sess-badmain, b-sub only", runs)
	}
	for id, w := range map[string]struct {
		status, model, first, last string
		ended                      bool
	}{
		"sess-hist":    {"done", "claude-opus-x", "10:00:00", "10:05:00", true},
		"a-done":       {"done", "claude-opus-x", "10:01:00", "10:02:00", true},
		"a-lost":       {"killed", "claude-opus-x", "10:03:00", "10:04:00", true},
		"sess-live":    {"idle", "claude-opus-x", "11:00:00", "11:00:20", false},
		"sess-nomain":  {"killed", "", "14:00:00", "14:01:00", true},
		"n-sub":        {"killed", "claude-opus-x", "14:00:00", "14:01:00", true},
		"sess-badmain": {"killed", "", "15:00:00", "15:02:00", true},
		"b-sub":        {"killed", "claude-opus-x", "15:00:00", "15:02:00", true},
	} {
		r, ok := runs[id]
		model := ""
		if ok && r.Model != nil {
			model = *r.Model
		}
		if !ok || r.Status != w.status || r.Harness != "claude-code" || model != w.model || !r.Started.Equal(at(w.first)) ||
			!r.Last.Equal(at(w.last)) || (r.Ended != nil) != w.ended || w.ended && !r.Ended.Equal(at(w.last)) {
			t.Errorf("%s: %+v (model %q), want %+v", id, r, model, w)
		}
	}
	if r := runs["a-done"]; r.AgentType == nil || *r.AgentType != "code-reviewer" {
		t.Errorf("a-done type %v", r.AgentType)
	}
	var offRows, desc int
	if err := app.QueryRow(ctx, `SELECT (SELECT count(*) FROM session WHERE id IN ('sess-off', 'sess-mixed', 'sess-offmain'))
		+ (SELECT count(*) FROM run_event WHERE session_id IN ('sess-off', 'sess-mixed', 'sess-offmain'))
		+ (SELECT count(*) FROM api_usage WHERE session_id IN ('sess-off', 'sess-mixed', 'sess-offmain'))
		+ (SELECT count(*) FROM project WHERE slug = 'secret-lab')`).Scan(&offRows); err != nil || offRows != 0 {
		t.Errorf("off project rows %d %v", offRows, err)
	}
	if err := app.QueryRow(ctx, `SELECT (SELECT count(*) FROM run_event WHERE description IS NOT NULL) + (SELECT count(*) FROM agent_run WHERE handback IS NOT NULL)`).Scan(&desc); err != nil || desc != 0 {
		t.Errorf("free text stored: %d", desc)
	}

	for _, s := range []string{"sess-hist", "sess-live", "sess-nomain"} {
		agents, err := parity.TallySession(transcripts, s)
		if err != nil {
			t.Fatal(err)
		}
		brain, err := client.read.SessionRuns(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		if rep := parity.Compare(agents, brain); !rep.OK() || rep.Missing != 0 {
			var b strings.Builder
			_ = rep.Write(&b)
			t.Errorf("%s parity:\n%s", s, b.String())
		}
	}

	before, err := postgres.Counts(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := backfill.Backfill(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := postgres.Counts(ctx, app)
	if !reflect.DeepEqual(before, after) || st2.Accepted != 0 || st2.UsageAccepted != 0 {
		t.Errorf("replay changed state: %+v -> %+v (%+v)", before, after, st2)
	}
	var running int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM agent_run WHERE status = 'running'`).Scan(&running); err != nil || running != 0 {
		t.Errorf("%d runs left running", running)
	}
}
