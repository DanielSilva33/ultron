package backfill

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
)

func TestEndHook(t *testing.T) {
	for name, c := range map[string]struct {
		r    Run
		want string
	}{
		"main":             {Run{Session: "s"}, "SessionEnd"},
		"finished":         {Run{Session: "s", Agent: "a", Meta: &Meta{AgentType: "code-reviewer", Finished: true}}, "SubagentStop"},
		"unfinished":       {Run{Session: "s", Agent: "a", Meta: &Meta{AgentType: "code-reviewer"}}, domain.BackfillEndHook},
		"no meta":          {Run{Session: "s", Agent: "a"}, domain.BackfillEndHook},
		"finished untyped": {Run{Session: "s", Agent: "a", Meta: &Meta{Finished: true}}, domain.BackfillEndHook},
	} {
		if got := EndHook(c.r); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestEventsCapturedRunGetsStartOnly(t *testing.T) {
	s := Span{First: time.Unix(100, 0), Last: time.Unix(200, 0), Cwd: "/Users/alice/code/demo-app", Model: "claude-x"}
	r := Run{Session: "s", Agent: "a", Meta: &Meta{AgentType: "code-reviewer", Model: "claude-meta", Finished: true}}
	evs := Events(r, s, false)
	if len(evs) != 2 || evs[0].hook != "SubagentStart" || !evs[0].ts.Equal(s.First) || evs[1].hook != "SubagentStop" || !evs[1].ts.Equal(s.Last) {
		t.Fatalf("events %+v", evs)
	}
	if string(evs[0].p["model"]) != `"claude-x"` || string(evs[0].p["agent_type"]) != `"code-reviewer"` {
		t.Errorf("the transcript model wins over the meta's: %s", evs[0].p)
	}
	if evs := Events(r, s, true); len(evs) != 1 || evs[0].hook != "SubagentStart" {
		t.Errorf("captured: %+v", evs)
	}
	if evs := Events(Run{Session: "s"}, s, false); evs[0].hook != "SessionStart" || evs[1].hook != "SessionEnd" ||
		string(evs[0].p["model"]) != `"claude-x"` {
		t.Errorf("main: %+v", evs)
	}
}

func TestEventsMetaModelIsAFallbackForFullIDsOnly(t *testing.T) {
	s := Span{First: time.Unix(100, 0), Last: time.Unix(200, 0), Cwd: "/Users/alice/code/demo-app"}
	for meta, want := range map[string]string{"claude-meta-x": `"claude-meta-x"`, "inherit": "", "sonnet": "", "": ""} {
		evs := Events(Run{Session: "s", Agent: "a", Meta: &Meta{AgentType: "code-reviewer", Model: meta}}, s, false)
		if got := string(evs[0].p["model"]); got != want {
			t.Errorf("meta %q: model %s, want %s", meta, got, want)
		}
	}
}

// The end events are what a replay of an uncaptured run re-sends.
func TestEndEventIDsAreStable(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "demo-app")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	o := edge.Options{Roots: edge.ExpandRoots([]string{root}), Policy: domain.Policy{Default: domain.TierStandard}, Host: "mac-1"}
	s := Span{First: time.Unix(100, 0), Last: time.Unix(200, 0), Cwd: cwd, Model: "claude-x"}
	ids := func(r Run) []string {
		var out []string
		for _, e := range Events(r, s, false) {
			b, ok, err := edge.Synthesize(e.p, cwd, e.ts, e.hook, o)
			var v struct{ ID string }
			if err != nil || !ok || json.Unmarshal(b, &v) != nil || v.ID == "" {
				t.Fatalf("%s: %s %v %v", e.hook, b, ok, err)
			}
			out = append(out, v.ID)
		}
		return out
	}
	for _, r := range []Run{{Session: "s"}, {Session: "s", Agent: "a"}, {Session: "s", Agent: "b", Meta: &Meta{AgentType: "code-reviewer", Finished: true}}} {
		a, b := ids(r), ids(r)
		if len(a) != 2 || a[1] != b[1] || a[0] != b[0] || a[0] == a[1] {
			t.Errorf("%+v: ids %v then %v", r, a, b)
		}
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadSpanAndFind(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "-Users-alice-code-demo-app")
	write(t, filepath.Join(dir, "s-1.jsonl"), `{"type":"mode","sessionId":"s-1"}
{"type":"user","timestamp":"2026-12-01T10:00:05Z","cwd":"/Users/alice/code/demo-app"}
not json
{"type":"assistant","timestamp":"2026-12-01T10:00:01Z","cwd":"/Users/alice/code/demo-app","message":{"model":"<synthetic>","usage":{}}}
{"type":"assistant","timestamp":"2026-12-01T10:00:09Z","cwd":"/Users/alice/code/secret-lab","message":{"model":"claude-x","usage":{"input_tokens":1}}}
{"type":"last-prompt"}
`)
	write(t, filepath.Join(dir, "s-1", "subagents", "agent-b2.jsonl"), "{}\n")
	write(t, filepath.Join(dir, "s-1", "subagents", "agent-a1.jsonl"), "{}\n")
	write(t, filepath.Join(dir, "s-1", "subagents", "agent-a1.meta.json"), `{"agentType":"code-reviewer","description":"free text","finished":true}`)
	write(t, filepath.Join(dir, "s-0.jsonl"), "{}\n")
	tier := func(cwd string) domain.Tier {
		if filepath.Base(cwd) == "secret-lab" {
			return domain.TierOff
		}
		return domain.TierStandard
	}
	s, err := ReadSpan(filepath.Join(dir, "s-1.jsonl"), tier)
	if err != nil {
		t.Fatal(err)
	}
	if !s.First.Equal(time.Date(2026, 12, 1, 10, 0, 1, 0, time.UTC)) || !s.Last.Equal(time.Date(2026, 12, 1, 10, 0, 9, 0, time.UTC)) ||
		s.Cwd != "/Users/alice/code/demo-app" || s.Model != "claude-x" || !s.Off {
		t.Errorf("span %+v", s)
	}
	runs, err := Find(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range runs {
		got = append(got, r.Session+"/"+r.Agent)
	}
	if want := "[s-0/ s-1/a1 s-1/b2 s-1/]"; ft(got) != want {
		t.Errorf("order %v, want %s", got, want)
	}
	if m := runs[1].Meta; m == nil || !m.Finished || m.AgentType != "code-reviewer" || runs[2].Meta != nil {
		t.Errorf("meta %+v %+v", runs[1].Meta, runs[2].Meta)
	}
	if only, _ := Find(root, []string{"s-0"}); len(only) != 1 {
		t.Errorf("filter %+v", only)
	}
}

// A subagent's file opens with lines copied from its session, under their old
// times. Its start is its own prompt, not the copy; a main run has no copy.
func TestSubagentStartSkipsInheritedLines(t *testing.T) {
	const cwd = `"cwd":"/Users/alice/code/demo-app"`
	line := func(kind, ts, extra string) string {
		return `{"type":"` + kind + `","timestamp":"2026-12-22T` + ts + `Z",` + cwd + extra + "}\n"
	}
	copied := line("user", "03:32:33.891", `,"isMeta":true`) + line("attachment", "03:40:00", "")
	call := `,"message":{"model":"claude-x","usage":{"input_tokens":1}}`
	for name, c := range map[string]struct {
		agent, body, want string
	}{
		"copied context":  {"a", copied + line("user", "07:00:00", "") + line("assistant", "07:00:09", call) + line("user", "07:01:00", ""), "07:00:00"},
		"own lines only":  {"a", line("user", "07:00:00", "") + line("assistant", "07:00:09", call), "07:00:00"},
		"prompt first":    {"a", line("user", "07:00:00", "") + copied + line("assistant", "07:00:09", call), "07:00:00"},
		"never answered":  {"a", copied + line("user", "07:00:00", ""), "07:00:00"},
		"an error answer": {"a", copied + line("user", "07:00:00", "") + line("assistant", "07:00:09", `,"message":{"model":"<synthetic>"}`) + line("user", "07:02:00", ""), "07:00:00"},
		"answer first":    {"a", line("assistant", "07:00:09", call) + line("user", "07:01:00", ""), "07:00:09"},
		"main run":        {"", copied + line("user", "07:00:00", "") + line("assistant", "07:00:09", call), "03:32:33.891"},
	} {
		p := filepath.Join(t.TempDir(), "x.jsonl")
		write(t, p, c.body)
		s, err := ReadSpan(p, func(string) domain.Tier { return domain.TierStandard })
		if err != nil {
			t.Fatal(err)
		}
		want, _ := time.Parse(time.RFC3339Nano, "2026-12-22T"+c.want+"Z")
		if got := Events(Run{Session: "s", Agent: c.agent}, s, true)[0].ts; !got.Equal(want) {
			t.Errorf("%s: starts %s, want %s", name, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
	}
}

func ft(v []string) string {
	out := "["
	for i, s := range v {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out + "]"
}
