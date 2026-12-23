package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/service/runstart"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// The starts a backfill moved back are put right from the runs' own events,
// by the real binary: a dry run writes nothing, a second repair finds
// nothing, a replay moves nothing back, and the undo file restores.
func TestBackfillStartsRepair(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	toks, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	home := filepath.Join(t.TempDir(), "ultron")
	for _, c := range []domain.Class{domain.ClassEdge, domain.ClassAgent, domain.ClassOperator} {
		tok, _ := auth.Generate(c)
		toks[c], hashes[c] = tok, auth.Hash(tok)
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	pr := postgres.Projector{Pool: app}
	ing := ingest.Service{P: pr, U: pr}
	store := postgres.Reader{Pool: db.Pool(t, "ultron_ro")}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{srv.Listener.Addr().String()}, AllowedOrigins: []string{"http://" + srv.Listener.Addr().String()},
		Ingest: ing, Usage: ing, Read: read.Service{Store: store}, Starts: runstart.Service{Read: store, Write: pr},
	})
	srv.Start()
	t.Cleanup(srv.Close)
	edgeC := &brainclient.Client{BaseURL: srv.URL, Token: toks[domain.ClassEdge], Host: "mac-1", HostKind: "mac", Backfill: true}

	at := func(clock string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, "2026-12-20T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	n := 0
	live := func(hook, agent, clock string) string {
		n++
		return fmt.Sprintf(`{"v":1,"id":"%032x","ts":%q,"event":%q,"session":"orch","agent":%q,"agent_type":"backend-dev","project":"demo-app","tier":"standard"}`,
			n, at(clock).Format(time.RFC3339Nano), hook, agent)
	}
	// What the old backfill sent: a start under the time of a copied line.
	const inherited = "03:32:33.891"
	label := func(agent, clock string) string {
		p := map[string]json.RawMessage{"hook_event_name": json.RawMessage(`"SubagentStart"`), "session_id": json.RawMessage(`"orch"`),
			"agent_id": json.RawMessage(`"` + agent + `"`), "agent_type": json.RawMessage(`"backend-dev"`)}
		b, ok, err := edge.Synthesize(p, "/Users/alice/code/demo-app", at(clock), "SubagentStart",
			edge.Options{Roots: []string{"/Users/alice/code"}, Policy: domain.Policy{Default: domain.TierStandard}, Host: "mac-1"})
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return string(b)
	}
	send := func(file string, lines ...string) {
		t.Helper()
		req := api.IngestRequest{Host: "mac-1", HostKind: "mac", File: file, Lines: lines}
		for _, l := range lines {
			req.End += int64(len(l)) + 1
		}
		if res, err := edgeC.Send(ctx, req); err != nil || len(res.Rejected) != 0 {
			t.Fatalf("%+v, %v", res, err)
		}
	}
	hooks := []string{live("SessionStart", "", "03:00:00"),
		live("SubagentStart", "night", "05:00:00.123456"), live("SubagentStop", "night", "05:30:00"),
		live("PostToolUse", "unstarted", "06:00:30"), // its SubagentStart was lost
		live("SubagentStart", "right", "07:00:00"),
		live("SubagentStart", "resumed", "09:00:00"), // its first launch was lost
		live("SubagentStart", "slow", "10:00:00"),
		live("PostToolUse", "tardy", "12:10:00")} // its SubagentStart was lost, and its call is older
	send("2026-12-20.jsonl", hooks...)
	// lone was dated right by a backfill, then waited for its first call.
	send(api.BackfillFile, label("night", inherited), label("unstarted", inherited), label("right", "06:59:58"),
		label("silent", inherited), label("resumed", inherited), label("lone", "11:00:00"))
	usage := func(agent, clock string) api.UsageRow {
		return api.UsageRow{MessageID: "msg_" + agent, Session: "orch", Agent: agent, Model: "claude-x", TS: at(clock).Format(time.RFC3339Nano), Input: 1, Output: 1}
	}
	if res, err := edgeC.SendUsage(ctx, []api.UsageRow{usage("night", "05:00:20"), usage("unstarted", "06:00:00"),
		usage("right", "07:00:09"), usage("resumed", "08:00:00"), usage("slow", "10:03:00"), usage("lone", "11:03:00"), usage("tardy", "12:05:00")}); err != nil || res.Accepted != 7 {
		t.Fatalf("usage %+v, %v", res, err)
	}

	rows := func(cols string) map[string]string {
		t.Helper()
		rs, err := app.Query(ctx, `SELECT id, `+cols+` FROM agent_run r`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		out := map[string]string{}
		for rs.Next() {
			var id, v string
			if err := rs.Scan(&id, &v); err != nil {
				t.Fatal(err)
			}
			out[id] = v
		}
		return out
	}
	starts := func() map[string]string { return rows(`to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI:SS.US')`) }
	rest := func() map[string]string { return rows(`(to_jsonb(r) - 'started_at')::text`) }
	const bad = inherited + "000"
	before := map[string]string{"orch": "03:00:00.000000", "night": bad, "unstarted": bad, "right": "06:59:58.000000",
		"silent": bad, "resumed": bad, "slow": "10:00:00.000000", "lone": "11:00:00.000000", "tardy": "12:10:00.000000"}
	if got := starts(); !maps.Equal(got, before) {
		t.Fatalf("fixture: %v", got)
	}
	others := rest()

	bin := filepath.Join(t.TempDir(), "ultron")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	userHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(userHome, ".claude", "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + userHome, "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + srv.URL}
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), string(out)
	}
	undoFiles := func() []string {
		fs, err := filepath.Glob(filepath.Join(home, "backfill", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return fs
	}
	report := func(dry bool, right, move, start, usage int, rows string) string {
		return fmt.Sprintf(`subagent_runs=8 right=%d keep=0 skip=0 move=%d look=4 dry_run=%t
move: by_start=%d by_usage=%d doubtful=0
move and skip, by the birth of the transcript: agrees=0 differs=0 not_checked=%d
look (left alone): usage_over_start=1 usage_not_inherited=1 event_over_start=0 events_only=0 no_evidence=1 late=1
look, settled by the birth of the transcript (counted as right): 0
older than their first event (left alone): sessions=0 main_runs=0 projects=0
%s  look resumed 2026-12-20T03:32:33Z, evidence 2026-12-20T08:00:00Z (+4h27m26s, usage_over_start) birth not checked
  look lone 2026-12-20T11:00:00Z, evidence 2026-12-20T11:03:00Z (+3m0s, usage_not_inherited) birth not checked
`, right, move, dry, start, usage, move, rows)
	}
	const moves = `  move unstarted 2026-12-20T03:32:33Z -> 2026-12-20T06:00:00Z (+2h27m26s, usage) birth not checked
  move night 2026-12-20T03:32:33Z -> 2026-12-20T05:00:00Z (+1h27m26s, start) birth not checked
`
	const early = " of 8 subagent runs start more than 2 minutes before their first API call\n"
	const settled = "starts: 4 are left to a person; `ultron backfill --starts --dry-run --all` lists them\n" +
		"starts: older than their first event: 0 sessions, 0 main runs, 0 projects\n"
	const hidden = "rows not shown: 2 (--all prints them)\n"
	if code, out := run("doctor", "--starts"); code != 0 ||
		out != "starts: 5"+early+"starts: 2 contradict their own events; `ultron backfill --starts --dry-run` checks them against their transcripts\n"+settled {
		t.Errorf("doctor: exit %d\n%s", code, out)
	}
	code, out := run("backfill", "--starts", "--dry-run")
	list, id, _ := strings.Cut(out, "to write 2 moves (none doubtful): the same command without --dry-run and with --expect ")
	if code != 0 || list != report(true, 2, 2, 1, 1, moves)+hidden || !strings.HasPrefix(id, "2-") {
		t.Fatalf("dry run: exit %d\n%s", code, out)
	}
	last := out[len(list):]
	id = strings.TrimSpace(id)
	if code, out := run("backfill", "--starts", "--dry-run", "--all"); code != 0 ||
		out != report(true, 2, 2, 1, 1, moves)+"  look silent 2026-12-20T03:32:33Z (no_evidence) birth not checked\n  look tardy 2026-12-20T12:10:00Z, evidence 2026-12-20T12:05:00Z (-5m0s, late) birth not checked\n"+last {
		t.Fatalf("dry run, all: exit %d\n%s", code, out)
	}
	for _, args := range [][]string{{"--all"}, {"--starts", "--all", "--undo", "x"}, {"--keep", "x"}, {"--doubtful"}, {"--starts", "--doubtful", "--undo", "x"}, {"--expect", "x"}, {"--starts", "--dry-run", "--expect", "x"}, {"--starts", "--expect", "x", "--undo", "x"}, {"--starts", "--keep", "x", "--undo", "x"}} {
		if code, out := run(append([]string{"backfill"}, args...)...); code == 0 || !strings.Contains(out, "usage: ultron backfill") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	if got := starts(); !maps.Equal(got, before) || len(undoFiles()) != 0 {
		t.Fatalf("a dry run wrote: %v, files %v", got, undoFiles())
	}

	// These four share a second with no main run: only the brain can tell
	// such copies from agents that started together.
	copied := func(when, want string) {
		t.Helper()
		since := fmt.Sprintf("%dh", int(time.Since(at("00:00:00")).Hours())+24)
		if code, out := run("governor", "replay", "--json", "--since", since); code != 0 || !strings.Contains(out, `"starts": 8,`) || !strings.Contains(out, `"inherited_starts": `+want+",") {
			t.Errorf("replay %s: exit %d, want %s inherited\n%s", when, code, want, out)
		}
	}
	copied("before the repair", "4")

	// The operator token gates the write before any request.
	op := config.TokenPath(home, domain.ClassOperator)
	if err := os.Rename(op, op+".away"); err != nil {
		t.Fatal(err)
	}
	if code, out := run("backfill", "--starts"); code == 0 || !strings.Contains(out, "backfill --starts needs the operator token") {
		t.Fatalf("without the operator token: exit %d\n%s", code, out)
	}
	if err := os.Rename(op+".away", op); err != nil {
		t.Fatal(err)
	}

	code, out = run("backfill", "--starts", "--expect", id)
	if code != 0 || !strings.HasPrefix(out, report(false, 2, 2, 1, 1, moves)+hidden+"old values: ") || !strings.HasSuffix(out, "moved=2 left=0\n") {
		t.Fatalf("repair: exit %d\n%s", code, out)
	}
	fixed := maps.Clone(before)
	fixed["night"], fixed["unstarted"] = "05:00:00.123456", "06:00:00.000000"
	if got := starts(); !maps.Equal(got, fixed) {
		t.Errorf("repaired:\n got %v\nwant %v", got, fixed)
	}
	if got := rest(); !maps.Equal(got, others) {
		t.Errorf("the repair moved more than the start:\n got %v\nwant %v", got, others)
	}
	undo := undoFiles()
	if len(undo) != 1 {
		t.Fatalf("undo files %v", undo)
	}
	if fi, err := os.Stat(undo[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("undo file %v, %v", fi.Mode(), err)
	}

	if code, out := run("backfill", "--starts", "--expect", id); code != 0 || out != report(false, 4, 0, 0, 0, "")+hidden || len(undoFiles()) != 1 {
		t.Errorf("again: exit %d\n%s", code, out)
	}
	if code, out := run("doctor", "--starts"); code != 0 || out != "starts: 3"+early+settled {
		t.Errorf("doctor after the repair: exit %d\n%s", code, out)
	}
	copied("after the repair", "2")
	send("2026-12-20.jsonl", hooks...)
	if got := starts(); !maps.Equal(got, fixed) {
		t.Errorf("a replay moved a start:\n got %v\nwant %v", got, fixed)
	}

	// A whole backfill after the repair: this file copies an old answer too,
	// so its own start reads as the copied prompt.
	codeRoot := filepath.Join(t.TempDir(), "code")
	if err := os.MkdirAll(filepath.Join(codeRoot, "demo-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	line := func(kind, clock string) string {
		return fmt.Sprintf(`{"type":%q,"sessionId":"orch","agentId":"night","cwd":%q,"timestamp":%q}`,
			kind, filepath.Join(codeRoot, "demo-app"), at(clock).Format(time.RFC3339Nano))
	}
	transcripts := filepath.Join(t.TempDir(), "projects")
	writeFile(t, filepath.Join(transcripts, "demo", "orch", "subagents", "agent-night.jsonl"),
		line("user", inherited), line("assistant", "03:40:00"), line("user", "05:00:00.2"), line("assistant", "05:00:20"))
	st, err := backfill.Backfill(ctx, backfill.Options{Root: transcripts, Roots: []string{codeRoot}, Policy: domain.Policy{Default: domain.TierStandard},
		Host: "mac-1", HostKind: "mac", Client: bfClient{edge: edgeC, read: &brainclient.Client{BaseURL: srv.URL, Token: toks[domain.ClassAgent]}}})
	if err != nil || st.Live != 1 || st.Events != 1 || st.Rejected != 0 {
		t.Fatalf("whole backfill %+v, %v", st, err)
	}
	if got := starts(); !maps.Equal(got, fixed) {
		t.Errorf("a whole backfill moved a start:\n got %v\nwant %v", got, fixed)
	}

	if code, out := run("backfill", "--starts", "--undo", undo[0]); code != 0 || out != "moved=2 left=0\n" {
		t.Errorf("undo: exit %d\n%s", code, out)
	}
	if got := starts(); !maps.Equal(got, before) {
		t.Errorf("undone:\n got %v\nwant %v", got, before)
	}
	if code, out := run("backfill", "--starts", "--undo", undo[0]); code != 0 || out != "moved=0 left=2\n" {
		t.Errorf("undo again: exit %d\n%s", code, out)
	}
}
