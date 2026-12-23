package edge

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
)

func prePayload(cwd, tool, input string) []byte {
	return []byte(fmt.Sprintf(`{"session_id":"s1","cwd":%q,"hook_event_name":"PreToolUse","tool_name":%q,"tool_input":%s,"tool_use_id":"toolu_1"}`,
		cwd, tool, input))
}

// Handle names the call the governor decides on, and only that call.
func TestHandleNamesTheGovernedCall(t *testing.T) {
	app := FixtureRoot + "/demo-app"
	agentIn := `{"subagent_type":"backend-dev","description":"Ada - backend-dev | ULT-1","prompt":"brief"}`
	for _, c := range []struct {
		name    string
		payload []byte
		opt     func(*Options)
		want    *governor.Event
	}{
		{"Agent", prePayload(app, "Agent", agentIn), nil,
			&governor.Event{Tool: "Agent", Description: "Ada - backend-dev | ULT-1", SubagentType: "backend-dev", Project: "demo-app"}},
		{"Task", prePayload(app, "Task", agentIn), nil,
			&governor.Event{Tool: "Task", Description: "Ada - backend-dev | ULT-1", SubagentType: "backend-dev", Project: "demo-app"}},
		{"SendMessage to", prePayload(app, "SendMessage", `{"to":"a7","message":"go on"}`), nil, &governor.Event{Tool: "SendMessage", To: "a7", Project: "demo-app"}},
		{"SendMessage recipient", prePayload(app, "SendMessage", `{"recipient":"a8"}`), nil, &governor.Event{Tool: "SendMessage", To: "a8", Project: "demo-app"}},
		{"a telemetry project is governed too", prePayload(FixtureRoot+"/elsewhere", "Agent", agentIn), nil,
			&governor.Event{Tool: "Agent", Description: "Ada - backend-dev | ULT-1", SubagentType: "backend-dev", Project: "elsewhere"}},
		{"the spool cannot be written", prePayload(app, "Agent", agentIn), func(o *Options) {
			if err := os.WriteFile(o.SpoolDir, nil, 0o600); err != nil { // a file where the folder goes
				t.Fatal(err)
			}
			o.SpoolDir = filepath.Join(o.SpoolDir, "below")
		}, &governor.Event{Tool: "Agent", Description: "Ada - backend-dev | ULT-1", SubagentType: "backend-dev", Project: "demo-app"}},
		{"another tool", prePayload(app, "Bash", `{"command":"ls","description":"x | ULT-1"}`), nil, nil},
		{"after the call", bytes.Replace(prePayload(app, "Agent", agentIn), []byte("PreToolUse"), []byte("PostToolUse"), 1), nil, nil},
		{"an off project", prePayload(FixtureRoot+"/secret-lab", "Agent", agentIn), nil, nil},
		{"ULTRON_OFF", prePayload(app, "Agent", agentIn), func(o *Options) { o.Off = true }, nil},
	} {
		o := opts(t)
		if c.opt != nil {
			if err := os.MkdirAll(filepath.Dir(o.SpoolDir), 0o700); err != nil {
				t.Fatal(err)
			}
			c.opt(&o)
		}
		wrote, _, got, _ := Handle(bytes.NewReader(c.payload), o)
		if c.name == "the spool cannot be written" && wrote {
			t.Errorf("%s: the event was spooled", c.name)
		}
		switch {
		case c.want == nil && got != nil:
			t.Errorf("%s: governed %+v, want none", c.name, *got)
		case c.want != nil && (got == nil || *got != *c.want):
			t.Errorf("%s: governed %+v, want %+v", c.name, got, *c.want)
		}
	}
}

// The description the governor reads stays in memory: a telemetry project
// still spools none.
func TestGovernedDescriptionIsNotSpooled(t *testing.T) {
	o := opts(t)
	line := hookOne(t, o, prePayload(FixtureRoot+"/elsewhere", "Agent", `{"subagent_type":"backend-dev","description":"Ada | ULT-1"}`))
	if _, ok := line["desc"]; ok {
		t.Errorf("telemetry tier spooled the description: %v", line)
	}
}
