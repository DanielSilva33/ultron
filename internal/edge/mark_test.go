package edge

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

func TestMarkText(t *testing.T) {
	for _, c := range []struct {
		cmd, want string
		ok        bool
	}{
		{`ultron mark 'red test done | next: migration'`, "red test done | next: migration", true},
		{`ultron mark 'tests green' && go test ./...`, "tests green", true},
		{`ultron mark "step \"two\"; next" ; make check`, `step "two"; next`, true},
		{`cd /tmp/x && FOO=1 /opt/bin/ultron mark half done || true`, "half done", true},
		{"ultron mark 'a'\\\n'b' && x", "ab", true},
		{`ultron mark`, "", true},
		{`go test ./... && ultron mark 'late'`, "", false},
		{`ultron runs --live`, "", false},
		{`echo 'ultron mark x'`, "", false},
		{`ultron mark 'unterminated && go test`, "", false},
		{`ultron mark $(cat secret) && x`, "", false},
		{``, "", false},
	} {
		got, ok := MarkText(c.cmd)
		if got != c.want || ok != c.ok {
			t.Errorf("MarkText(%q) = %q, %v; want %q, %v", c.cmd, got, ok, c.want, c.ok)
		}
	}
}

func bashPre(cwd, cmd string) []byte {
	b, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "s1", "agent_id": "a1", "agent_type": "backend-dev",
		"cwd": cwd, "tool_name": "Bash", "tool_use_id": "toolu_1", "tool_input": map[string]any{"command": cmd},
	})
	return b
}

func TestHookWritesMarkEvent(t *testing.T) {
	o := opts(t)
	cmd := "ultron mark 'handler done | next: dbtest' && go test ./..."
	if wrote, err := RunHook(bytes.NewReader(bashPre(FixtureRoot+"/demo-app", cmd)), o); !wrote || err != nil {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	lines := spoolLines(t, o)
	if len(lines) != 2 || lines[0]["event"] != "PreToolUse" || lines[0]["cmd_head"] != "ultron mark" {
		t.Fatalf("lines %v", lines)
	}
	m := lines[1]
	if m["event"] != "mark" || m["desc"] != "handler done | next: dbtest" || m["agent"] != "a1" || m["session"] != "s1" ||
		m["tool"] != nil || m["tool_use"] != nil || m["id"] == lines[0]["id"] {
		t.Errorf("mark %v", m)
	}
	// A replayed payload yields the same id, so the brain dedups it.
	_, _ = RunHook(bytes.NewReader(bashPre(FixtureRoot+"/demo-app", cmd)), o)
	if again := spoolLines(t, o); again[3]["id"] != m["id"] {
		t.Errorf("mark id not deterministic: %v vs %v", again[3]["id"], m["id"])
	}
	// Only PreToolUse marks: the PostToolUse of the same command adds none.
	post := bytes.Replace(bashPre(FixtureRoot+"/demo-app", cmd), []byte("PreToolUse"), []byte("PostToolUse"), 1)
	_, _ = RunHook(bytes.NewReader(post), o)
	if n := len(spoolLines(t, o)); n != 5 {
		t.Errorf("%d lines after PostToolUse, want 5", n)
	}
}

func TestHookMarkCapsAndScansText(t *testing.T) {
	secret := "sk-live-" + "Zq8XvR2mN4pL7tK9wY3bC6dF"
	for _, c := range []struct{ name, text, want string }{
		{"secret", "deploy key " + secret + " | next: rotate", scanner.Quarantined},
		{"long", strings.Repeat("x", 500), strings.Repeat("x", maxMark)},
	} {
		o := opts(t)
		if wrote, err := RunHook(bytes.NewReader(bashPre(FixtureRoot+"/demo-app", "ultron mark '"+c.text+"' && true")), o); !wrote || err != nil {
			t.Fatalf("%s: wrote=%v err=%v", c.name, wrote, err)
		}
		lines := spoolLines(t, o)
		if len(lines) != 2 || lines[1]["desc"] != c.want {
			t.Errorf("%s: lines %v", c.name, lines)
		}
		raw, _ := os.ReadFile(spool.Path(o.SpoolDir, fixedNow))
		if bytes.Contains(raw, []byte("Zq8XvR2mN4pL7tK9wY3bC6dF")) {
			t.Errorf("%s: secret reached the spool", c.name)
		}
	}
}

func TestHookTelemetryTierWritesNoMark(t *testing.T) {
	root := t.TempDir()
	o := opts(t, root)
	if wrote, err := RunHook(bytes.NewReader(bashPre(root+"/demo-new", "ultron mark 'private intent' && true")), o); !wrote || err != nil {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	lines := spoolLines(t, o)
	if len(lines) != 1 || lines[0]["tier"] != "telemetry" || lines[0]["event"] != "PreToolUse" {
		t.Errorf("lines %v", lines)
	}
}
