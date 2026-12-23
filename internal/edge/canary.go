package edge

import (
	"bytes"
	"encoding/json"
)

// Carrier plants a value in one free-text field the hook persists. The
// payload runs in a full-tier project, so the field is really stored.
type Carrier struct {
	Field   string // spool key
	Name    string
	Payload func(v string) []byte
}

// CanaryControl must land unchanged in every carrier's field; without it a
// "nothing leaked" result could mean the field was never stored.
const CanaryControl = "ultron-canary-control"

const canaryCwd = FixtureRoot + "/" + FixtureProject

// Carriers lists every hook field that holds text from the payload rather
// than an id: the scanned one-liners, the command head, paths and the
// free-form enums.
func Carriers() []Carrier {
	base := func(event string) map[string]any {
		return map[string]any{"hook_event_name": event, "session_id": "canary-session", "cwd": canaryCwd}
	}
	tool := func(name string, in, resp map[string]any) map[string]any {
		m := base("PostToolUse")
		m["tool_name"], m["tool_use_id"], m["tool_input"], m["tool_response"] = name, "canary-tool", in, resp
		return m
	}
	return []Carrier{
		{"handback", "SubagentHandback.message", func(v string) []byte {
			return mustJSON(tool("SubagentHandback", map[string]any{"message": v}, nil))
		}},
		{"handback", "SubagentStop.last_assistant_message", func(v string) []byte {
			m := base("SubagentStop")
			m["agent_id"], m["agent_type"], m["last_assistant_message"] = "canary-agent", "backend-dev", v
			return mustJSON(m)
		}},
		{"subject", "git commit subject", func(v string) []byte {
			return mustJSON(tool("Bash", map[string]any{"command": "git commit -qm x"},
				map[string]any{"stdout": "[item/DEMO-14 b7121f7] " + v + "\n 1 file changed"}))
		}},
		{"desc", "Agent.description", func(v string) []byte {
			return mustJSON(tool("Agent", map[string]any{"subagent_type": "backend-dev", "description": v}, nil))
		}},
		{"subagent", "Agent.subagent_type", func(v string) []byte {
			return mustJSON(tool("Agent", map[string]any{"subagent_type": v, "description": "x"}, nil))
		}},
		{"cmd_head", "Bash.command", func(v string) []byte {
			m := tool("Bash", map[string]any{"command": v + " --version"}, nil)
			m["hook_event_name"] = "PreToolUse"
			return mustJSON(m)
		}},
		{"target", "Read.file_path", func(v string) []byte {
			return mustJSON(tool("Read", map[string]any{"file_path": canaryCwd + "/" + v}, nil))
		}},
		{"cwd", "cwd", func(v string) []byte {
			m := base("Stop")
			m["cwd"] = canaryCwd + "/" + v
			return mustJSON(m)
		}},
		{"error_kind", "StopFailure.error", func(v string) []byte {
			m := base("StopFailure")
			m["error"] = v
			return mustJSON(m)
		}},
	}
}

// Leaked reports whether needle is in the spool bytes b, raw or as JSON
// escapes it. Its first 32 bytes are enough: a stored field may be cut.
func Leaked(b []byte, needle string) bool {
	if len(needle) > 32 {
		needle = needle[:32]
	}
	esc, _ := json.Marshal(needle)
	return bytes.Contains(b, []byte(needle)) || bytes.Contains(b, esc[1:len(esc)-1])
}

func mustJSON(m map[string]any) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}
