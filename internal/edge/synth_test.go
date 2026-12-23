package edge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestSynthesizeIsDeterministicAndTiered(t *testing.T) {
	root := t.TempDir()
	pol := domain.Policy{Default: domain.TierStandard, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff, "quiet-app": domain.TierTelemetry}}
	o := Options{Roots: ExpandRoots([]string{root}), Policy: pol, Host: "mac-1"}
	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	p := func(cwd string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"hook_event_name": json.RawMessage(`"SubagentStart"`), "session_id": json.RawMessage(`"s-1"`),
			"agent_id": json.RawMessage(`"a-1"`), "agent_type": json.RawMessage(`"code-reviewer"`), "cwd": json.RawMessage(`"` + cwd + `"`)}
	}
	for _, d := range []string{"demo-app/sub", "secret-lab", "quiet-app"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cwd := filepath.Join(root, "demo-app", "sub")
	a, ok, err := Synthesize(p(cwd), cwd, ts, "SubagentStart", o)
	b, _, _ := Synthesize(p(cwd), cwd, ts, "SubagentStart", o)
	if err != nil || !ok || string(a) != string(b) {
		t.Fatalf("same input, same line: %s / %s (%v)", a, b, err)
	}
	var ev Event
	if err := json.Unmarshal(a, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.TS != "2026-12-01T09:00:00Z" || ev.Harness != "claude-code" || ev.Project != "demo-app" || ev.Cwd != "sub" ||
		ev.AgentType != "code-reviewer" || len(ev.ID) != 32 || strings.Contains(string(a), "hook_us") {
		t.Errorf("event %s", a)
	}
	if c, _, _ := Synthesize(p(cwd), cwd, ts, "other-key", o); string(c) == string(a) {
		t.Error("the key must reach the id")
	}
	quiet := filepath.Join(root, "quiet-app")
	if q, _, _ := Synthesize(p(quiet), quiet, ts, "k", o); strings.Contains(string(q), `"cwd"`) {
		t.Errorf("telemetry keeps no path: %s", q)
	}
	off := filepath.Join(root, "secret-lab")
	if l, ok, err := Synthesize(p(off), off, ts, "k", o); ok || l != nil || err != nil {
		t.Errorf("off project wrote %s %v", l, err)
	}
}
