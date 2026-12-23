package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// turnsHome is a home with one standard project, demo-app.
func turnsHome(t testing.TB, enabled bool) (home, root string) {
	t.Helper()
	home, root = t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "demo-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	u := config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: domain.TierStandard,
		Index: json.RawMessage(`{"roots":[],"deny":["acme"]}`)}
	if enabled {
		u.Turns = json.RawMessage(`{"enabled":true}`)
	}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	return home, root
}

func TestDoctorTurns(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	home, _ := turnsHome(t, false)
	if err := checkTurns(home, now, &out); err != nil || out.String() != "capture: off\n" {
		t.Fatalf("off: %q, %v", out.String(), err)
	}
	home, _ = turnsHome(t, true)
	if err := checkTurns(home, now, &out); err == nil || !strings.Contains(err.Error(), "no pass has run") {
		t.Fatalf("on, no pass: %v", err)
	}
	dir := config.TurnsDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(at, msg string) {
		b := `{"since":"2026-12-01T10:00:00Z","at":"` + at + `","ms":7,"error":"` + msg + `","last":{"files":3},"total":{"accepted":5,"dropped":{"secret":2},"projects":{"demo-app":5}}}`
		if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	write("2026-12-01T11:58:00Z", "")
	if err := checkTurns(home, now, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"capture: on since 2026-12-01T10:00:00Z (", "\ntotal: accepted=5", "(7 ms) files=3", "accepted=5", "dropped secret                   2", "project demo-app"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	write("2026-12-01T11:49:00Z", "")
	if err := checkTurns(home, now, &out); err == nil || !strings.Contains(err.Error(), "older than") {
		t.Errorf("stale: %v", err)
	}
	write("2026-12-01T11:58:00Z", "brain is down")
	if err := checkTurns(home, now, &out); err == nil || !strings.Contains(err.Error(), "brain is down") {
		t.Errorf("failed pass: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"since":"2026-12-01T10:00:00Z","at":"2026-12-01T11:58:00Z","last":{"refused":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkTurns(home, now, &out); err == nil || !strings.Contains(err.Error(), "turns of 2 files") {
		t.Errorf("refused files: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkTurns(home, now, &out); !errors.Is(err, turns.ErrStatus) {
		t.Errorf("empty status: %v", err)
	}
}

// The switch is off for good only once the agent has seen it.
func TestDoctorTurnsTellsAnOffTheAgentHasNotSeen(t *testing.T) {
	home, _ := turnsHome(t, false)
	dir := config.TurnsDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for status, want := range map[string]string{
		`{"since":"2026-12-01T10:00:00Z","at":"2026-12-01T11:58:00Z"}`: "capture: off, but the agent has not seen it yet: on again now, it would still take turns since 2026-12-01T10:00:00Z\n",
		`{"at":"2026-12-01T11:58:00Z"}`:                                "capture: off\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(status), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := checkTurns(home, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), &out); err != nil || !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: %v\n%swant %s", status, err, out.String(), want)
		}
	}
}

// The daemon's own wiring: the switch, the gate and the client.
func TestAgentShipsTurns(t *testing.T) {
	bin := buildUltron(t)
	home, root := turnsHome(t, true)
	trans, dir := t.TempDir(), config.TurnsDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"since":"2026-12-01T09:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{"demo-app", "acme-api"} {
		line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": "s-1", "cwd": filepath.Join(root, p),
			"timestamp": "2026-12-01T10:00:00Z", "message": map[string]any{"content": "words in " + p}})
		if err := os.WriteFile(filepath.Join(trans, string(rune('a'+i))+".jsonl"), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A session of the lane: what it answered follows the person's.
	laneRoot := t.TempDir()
	if err := config.WriteSecret(config.LanePath(home), fmt.Appendf(nil, `{"root":%q,"projects":{"demo-app":{"repo":%q}}}`, laneRoot, filepath.Join(root, "demo-app"))); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "demo-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (lane.Journal{Path: lane.JournalPath(filepath.Join(laneRoot, "demo-app"))}).Append(lane.Entry{At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Kind: lane.EntryExit, Item: "DEMO-1", Role: "writer", Session: "w-1", Exit: "done", Why: "the retry waits longer"}); err != nil {
		t.Fatal(err)
	}
	got := make(chan api.TurnsRequest, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == api.TurnsPath {
			var req api.TurnsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			got <- req
			_ = json.NewEncoder(w).Encode(api.TurnsResponse{Accepted: len(req.Turns)})
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "edge")
	if err := os.WriteFile(tok, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "agent", "--brain", srv.URL, "--transcripts", trans, "--token-file", tok)
	cmd.Env = append(os.Environ(), "ULTRON_HOME="+home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() }()
	for _, want := range []api.TurnRow{{Role: domain.TurnHuman, Text: "words in demo-app"}, {Role: domain.TurnWorker, Item: "DEMO-1", Text: "the retry waits longer"}} {
		select {
		case req := <-got:
			if len(req.Turns) != 1 || req.Turns[0].Text != want.Text || req.Turns[0].Role != want.Role || req.Turns[0].Item != want.Item || req.Turns[0].Project != "demo-app" {
				t.Fatalf("sent %+v, want %+v", req.Turns, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("no turn reached the brain, want %+v", want)
		}
	}
}

func TestSearchTurnsCommand(t *testing.T) {
	home, _ := turnsHome(t, false)
	var got api.TurnSearchRequest
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(api.TurnSearchResponse{Frame: api.TurnFrame, Withheld: 2, Results: []api.TurnResult{
			{Project: "demo-app", Date: "2026-12-01", Role: "human", Origin: "typed", Unattested: true, Session: "s-1", Snippet: "the retry"}}})
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(tok, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"retry", "loop", "--brain", srv.URL, "--token-file", tok, "--project", "Demo-App", "--role", "human", "--since", "2026-11-01"}
	if err := searchCmd(home, "", "search", args, &out); err == nil || path != "" {
		t.Fatalf("a turn filter without --turns: %v, called %q", err, path)
	}
	if err := searchCmd(home, "", "search", append(args, "--turns"), &out); err != nil {
		t.Fatal(err)
	}
	if want := api.TurnFrame + "\n2026-12-01 · human (unattested) · typed · demo-app · s-1 · the retry\n(2 withheld, flagged by today's rules: raise --k for the matches after them)\n"; out.String() != want || path != api.TurnSearchPath {
		t.Errorf("out = %q (%s), want %q", out.String(), path, want)
	}
	if got.Text != "retry loop" || got.Project != "demo-app" || got.Role != "human" || got.Since != "2026-11-01" {
		t.Errorf("sent %+v", got)
	}

	// A project turned off after the capture: no call, and the way out named.
	u, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	u.Tiers = map[string]domain.Tier{"demo-app": domain.TierOff}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	path = ""
	out.Reset()
	err = searchCmd(home, "", "search", append(args, "--turns"), &out)
	if err == nil || !strings.Contains(err.Error(), "turns purge --project demo-app") || path != "" || out.Len() != 0 {
		t.Errorf("off project: err %v, called %q, out %q", err, path, out.String())
	}
	if err := os.Remove(config.ConfigPath(home)); err != nil {
		t.Fatal(err)
	}
	if err := searchCmd(home, "", "search", append(args, "--turns"), &out); err == nil || path != "" {
		t.Errorf("no config: err %v, called %q", err, path)
	}
}

func TestTurnsBackfillCountsResumesAndPrintsNoText(t *testing.T) {
	home, root := turnsHome(t, false) // works with the capture off
	trans := t.TempDir()
	line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": "s-1", "cwd": filepath.Join(root, "demo-app"),
		"timestamp": "2026-12-01T10:00:00Z", "message": map[string]any{"content": "SPOKEN-WORDS here"}})
	if err := os.WriteFile(filepath.Join(trans, "a.jsonl"), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.TurnsRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sent += len(req.Turns)
		_ = json.NewEncoder(w).Encode(api.TurnsResponse{Accepted: len(req.Turns)})
	}))
	defer srv.Close()
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := turnsCmd(context.Background(), home, append([]string{"backfill", "--since", "2026-01-01", "--transcripts", trans, "--brain", srv.URL}, args...), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "SPOKEN") || strings.Contains(out.String(), trans) {
			t.Fatalf("the output holds text or a path: %s", out.String())
		}
		return out.String()
	}
	if out := run("--dry-run"); sent != 0 || config.Exists(config.TurnsDir(home)) || !strings.Contains(out, "nothing sent: files=1 read=1") ||
		!strings.Contains(out, "project demo-app                 1 tier=standard\n") {
		t.Fatalf("dry run sent %d:\n%s", sent, out)
	}
	if err := os.MkdirAll(filepath.Dir(config.TokenPath(home, domain.ClassEdge)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.TokenPath(home, domain.ClassEdge), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run(); sent != 1 || !strings.Contains(out, "accepted=1") {
		t.Fatalf("backfill sent %d:\n%s", sent, out)
	}
	if out := run(); sent != 1 || !strings.Contains(out, "read=0") {
		t.Fatalf("second backfill sent %d:\n%s", sent, out)
	}
}

func TestTurnsPurgeNeedsTheCuratingToken(t *testing.T) {
	home, _ := turnsHome(t, false)
	err := turnsCmd(context.Background(), home, []string{"purge", "--session", "s-1", "--brain", "http://127.0.0.1:1"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "turns purge needs the operator token") {
		t.Fatalf("err = %v", err)
	}
}

type turnSink struct{ texts []string }

func (s *turnSink) SendTurns(_ context.Context, req api.TurnsRequest) (api.TurnsResponse, error) {
	for _, r := range req.Turns {
		s.texts = append(s.texts, r.Session+": "+r.Text)
	}
	return api.TurnsResponse{Accepted: len(req.Turns)}, nil
}

// The real hook marks the session, and the pass and a backfill leave it and
// its subagents out; the config is broken for one of them.
func TestAnOffSessionGivesNoTurns(t *testing.T) {
	bin := buildUltron(t)
	home, root := turnsHome(t, false) // the marker does not wait for the switch
	cwd := filepath.Join(root, "demo-app")
	hook := func(session, home string, off string) {
		cmd := exec.Command(bin, "hook")
		cmd.Env = append(os.Environ(), "ULTRON_HOME="+home, "ULTRON_OFF="+off)
		b, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": session, "cwd": cwd, "prompt": "x"})
		cmd.Stdin = bytes.NewReader(b)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("hook: %v %s", err, out)
		}
	}
	hook("s-off", home, "1")
	hook("s-on", home, "")
	trans := t.TempDir()
	put := func(name, session, typ, words string) {
		line, _ := json.Marshal(map[string]any{"type": typ, "sessionId": session, "cwd": cwd, "timestamp": "2026-12-01T10:00:00Z",
			"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": words}}}})
		p := filepath.Join(trans, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("s-off.jsonl", "s-off", "user", "PRIVATE prompt")
	put("s-off/subagents/agent-a1.jsonl", "s-off", "assistant", "PRIVATE report")
	put("s-on.jsonl", "s-on", "user", "open words")
	for _, dir := range []string{config.TurnsDir(home), filepath.Join(config.TurnsDir(home), "backfill")} {
		sink := &turnSink{}
		p := turnPass(home, trans, dir, sink)
		p.Now = func() time.Time { return time.Now().Add(time.Hour) }
		if _, err := p.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(sink.texts) != 1 || sink.texts[0] != "s-on: open words" {
			t.Errorf("sent %q, want the open session alone", sink.texts)
		}
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	hook("s-off", broken, "1")
	if _, err := os.Stat(filepath.Join(config.TurnsDir(broken), "off", "s-off")); err != nil {
		t.Errorf("no marker under a broken config: %v", err)
	}
}

// A mistyped block must not fall back to a default: the backfill stops.
func TestABadTurnsBlockStopsTheBackfill(t *testing.T) {
	home, _ := turnsHome(t, false)
	u, err := userConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	u.Turns = json.RawMessage(`{"enabled":true,"tiers":["off"]}`)
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	err = turnsCmd(context.Background(), home, []string{"backfill", "--since", "2026-01-01", "--dry-run", "--transcripts", t.TempDir()}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "turns: tiers") {
		t.Fatalf("err = %v", err)
	}
}

// Sessions run with ULTRON_OFF=1 under an older hook left no marker, so a
// backfill never starts at the beginning by default.
func TestABackfillStartsAtADay(t *testing.T) {
	home, root := turnsHome(t, false)
	trans := t.TempDir()
	line := func(ts string) string {
		return `{"type":"user","sessionId":"s-1","cwd":"` + filepath.Join(root, "demo-app") + `","timestamp":"` + ts + `","message":{"content":"a turn said that day"}}` + "\n"
	}
	if err := os.WriteFile(filepath.Join(trans, "s-1.jsonl"), []byte(line("2026-11-30T23:59:59Z")+line("2026-12-01T00:00:00Z")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	run := func(args ...string) error {
		return turnsCmd(context.Background(), home, append([]string{"backfill", "--dry-run", "--transcripts", trans}, args...), &out)
	}
	for _, args := range [][]string{nil, {"--since", "yesterday"}} {
		if err := run(args...); err == nil || !strings.Contains(err.Error(), "needs --since") || out.Len() > 0 {
			t.Fatalf("%v: err = %v, out = %s", args, err, out.String())
		}
	}
	if err := run("--since", "2026-12-01"); err != nil || !strings.Contains(out.String(), "project demo-app                 1 ") {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
}

// The turns a project left behind are named when it is turned off, and only
// when it stops keeping them.
func TestProjectTierNamesTheTurnsLeftBehind(t *testing.T) {
	for _, tc := range []struct {
		enabled bool
		tier    domain.Tier
		want    bool
	}{{true, domain.TierOff, true}, {true, domain.TierTelemetry, true}, {true, domain.TierFull, false}, {false, domain.TierOff, false}} {
		home := tempHome(t)
		var out bytes.Buffer
		if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &out); err != nil {
			t.Fatal(err)
		}
		u, err := config.LoadUser(home)
		if err != nil {
			t.Fatal(err)
		}
		if tc.enabled {
			u.Turns = json.RawMessage(`{"enabled":true}`)
		}
		if err := config.SaveUser(home, u); err != nil {
			t.Fatal(err)
		}
		if err := projectTier(home, "Demo-App", tc.tier, &out); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "ultron turns purge --project demo-app"); got != tc.want {
			t.Errorf("enabled %v, tier %s: %q", tc.enabled, tc.tier, out.String())
		}
	}
}

func TestADryRunPrintsWhatBecameOfEachLeadingTag(t *testing.T) {
	home, root := turnsHome(t, false)
	trans := t.TempDir()
	var b []byte
	for _, s := range []string{"<bash-input>BODY</bash-input>", "<pasted_content>BODY</pasted_content> fix the login"} {
		line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": "s-1", "cwd": filepath.Join(root, "demo-app"),
			"timestamp": "2026-12-01T10:00:00Z", "message": map[string]any{"content": s}})
		b = append(append(b, line...), '\n')
	}
	for _, kind := range []string{"human", "peer", "peer"} {
		line, _ := json.Marshal(map[string]any{"type": "attachment", "sessionId": "s-1", "cwd": filepath.Join(root, "demo-app"),
			"timestamp": "2026-12-01T10:00:00Z", "attachment": map[string]any{"type": "queued_command", "prompt": "BODY " + kind, "commandMode": "prompt", "origin": map[string]any{"kind": kind}}})
		b = append(append(b, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(trans, "a.jsonl"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := turnsCmd(context.Background(), home, []string{"backfill", "--since", "2026-01-01", "--transcripts", trans, "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<bash-input> kept=0 dropped=1\n", "<pasted_content> kept=1 dropped=0\n",
		"queued by <human> kept=1 dropped=0\n", "queued by <peer> kept=0 dropped=2\n", "user line from <none> kept=1 dropped=1\n", "line type attachment               3\n", "line type user                     2\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "BODY") {
		t.Errorf("text printed:\n%s", out.String())
	}
}

// BenchmarkIdlePass is the daemon's cost when nothing was said: 2000
// transcripts, none touched since the last pass, behind the real gate, which
// reads config.json and lists the root of 60 projects on every pass.
func BenchmarkIdlePass(b *testing.B) {
	home, root := turnsHome(b, true)
	for i := range 60 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("demo-%d", i), ".git"), 0o700); err != nil {
			b.Fatal(err)
		}
	}
	trans := b.TempDir()
	for i := range 2000 {
		if err := os.WriteFile(filepath.Join(trans, fmt.Sprintf("s-%d.jsonl", i)), []byte("{}\n"), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	p := turnPass(home, trans, config.TurnsDir(home), &turnSink{})
	p.Idle = time.Nanosecond
	if st, err := p.Run(b.Context()); err != nil || st.Changed != 2000 {
		b.Fatal(st, err)
	}
	b.Run("pass", func(b *testing.B) {
		for b.Loop() {
			if st, err := p.Run(b.Context()); err != nil || st.Changed != 0 {
				b.Fatal(st, err)
			}
		}
	})
	b.Run("gate", func(b *testing.B) {
		for b.Loop() {
			if _, err := p.Gate(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
