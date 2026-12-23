package parity

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
)

// One API call is logged once per content block; only its first line counts.
const transcript = `{"type":"assistant","requestId":"req_1","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"assistant","requestId":"req_1","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":7,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"assistant","requestId":"req_2","message":{"usage":{"input_tokens":1,"output_tokens":1}}}
{"type":"assistant","requestId":"req_2","message":{"usage":{"input_tokens":1,"output_tokens":1}}}
{"type":"assistant","uuid":"u-3","message":{"usage":{"input_tokens":2}}}
{"type":"assistant","uuid":"u-3","message":{"usage":{"input_tokens":2}}}
{"type":"user","message":{"content":"no usage"}}
broken
`

func want(n int64) Totals {
	return Totals{Input: 13 * n, Output: 6 * n, CacheRead: 100 * n, CacheCreation: 20 * n, Calls: 3 * int(n)}
}

func TestTallyDedupes(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "-Users-alice-code-demo-app", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Tally(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != want(1) {
		t.Errorf("tally %+v, want %+v", got, want(1))
	}
	sub := filepath.Join(filepath.Dir(p), "s-1", "subagents", "agent-a1.jsonl")
	if err := os.MkdirAll(filepath.Dir(sub), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	// The same main transcript under a second project dir: one agent row.
	cp := filepath.Join(root, "-Users-alice-code-demo-app-wt", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(cp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cp, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	sess, err := TallySession(root, "s-1")
	agents := sess.Agents
	if err != nil || len(agents) != 2 || agents[0].ID != "s-1" || agents[0].Kind != "main" || agents[1].ID != "a1" {
		t.Fatalf("session %+v %v", agents, err)
	}
	if agents[0].Totals.Calls != 6 || agents[1].Totals != want(1) {
		t.Errorf("per-file rows %+v", agents)
	}
	if sess.Total != want(1) {
		t.Errorf("session total %+v: calls shared by three files count once", sess.Total)
	}
	if _, err := TallySession(root, "nope"); err == nil {
		t.Error("an unknown session must fail")
	}
}

func TestCompare(t *testing.T) {
	k := Totals{Input: 1000, Output: 1000, CacheRead: 1000, CacheCreation: 1000}
	agents := Session{Agents: []Agent{{ID: "s-1", Kind: "main", Totals: k}, {ID: "a1", Kind: "subagent", Totals: k}}}
	agents.Total.add(k)
	agents.Total.add(k)
	run := func(id string, n int64) api.AgentRun {
		return api.AgentRun{ID: id, Tokens: api.Tokens{Input: n, Output: n, CacheRead: n, CacheWrite: n}}
	}
	if r := Compare(agents, []api.AgentRun{run("s-1", 1000), run("a1", 1019)}); !r.OK() || r.Missing != 0 {
		t.Errorf("0.95%% is within tolerance: %+v", r)
	}
	r := Compare(agents, []api.AgentRun{run("s-1", 1000)})
	if r.OK() || r.Missing != 1 {
		t.Errorf("a missing run is a 50%% gap: %+v", r)
	}
	var out bytes.Buffer
	if err := r.Write(&out); err != nil || !strings.Contains(out.String(), "parity MISMATCH") || !strings.Contains(out.String(), "subagent (no run)") {
		t.Errorf("report:\n%s", out.String())
	}
	if r := Compare(agents, []api.AgentRun{run("s-1", 1000), run("a1", 1000), run("x9", 50)}); r.OK() || r.Extra != 1 {
		t.Errorf("a run without a transcript counts: %+v", r)
	}
	// Per-agent rows are not gated: only the session totals are.
	if r := Compare(agents, []api.AgentRun{run("s-1", 1500), run("a1", 500)}); !r.OK() {
		t.Errorf("misattribution within the session total passes: %+v", r)
	}
	if RelDiff(0, 0) != 0 || RelDiff(0, 1) != 1 || RelDiff(200, 198) != 0.01 {
		t.Error("RelDiff")
	}
}
