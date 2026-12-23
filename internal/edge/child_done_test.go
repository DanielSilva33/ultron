package edge

import (
	"os"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Only a call that waited for its child tells its end, and at every tier:
// the cap counts all agents. A background call answers at once.
func TestForegroundAgentCallTellsTheEnd(t *testing.T) {
	const done, started = "testdata/hooks/real/PostToolUse.Agent.completed.json", "testdata/hooks/real/PostToolUse.Agent.async.json"
	for _, c := range []struct {
		file        string
		tier        domain.Tier
		child, ends any
	}{
		{done, domain.TierStandard, "a671e70fa18dfe20e", true},
		{done, domain.TierTelemetry, "a671e70fa18dfe20e", true},
		{started, domain.TierStandard, "a6a28d0ef66e7e1a7", nil},
		{started, domain.TierTelemetry, nil, nil},
		{"testdata/hooks/real/SubagentStop.foreground.json", domain.TierStandard, nil, nil},
	} {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		o := opts(t, "/Users/u/www")
		o.Policy = domain.Policy{Default: c.tier}
		m := hookOne(t, o, b)
		if m["child"] != c.child || m["child_done"] != c.ends || m["tier"] != string(c.tier) {
			t.Errorf("%s at %s: child %v done %v tier %v, want %v %v", c.file, c.tier, m["child"], m["child_done"], m["tier"], c.child, c.ends)
		}
		if c.tier == domain.TierTelemetry && m["desc"] != nil {
			t.Errorf("%s: a telemetry line has a description: %v", c.file, m["desc"])
		}
	}
}

// A completed status that names no agent ends nothing.
func TestACompletedCallWithNoIDTellsNothing(t *testing.T) {
	for _, resp := range []string{`{"status":"completed"}`, `{"status":"completed","agentId":"no id"}`, `"completed"`, `{"status":true,"agentId":"a1"}`} {
		m := hookOne(t, opts(t), []byte(`{"session_id":"s","cwd":"`+FixtureRoot+`/demo-app","hook_event_name":"PostToolUse","tool_name":"Agent","tool_use_id":"t","tool_input":{},"tool_response":`+resp+`}`))
		if m["child_done"] != nil {
			t.Errorf("%s: child_done = %v", resp, m["child_done"])
		}
	}
}
