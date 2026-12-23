package edge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// testPolicy stands in for a user's config.json; any other folder gets the
// default, telemetry.
var testPolicy = domain.Policy{
	Default: domain.TierTelemetry,
	Tiers:   map[string]domain.Tier{"demo-app": domain.TierFull, "secret-lab": domain.TierOff, "ult-probe": domain.TierStandard},
	Aliases: map[string]string{"old-demo-app": "demo-app"},
}

func opts(t *testing.T, roots ...string) Options {
	t.Helper()
	if len(roots) == 0 {
		roots = []string{FixtureRoot}
	}
	return Options{
		SpoolDir: filepath.Join(t.TempDir(), "spool"),
		Roots:    roots,
		Policy:   testPolicy,
		Host:     "mac",
		Start:    time.Now(),
		Now:      func() time.Time { return fixedNow },
	}
}

func spoolLines(t *testing.T, o Options) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(spool.Path(o.SpoolDir, fixedNow))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if len(sc.Bytes())+1 > spool.MaxLine {
			t.Fatalf("line of %d bytes", len(sc.Bytes()))
		}
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad line %s: %v", sc.Bytes(), err)
		}
		out = append(out, m)
	}
	return out
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hooks", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hookOne(t *testing.T, o Options, payload []byte) map[string]any {
	t.Helper()
	wrote, err := RunHook(bytes.NewReader(payload), o)
	if err != nil || !wrote {
		t.Fatalf("RunHook wrote=%v err=%v", wrote, err)
	}
	lines := spoolLines(t, o)
	return lines[len(lines)-1]
}

func TestHookProjectsEveryFixture(t *testing.T) {
	names, payloads := Fixtures()
	if len(names) < 15 {
		t.Fatalf("only %d fixtures", len(names))
	}
	o := opts(t)
	for i, p := range payloads {
		if _, err := RunHook(bytes.NewReader(p), o); err != nil {
			t.Fatalf("%s: %v", names[i], err)
		}
	}
	lines := spoolLines(t, o)
	if len(lines) != len(names) {
		t.Fatalf("%d lines for %d fixtures", len(lines), len(names))
	}
	ids := map[any]bool{}
	for i, l := range lines {
		if l["project"] != "demo-app" || l["tier"] != "full" || l["v"] != float64(1) {
			t.Errorf("%s: %v", names[i], l)
		}
		if _, ok := l["hook_us"]; !ok {
			t.Errorf("%s: no self-timing", names[i])
		}
		ids[l["id"]] = true
	}
	if len(ids) != len(lines) {
		t.Errorf("duplicate event ids")
	}
}

func TestHookFieldsPerEvent(t *testing.T) {
	cases := []struct {
		file string
		want map[string]any
	}{
		{"SessionStart.json", map[string]any{"event": "SessionStart", "model": "claude-opus-5", "source": "startup", "repo": "demo-api", "item": "DEMO-1", "cwd": ".worktrees/demo-api/DEMO-1"}},
		{"PostToolUse.Bash.json", map[string]any{"tool": "Bash", "cmd_head": "go vet", "exit": float64(0), "duration_ms": float64(812), "effort": "high", "agent_type": "backend-dev"}},
		{"PostToolUse.BashCommit.json", map[string]any{"cmd_head": "git commit", "commit": "eb9d713", "subject": "Add the guard"}},
		{"PostToolUseFailure.Bash.json", map[string]any{"exit": float64(1), "cmd_head": "npm test"}},
		{"PostToolUse.Write.json", map[string]any{"target": ".worktrees/demo-api/DEMO-1/internal/x.go"}},
		{"PostToolUse.Read.json", map[string]any{"target": "GLOBAL_CONTEXT.md"}},
		{"PostToolUse.Agent.json", map[string]any{"subagent": "backend-dev", "desc": "DEMO-1 implement guard"}},
		{"PostToolUse.WebFetch.json", map[string]any{"target": "code.claude.com"}},
		{"PostToolUse.MCP.json", map[string]any{"tool": "mcp__railway__list-services"}},
		{"SubagentStop.json", map[string]any{"handback": "DEMO-1 backend-dev done @eb9d713", "agent": "a1b2c3d4e5f6a7b8c"}},
		{"StopFailure.json", map[string]any{"error_kind": "rate_limit"}},
		{"PreCompact.json", map[string]any{"trigger": "auto"}},
		{"SessionEnd.json", map[string]any{"reason": "prompt_input_exit"}},
		{"PermissionDenied.Bash.json", map[string]any{"event": "PermissionDenied", "tool": "Bash", "tool_use": "toolu_01PRE"}},
	}
	for _, tc := range cases {
		got := hookOne(t, opts(t), fixture(t, tc.file))
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", tc.file, k, got[k], v)
			}
		}
		if _, ok := got["target"]; ok && tc.file == "PostToolUse.MCP.json" {
			t.Errorf("MCP arguments leaked into target")
		}
	}
}

// The telemetry tier keeps ids, sizes and codes but no path or free text.
func TestHookTelemetryTierDropsPathsAndText(t *testing.T) {
	root := t.TempDir()
	o := opts(t, root)
	for _, f := range []string{"PostToolUse.BashCommit.json", "PostToolUse.Write.json", "PostToolUse.Agent.json", "SubagentStop.json"} {
		p := bytes.ReplaceAll(fixture(t, f), []byte(FixtureRoot+"/demo-app"), []byte(root+"/demo-new"))
		got := hookOne(t, o, p)
		if got["tier"] != "telemetry" || got["project"] != "demo-new" {
			t.Fatalf("%s: %v", f, got)
		}
		for _, k := range []string{"cwd", "target", "cmd_head", "desc", "subject", "handback", "item", "repo"} {
			if _, ok := got[k]; ok {
				t.Errorf("%s: telemetry kept %s=%v", f, k, got[k])
			}
		}
		// The transcript paths encode the cwd; only their file names stay.
		for _, k := range []string{"transcript", "agent_transcript"} {
			if v, _ := got[k].(string); strings.ContainsRune(v, '/') || strings.Contains(v, "demo-new") {
				t.Errorf("%s: telemetry kept %s=%v", f, k, v)
			}
		}
		if got["transcript"] != "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90.jsonl" {
			t.Errorf("%s: transcript = %v, want the file name", f, got["transcript"])
		}
	}
}

func TestHookOffWritesNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "quiet", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	payload := func(project string) []byte {
		return bytes.ReplaceAll(fixture(t, "PostToolUse.Bash.json"), []byte(FixtureRoot+"/demo-app"), []byte(root+"/"+project))
	}
	cases := map[string]func(o *Options) []byte{
		"ULTRON_OFF":     func(o *Options) []byte { o.Off = true; return payload("open") },
		".ultron-ignore": func(o *Options) []byte { return payload("quiet") },
		"off tier":       func(o *Options) []byte { return payload("secret-lab") },
		"process cwd off, unreadable stdin": func(o *Options) []byte {
			o.ProcCwd = filepath.Join(root, "quiet", "sub")
			return []byte("not json")
		},
	}
	for name, mk := range cases {
		o := opts(t, root)
		p := mk(&o)
		if wrote, _ := RunHook(bytes.NewReader(p), o); wrote {
			t.Errorf("%s: wrote a line", name)
		}
		if _, err := os.Stat(o.SpoolDir); !os.IsNotExist(err) {
			t.Errorf("%s: spool dir exists", name)
		}
	}
	// Control: the same payload in an open project is captured.
	o := opts(t, root)
	if wrote, _ := RunHook(bytes.NewReader(payload("open")), o); !wrote {
		t.Fatal("control: open project not captured")
	}
}

func TestHookFailOpen(t *testing.T) {
	o := opts(t)
	for _, in := range []string{"", "{", "[1,2]", `{"hook_event_name": 7, "cwd": ["x"]}`} {
		_, _ = RunHook(strings.NewReader(in), o)
	}
	lines := spoolLines(t, o)
	if len(lines) != 4 {
		t.Fatalf("%d lines, want 4", len(lines))
	}
	for _, l := range lines[:3] {
		if l["event"] != "hook_error" || l["err"] != "decode" {
			t.Errorf("got %v", l)
		}
	}
	if lines[3]["event"] != "unknown" || lines[3]["project"] != "_other" {
		t.Errorf("wrong-typed fields: %v", lines[3])
	}
	// An unwritable spool returns an error but never panics.
	o.SpoolDir = "/dev/null/spool"
	if wrote, err := RunHook(bytes.NewReader(fixture(t, "Stop.json")), o); wrote || err == nil {
		t.Errorf("unwritable spool: wrote=%v err=%v", wrote, err)
	}
}

func TestHookLineStaysUnderCap(t *testing.T) {
	long := strings.Repeat("word ", 2000)
	p := bytes.Replace(fixture(t, "PostToolUse.Agent.json"), []byte("DEMO-1 implement guard"), []byte(long), 1)
	p = bytes.Replace(p, []byte(`"tool_response":{"status":"completed"}`), []byte(`"tool_response":{"content":"`+strings.Repeat("y", 1<<20)+`"}`), 1)
	got := hookOne(t, opts(t), p)
	if got["out_bytes"].(float64) < 1<<20 {
		t.Errorf("out_bytes = %v", got["out_bytes"])
	}
	if d, _ := got["desc"].(string); len(d) > 160 {
		t.Errorf("desc of %d bytes", len(d))
	}
}

// A secret planted anywhere in a payload must never reach the spool. The
// low-entropy canary goes only where text is never stored; the high-entropy
// secret also goes into the scanned one-liners.
func TestHookSecretNeverReachesSpool(t *testing.T) {
	const canary = "hunter2-ULTRON-CANARY"
	const secret = "sk-live-Zq8XvR2mN4pL7tK9wY3bC6dF"
	payloads := []string{
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"Bash","tool_use_id":"t1",
		  "tool_input":{"command":"STRIPE_KEY=` + secret + ` curl -H 'Authorization: Bearer ` + secret + `' https://x/` + canary + `","description":"` + canary + `"},
		  "tool_response":{"stdout":"` + canary + ` ` + secret + `","stderr":"` + canary + `"}}`,
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"Bash","tool_use_id":"t2",
		  "tool_input":{"command":"git commit -m 'token=` + secret + `'"},
		  "tool_response":{"stdout":"[main abc1234] token=` + secret + `\n` + canary + `"}}`,
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"Write","tool_use_id":"t3",
		  "tool_input":{"file_path":"` + FixtureRoot + `/demo-app/.env.local","content":"KEY=` + secret + ` ` + canary + `"},"tool_response":{"content":"` + canary + `"}}`,
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"Agent","tool_use_id":"t4",
		  "tool_input":{"subagent_type":"x","description":"use ` + secret + `","prompt":"` + canary + `"},"tool_response":{"text":"` + canary + `"}}`,
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"WebFetch","tool_use_id":"t5",
		  "tool_input":{"url":"https://u:` + secret + `@x.example/?k=` + canary + `","prompt":"` + canary + `"},"tool_response":{"r":"` + canary + `"}}`,
		`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"mcp__x__y","tool_use_id":"t6",
		  "tool_input":{"q":"` + canary + `"},"tool_response":{"r":"` + secret + `"}}`,
		`{"hook_event_name":"PostToolUseFailure","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","tool_name":"Bash","tool_use_id":"t7",
		  "tool_input":{"command":"echo ` + canary + `"},"error":"Exit code 2\n` + canary + ` ` + secret + `"}`,
		`{"hook_event_name":"SubagentStop","session_id":"s1","agent_id":"a1","agent_type":"general-purpose","cwd":"` + FixtureRoot + `/demo-app","last_assistant_message":"done, key ` + secret + `\n` + canary + `"}`,
		`{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","prompt":"` + canary + ` ` + secret + `"}`,
		`{"hook_event_name":"PreCompact","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","trigger":"manual","custom_instructions":"` + canary + `"}`,
		`{"hook_event_name":"SessionStart","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","model":"` + canary + ` x","session_title":"` + canary + `"}`,
		`{"hook_event_name":"StopFailure","session_id":"s1","cwd":"` + FixtureRoot + `/demo-app","error":"` + canary + ` ` + secret + `"}`,
	}
	o := opts(t)
	for i, p := range payloads {
		if !strings.Contains(p, canary) || !json.Valid([]byte(strings.ReplaceAll(p, "\n", ""))) {
			t.Fatalf("payload %d is not a valid planted payload", i)
		}
		if wrote, err := RunHook(strings.NewReader(strings.ReplaceAll(p, "\n\t\t  ", "")), o); !wrote || err != nil {
			t.Fatalf("payload %d: wrote=%v err=%v", i, wrote, err)
		}
	}
	raw, err := os.ReadFile(spool.Path(o.SpoolDir, fixedNow))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, []byte("\n")); n != len(payloads) {
		t.Fatalf("%d lines, want %d", n, len(payloads))
	}
	for _, needle := range []string{canary, secret, "Zq8XvR2mN4pL7tK9wY3bC6dF", "hunter2"} {
		if bytes.Contains(raw, []byte(needle)) {
			t.Errorf("spool contains %q:\n%s", needle, raw)
		}
	}
	if !bytes.Contains(raw, []byte(`"subject":"[quarantined]"`)) || !bytes.Contains(raw, []byte(`"handback":"[quarantined]"`)) {
		t.Errorf("scanned fields were not quarantined:\n%s", raw)
	}
}

func realFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hooks", "real", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHookProjectsEveryRealFixture(t *testing.T) {
	names, payloads := RealFixtures()
	if len(names) < 20 {
		t.Fatalf("only %d real fixtures", len(names))
	}
	o := opts(t, RealRoot)
	tick := 0
	o.Now = func() time.Time { tick++; return fixedNow.Add(time.Duration(tick)) }
	home, err := os.UserHomeDir()
	if err != nil || len(home) < 2 {
		t.Fatalf("no home dir: %q %v", home, err)
	}
	dashed := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(home, "-")
	for i, p := range payloads {
		if bytes.Contains(p, []byte(home+"/")) || bytes.Contains(p, []byte(dashed+"-")) {
			t.Errorf("%s: unscrubbed home path", names[i])
		}
		if _, err := RunHook(bytes.NewReader(p), o); err != nil {
			t.Fatalf("%s: %v", names[i], err)
		}
	}
	lines := spoolLines(t, o)
	if len(lines) != len(names) {
		t.Fatalf("%d lines for %d fixtures", len(lines), len(names))
	}
	ids := map[any]bool{}
	for i, l := range lines {
		if l["project"] != "ult-probe" || l["tier"] != "standard" || l["event"] == "unknown" {
			t.Errorf("%s: %v", names[i], l)
		}
		ids[l["id"]] = true
	}
	if len(ids) != len(lines) {
		t.Errorf("duplicate event ids")
	}
}

func TestHookFieldsPerRealEvent(t *testing.T) {
	cases := []struct {
		file string
		want map[string]any
	}{
		{"PreToolUse.Bash", map[string]any{"model": "claude-haiku-5-5", "effort": "medium", "perm": "auto", "tool": "Bash"}},
		{"PostToolUse.Bash", map[string]any{"exit": float64(0), "cmd_head": "echo", "duration_ms": float64(753), "effort": "medium"}},
		{"PostToolUse.Bash.subagent", map[string]any{"agent": "a6a28d0ef66e7e1a7", "agent_type": "general-purpose", "exit": float64(0)}},
		{"PostToolUseFailure.Bash", map[string]any{"exit": float64(1), "cmd_head": "false", "duration_ms": float64(19)}},
		{"PostToolUse.Agent.async", map[string]any{"subagent": "general-purpose", "tool": "Agent"}},
		{"PostToolUse.Agent.completed", map[string]any{"tool": "Agent"}},
		{"PostToolUse.SubagentHandback", map[string]any{"agent": "a671e70fa18dfe20e", "handback": "<text>"}},
		{"PostToolBatch.main", map[string]any{"event": "PostToolBatch", "model": "claude-haiku-5-5"}},
		{"PostToolBatch.subagent", map[string]any{"event": "PostToolBatch", "agent": "a6a28d0ef66e7e1a7", "agent_type": "general-purpose"}},
		{"SubagentStart", map[string]any{"agent": "a6a28d0ef66e7e1a7", "agent_type": "general-purpose"}},
		{"SubagentStop.background", map[string]any{"agent": "a6a28d0ef66e7e1a7", "effort": "medium"}},
		{"SessionStart.startup", map[string]any{"source": "startup"}},
		{"SessionStart.resume", map[string]any{"source": "resume"}},
		{"SessionStart.compact", map[string]any{"source": "compact", "model": "claude-haiku-5-5"}},
		{"PreCompact", map[string]any{"trigger": "manual"}},
		{"PostCompact", map[string]any{"trigger": "manual"}},
		{"SessionEnd.sigterm", map[string]any{"reason": "other"}},
		{"Stop", map[string]any{"event": "Stop", "effort": "medium"}},
	}
	for _, tc := range cases {
		got := hookOne(t, opts(t, RealRoot), realFixture(t, tc.file))
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", tc.file, k, got[k], v)
			}
		}
	}
	// The Agent-tool SubagentStop has no message at all; the compaction one
	// carries the whole summary and must not become a handback.
	for _, f := range []string{"SubagentStop.background", "SubagentStop.foreground", "SubagentStop.compaction"} {
		if h, ok := hookOne(t, opts(t, RealRoot), realFixture(t, f))["handback"]; ok {
			t.Errorf("%s: handback = %v", f, h)
		}
	}
}

// A commit hidden behind an earlier segment or a git option is still one.
func TestHookCommitIdioms(t *testing.T) {
	base := fixture(t, "PostToolUse.BashCommit.json")
	cases := map[string]string{
		`git add -A && git commit -qm \"Add the guard\"`:                     `[item/DEMO-1 eb9d713] Add the guard\n 2 files changed`,
		`git -C /Users/dev/www/demo-app commit -qm \"Add the guard\"`:        `[item/DEMO-1 eb9d713] Add the guard\n 2 files changed`,
		`git add -A; git status --short && git commit -qm \"Add the guard\"`: `M  x.go\n[item/DEMO-1 eb9d713] Add the guard\n 1 file changed`,
	}
	for cmd, stdout := range cases {
		p := bytes.Replace(base, []byte(`git commit -qm \"Add the guard\"`), []byte(cmd), 1)
		p = bytes.Replace(p, []byte(`[item/DEMO-1 eb9d713] Add the guard\n 2 files changed`), []byte(stdout), 1)
		if !json.Valid(p) {
			t.Fatalf("%s: invalid payload", cmd)
		}
		got := hookOne(t, opts(t), p)
		if got["commit"] != "eb9d713" || got["subject"] != "Add the guard" {
			t.Errorf("%s: commit=%v subject=%v", cmd, got["commit"], got["subject"])
		}
	}
}

// A credential in the cwd name also sits, dash-encoded, in the transcript
// directory; quarantining the cwd alone left it there.
func TestHookCwdSecretLeavesNoTranscriptPath(t *testing.T) {
	const secret = "9e8b2f6a-7d1c-4e90-8b7c-2a1e5d3f4c1a"
	const session = "a179cf88-ded4-48ce-8edc-d5eff268ec33"
	dir := "/Users/dev/.claude/projects/-Users-dev-www-demo-app-x-" + secret + "/"
	p := mustJSON(map[string]any{
		"hook_event_name": "SubagentStop", "session_id": session, "agent_id": "a671e70fa18dfe20e",
		"cwd": FixtureRoot + "/demo-app/x_" + secret, "transcript_path": dir + session + ".jsonl",
		"agent_transcript_path": dir + session + "/subagents/agent-a671e70fa18dfe20e.jsonl",
	})
	m := hookOne(t, opts(t), p)
	for _, k := range []string{"cwd", "transcript", "agent_transcript"} {
		if m[k] != "[quarantined]" {
			t.Errorf("%s = %v", k, m[k])
		}
	}
	// A clean cwd keeps both paths, session and agent ids included.
	clean := mustJSON(map[string]any{
		"hook_event_name": "SubagentStop", "session_id": session, "agent_id": "a671e70fa18dfe20e",
		"cwd": FixtureRoot + "/demo-app", "transcript_path": "/Users/dev/.claude/projects/-Users-dev-www-demo-app/" + session + ".jsonl",
		"agent_transcript_path": "/Users/dev/.claude/projects/-Users-dev-www-demo-app/" + session + "/subagents/agent-a671e70fa18dfe20e.jsonl",
	})
	m = hookOne(t, opts(t), clean)
	if m["transcript"] == "[quarantined]" || m["agent_transcript"] == "[quarantined]" || m["transcript"] == nil {
		t.Errorf("clean paths dropped: %v %v", m["transcript"], m["agent_transcript"])
	}
}

// The transcript dir dash-encodes the cwd, which erases separator-dependent
// secrets such as a URL password: the verdict comes from the raw cwd.
func TestHookCwdURLSecretQuarantinesTranscripts(t *testing.T) {
	const session = "a179cf88-ded4-48ce-8edc-d5eff268ec33"
	dir := "/Users/dev/.claude/projects/-Users-dev-www-demo-app-postgres--u-p4ss-h/"
	p := mustJSON(map[string]any{
		"hook_event_name": "SubagentStop", "session_id": session, "agent_id": "a671e70fa18dfe20e",
		"cwd": FixtureRoot + "/demo-app/postgres:/u:p4ss@h", "transcript_path": dir + session + ".jsonl",
		"agent_transcript_path": dir + session + "/subagents/agent-a671e70fa18dfe20e.jsonl",
	})
	m := hookOne(t, opts(t), p)
	for _, k := range []string{"cwd", "transcript", "agent_transcript"} {
		if m[k] != "[quarantined]" {
			t.Errorf("%s = %v", k, m[k])
		}
	}
}

// A quarantined cwd must not take the worktree's repo and item with it.
func TestHookQuarantinedCwdKeepsItem(t *testing.T) {
	p := mustJSON(map[string]any{
		"hook_event_name": "Stop", "session_id": "s1",
		"cwd": FixtureRoot + "/demo-app/.worktrees/demo-api/DEMO-1/9e8b2f6a-7d1c-4e90-8b7c-2a1e5d3f4c1a",
	})
	m := hookOne(t, opts(t), p)
	if m["cwd"] != "[quarantined]" || m["repo"] != "demo-api" || m["item"] != "DEMO-1" {
		t.Errorf("cwd=%v repo=%v item=%v", m["cwd"], m["repo"], m["item"])
	}
	p = mustJSON(map[string]any{
		"hook_event_name": "Stop", "session_id": "s1",
		"cwd": FixtureRoot + "/demo-app/.worktrees/demo-api/9e8b2f6a-7d1c-4e90-8b7c-2a1e5d3f4c1a/x",
	})
	if m = hookOne(t, opts(t), p); m["item"] != nil || m["repo"] != "demo-api" {
		t.Errorf("a folder that is no item id: repo=%v item=%v", m["repo"], m["item"])
	}
}

// A cwd too long to ship goes as none, never as a prefix naming another
// folder; one at the cap ships whole.
func TestHookLongCwdShipsNone(t *testing.T) {
	for _, c := range []struct {
		n    int
		want bool
	}{{maxCwd, true}, {maxCwd + 1, false}} {
		rel := strings.Repeat("d/", (c.n-1)/2) + strings.Repeat("d", c.n-(c.n-1)/2*2)
		p := mustJSON(map[string]any{"hook_event_name": "Stop", "session_id": "s1", "cwd": FixtureRoot + "/demo-app/" + rel})
		m := hookOne(t, opts(t), p)
		got, ok := m["cwd"].(string)
		if c.want && got != rel || !c.want && ok {
			t.Errorf("rel of %d bytes: cwd %q (%v)", len(rel), got, ok)
		}
	}
}

// relPath cleans the path, which can splice a URL password back together
// after the raw path passed the scan.
func TestHookTargetScannedAfterClean(t *testing.T) {
	for _, sub := range []string{"postgres:/./u:p4ss@h/x", "postgres:/x/../u:p4ss@h/x"} {
		p := mustJSON(map[string]any{
			"hook_event_name": "PostToolUse", "session_id": "s1", "cwd": FixtureRoot + "/demo-app",
			"tool_name": "Read", "tool_use_id": "t1", "tool_input": map[string]any{"file_path": FixtureRoot + "/demo-app/" + sub},
		})
		if m := hookOne(t, opts(t), p); m["target"] != "[quarantined]" {
			t.Errorf("%s: target = %v", sub, m["target"])
		}
	}
}

// Every line names its harness; the backend is a label derived from the
// base URL, which never reaches the spool.
func TestHookStampsHarnessAndBackendLabel(t *testing.T) {
	const base = "http://127.0.0.1:11434"
	t.Setenv("ANTHROPIC_BASE_URL", base)
	o := HookOptionsFromEnv(time.Now(), filepath.Join(t.TempDir(), "spool"))
	if o.Backend != domain.BackendOllama {
		t.Fatalf("backend from env: %q", o.Backend)
	}
	t.Setenv("ANTHROPIC_BASE_URL", "")
	if o := HookOptionsFromEnv(time.Now(), ""); o.Backend != domain.BackendAnthropic {
		t.Fatalf("unset base URL: %q", o.Backend)
	}

	tagged := opts(t)
	tagged.Backend = domain.BackendOllama
	plain := opts(t)
	plain.Backend = ""
	p := fixture(t, "PostToolUse.Bash.json")
	if m := hookOne(t, tagged, p); m["harness"] != "claude-code" || m["backend"] != "ollama" {
		t.Errorf("tagged: harness=%v backend=%v", m["harness"], m["backend"])
	}
	if m := hookOne(t, plain, p); m["harness"] != "claude-code" || m["backend"] != nil {
		t.Errorf("unknown base URL: harness=%v backend=%v", m["harness"], m["backend"])
	}
	b, err := os.ReadFile(spool.Path(tagged.SpoolDir, fixedNow))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("11434")) || bytes.Contains(b, []byte("127.0.0.1")) {
		t.Errorf("the base URL reached the spool: %s", b)
	}
}

// A relative file_path resolves against the cwd and is stored relative to
// the project folder, where the card joins it; one climbing out of the
// project is stored whole.
func TestHookRelativeTargetFromASubfolder(t *testing.T) {
	for _, c := range []struct{ fp, want string }{
		{"x.go", "wt/x.go"},
		{"sub/../y.go", "wt/y.go"},
		{"../z.go", "z.go"},
		{"../../other-app/a.go", ""},
		{FixtureRoot + "/demo-app/wt/x.go", "wt/x.go"},
	} {
		p := mustJSON(map[string]any{
			"hook_event_name": "PostToolUse", "session_id": "s1", "cwd": FixtureRoot + "/demo-app/wt",
			"tool_name": "Edit", "tool_use_id": "t1", "tool_input": map[string]any{"file_path": c.fp},
		})
		if got, _ := hookOne(t, opts(t), p)["target"].(string); got != c.want {
			t.Errorf("%s: target %q, want %q", c.fp, got, c.want)
		}
	}
}

// Fields that skip OneLine ship no control character either: a path or a
// slug holding one is dropped or named other, never reshaped.
func TestHookShipsNoControlCharacter(t *testing.T) {
	cwd := FixtureRoot + "/demo-app"
	for name, c := range map[string]struct {
		p         map[string]any
		key, want string
	}{
		"desc":     {map[string]any{"cwd": cwd, "tool_name": "Agent", "tool_input": map[string]any{"description": "Fix\tthe\u0085loop"}}, "desc", "Fix the loop"},
		"cwd":      {map[string]any{"cwd": cwd + "/sub\tdir"}, "cwd", ""},
		"target":   {map[string]any{"cwd": cwd, "tool_name": "Read", "tool_input": map[string]any{"file_path": cwd + "/a\u0085.go"}}, "target", ""},
		"cmd_head": {map[string]any{"cwd": cwd, "tool_name": "Bash", "tool_input": map[string]any{"command": "l\x01s -la"}}, "cmd_head", "?"},
		"project":  {map[string]any{"cwd": FixtureRoot + "/demo\tapp"}, "project", domain.OtherProject},
	} {
		c.p["hook_event_name"], c.p["session_id"], c.p["tool_use_id"] = "PreToolUse", "s1", "t1"
		m := hookOne(t, opts(t), mustJSON(c.p))
		if got, _ := m[c.key].(string); got != c.want {
			t.Errorf("%s: %s = %q, want %q", name, c.key, got, c.want)
		}
	}
}

// A run whose event has no cwd (a subagent at the project root) ships the
// folder its Bash command cds into as the target, when that folder is in
// the same project at standard tier or above; a telemetry project, another
// project, an event that has a cwd and a non-Bash tool ship none.
func TestHookBashCdTarget(t *testing.T) {
	proj := FixtureRoot + "/demo-app"
	for name, c := range map[string]struct {
		cwd, tool, cmd, want string
	}{
		"cd":                 {proj, "Bash", "cd " + proj + "/.worktrees/demo/DEMO-7 && python3 x.py", ".worktrees/demo/DEMO-7"},
		"git -C":             {proj, "Bash", "git -C " + proj + "/wt status", "wt"},
		"alias folder":       {proj, "Bash", "cd " + FixtureRoot + "/old-demo-app/wt && ls", "wt"},
		"project root":       {proj, "Bash", "cd " + proj + " && ls", ""},
		"another project":    {proj, "Bash", "cd " + FixtureRoot + "/ult-probe/wt && ls", ""},
		"outside the roots":  {proj, "Bash", "cd /tmp/wt && ls", ""},
		"off project":        {proj, "Bash", "cd " + FixtureRoot + "/secret-lab/wt && ls", ""},
		"event has a cwd":    {proj + "/sub", "Bash", "cd " + proj + "/wt && ls", ""},
		"telemetry":          {FixtureRoot + "/other-app", "Bash", "cd " + FixtureRoot + "/other-app/wt && ls", ""},
		"suspicious":         {proj, "Bash", "cd " + proj + "/sk-live-Zq8XvR2mN4pL7tK9wY3bC6dF && ls", "[quarantined]"},
		"cut":                {proj, "Bash", "cd " + proj + "/" + strings.Repeat("y", 301) + " && ls", ""},
		"not a cd":           {proj, "Bash", "python3 " + proj + "/wt/x.py", ""},
		"substitution first": {proj, "Bash", "x=$(pwd) && cd " + proj + "/wt", ""},
	} {
		p := mustJSON(map[string]any{
			"hook_event_name": "PostToolUse", "session_id": "s1", "agent_id": "a1", "agent_type": "backend-dev", "cwd": c.cwd,
			"tool_name": c.tool, "tool_use_id": "t1", "tool_input": map[string]any{"command": c.cmd},
		})
		m := hookOne(t, opts(t), p)
		if got, _ := m["target"].(string); got != c.want {
			t.Errorf("%s: target %q, want %q", name, got, c.want)
		}
		if _, ok := m["cwd"]; ok && name != "event has a cwd" {
			t.Errorf("%s: cwd %v", name, m["cwd"])
		}
	}
}

func TestHookWakesTheTurnPassOnlyWhereItWaits(t *testing.T) {
	stop := `{"hook_event_name":"Stop","session_id":"s-1","cwd":"` + FixtureRoot + `/demo-app"}`
	o := opts(t)
	o.TurnsDir = filepath.Join(t.TempDir(), "turns")
	wake := TurnWakePath(o.TurnsDir)
	if wrote, err := RunHook(strings.NewReader(stop), o); !wrote || err != nil {
		t.Fatalf("capture off: wrote %v, %v", wrote, err)
	}
	if _, err := os.Stat(o.TurnsDir); err == nil {
		t.Fatal("the hook created the turns folder: the capture is off")
	}
	if err := os.MkdirAll(o.TurnsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wake, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := fixedNow.Add(-time.Hour)
	for _, c := range []struct {
		payload string
		want    bool
	}{
		{strings.Replace(stop, "Stop", "PreToolUse", 1), false},
		{strings.Replace(stop, "/demo-app", "/secret-lab", 1), false},
		{stop, true},
	} {
		if err := os.Chtimes(wake, old, old); err != nil {
			t.Fatal(err)
		}
		if _, err := RunHook(strings.NewReader(c.payload), o); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(wake); err != nil || fi.ModTime().Equal(fixedNow) != c.want {
			t.Errorf("%s: touched %v, want %v (%v)", c.payload, !c.want, c.want, err)
		}
	}
}

func TestHookOffMarksTheSessionIDOnly(t *testing.T) {
	o := opts(t)
	o.Off, o.TurnsDir = true, filepath.Join(t.TempDir(), "turns")
	for _, in := range []string{`{"session_id":"s-off","cwd":"/Users/alice/www/demo-app","prompt":"PRIVATE"}`, `{"session_id":"s-off"}`,
		`{"session_id":"../escape"}`, `{"session_id":".."}`, `{"session_id":""}`, "not json"} {
		if wrote, _ := RunHook(strings.NewReader(in), o); wrote {
			t.Errorf("%s: wrote a line", in)
		}
	}
	var files []string
	_ = filepath.WalkDir(o.TurnsDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			fi, _ := d.Info()
			files = append(files, fmt.Sprintf("%s %d %o", d.Name(), fi.Size(), fi.Mode().Perm()))
		}
		return nil
	})
	if len(files) != 1 || files[0] != "s-off 0 600" {
		t.Fatalf("files = %v, want one empty marker", files)
	}
}

// An event that cannot be written leaves the time of the first one.
func TestHookMarksALostEvent(t *testing.T) {
	stop := fixture(t, "Stop.json")
	for name, lose := range map[string]func(o Options) error{
		"event":        func(o Options) error { _, err := RunHook(bytes.NewReader(stop), o); return err },
		"error event":  func(o Options) error { _, _ = RunHook(strings.NewReader("{"), o); return nil },
		"config error": WriteConfigError,
	} {
		o := opts(t)
		o.LostPath = filepath.Join(t.TempDir(), "hook-lost")
		_ = lose(o)
		if _, err := os.Stat(o.LostPath); err == nil || len(spoolLines(t, o)) != 1 {
			t.Fatalf("%s, anchor: a written event is taken for a lost one", name)
		}
		if err := os.Chmod(o.SpoolDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(o.SpoolDir, 0o700) })
		if err := os.Remove(spool.Path(o.SpoolDir, fixedNow)); err == nil {
			t.Skip("this user writes where nobody may")
		}
		if err := os.Chmod(spool.Path(o.SpoolDir, fixedNow), 0o400); err != nil {
			t.Fatal(err)
		}
		_ = lose(o)
		fi, err := os.Stat(o.LostPath)
		if err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != 0 {
			t.Errorf("%s was lost without a trace: %v", name, err)
			continue
		}
		first := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		if err := os.Chtimes(o.LostPath, first, first); err != nil {
			t.Fatal(err)
		}
		_ = lose(o)
		if fi, err := os.Stat(o.LostPath); err != nil || !fi.ModTime().Equal(first) {
			t.Errorf("%s: a later loss moved the time of the first", name)
		}
	}
}
