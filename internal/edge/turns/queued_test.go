package turns

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// queue is a message that arrives while the agent works.
func (f *fixture) queue(prompt any, mode, kind string, extra map[string]any) string {
	at := map[string]any{"type": "queued_command", "prompt": prompt, "commandMode": mode, "source_uuid": "u-1"}
	if kind != "" {
		at["origin"] = map[string]any{"kind": kind}
	}
	m := map[string]any{"attachment": at, "message": nil, "timestamp": f.now.Format(time.RFC3339Nano)}
	maps.Copy(m, extra)
	return f.line("attachment", "demo-app", nil, m)
}

// said is what is stored of role, sorted: the rows are a map.
func (f *fixture) said(role string) (s []string) {
	for _, r := range f.brain.rows {
		if r.Role == role {
			s = append(s, r.Text)
		}
	}
	slices.Sort(s)
	return s
}

func TestAPromptTypedWhileTheAgentWorksIsAHumanTurn(t *testing.T) {
	f := newFixture(t)
	line := func(typ string, c any) string {
		return f.line(typ, "demo-app", c, map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)})
	}
	f.put("s-1.jsonl", line("user", "go")+line("assistant", tool("ls"))+f.queue("stop at the first red test", "prompt", "human", nil))
	f.run()
	f.put("s-1.jsonl", f.queue([]map[string]any{{"type": "text", "text": "and look at the log"}, {"type": "image"}}, "prompt", "human", nil)+
		line("assistant", text("It is the parser."))+line("user", "thanks"))
	f.run()
	want := []string{"human/typed/active/demo-app: go", "human/typed/active/demo-app: stop at the first red test",
		"human/typed/active/demo-app: and look at the log", "final/agent/active/demo-app: It is the parser.", "human/typed/active/demo-app: thanks"}
	got := f.brain.texts()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q", w)
		}
	}
	if len(f.brain.rows) != len(want) {
		t.Fatalf("rows:\n%s", got)
	}
	for _, r := range f.brain.rows {
		if r.Run != "s-1" || r.Session != "s-1" {
			t.Errorf("run %q, session %q", r.Run, r.Session)
		}
	}
}

func TestWhatNoPersonQueuedIsCountedAndDropped(t *testing.T) {
	f := newFixture(t) // one line is older than the rest: no silence
	lines := []string{
		f.queue("NEVER a hand-back", "prompt", "peer", nil),
		f.queue("NEVER a notice", "task-notification", "", nil),
		f.queue("NEVER a notice", "task-notification", "human", nil),
		f.queue("NEVER a notice", "prompt", "task-notification", nil),
		f.queue("NEVER no origin", "prompt", "", nil),
		f.queue("NEVER a new kind", "prompt", "robot", nil),
		f.queue("NEVER a name that is text", "prompt", "NEVER Said This", nil),
		f.queue("NEVER a shell line", "bash", "human", nil),
		f.queue("NEVER to an agent", "prompt", "human", map[string]any{"agentId": "a1"}),
		f.queue("NEVER a shape", "prompt", "human", map[string]any{"attachment": map[string]any{"type": "queued_command", "origin": "NEVER"}}),
		f.line("attachment", "demo-app", nil, map[string]any{"timestamp": "2026-12-01T10:00:00Z", "attachment": map[string]any{"type": "file", "prompt": "NEVER a file", "origin": map[string]any{"kind": "human"}}}),
	}
	f.put("s-1.jsonl", f.line("assistant", "demo-app", text("an answer still open"), map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)}))
	for _, l := range lines { // each pass reads the lines behind the open answer again
		f.put("s-1.jsonl", l)
	}
	drops := map[string]int{}
	for range 3 {
		st := f.run()
		for k, n := range st.Dropped {
			drops[k] += n
		}
		if st.Queued != nil || st.Lines != nil {
			t.Fatalf("a live pass keeps the dry run's counts: %+v", st)
		}
		f.put("s-1.jsonl", f.line("progress", "demo-app", nil, map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)}))
	}
	if want := map[string]int{"message": 1, "notice": 3, "queued": 6}; !maps.Equal(drops, want) || len(f.brain.rows) != 0 {
		t.Fatalf("dropped %v, want %v\n%s", drops, want, f.brain.texts())
	}
	f.pass.Dry, f.pass.Dir = true, filepath.Join(t.TempDir(), "dry")
	st := f.run()
	want := map[string]TagCount{"peer": {Dropped: 1}, "task-notification": {Dropped: 3}, "none": {Dropped: 2}, "robot": {Dropped: 1},
		"other": {Dropped: 1}, "human-not-a-prompt": {Dropped: 1}, "human-to-an-agent": {Dropped: 1}}
	if !maps.Equal(st.Queued, want) {
		t.Errorf("queued = %+v\nwant     %+v", st.Queued, want)
	}
	if want := map[string]int{"assistant": 1, "attachment": 11, "progress": 3}; !maps.Equal(st.Lines, want) {
		t.Errorf("lines = %v, want %v", st.Lines, want)
	}
	// The notice did not end the exchange, and the answer is stored once idle.
	f.pass.Dry, f.pass.Dir = false, f.t.TempDir()
	f.now = f.now.Add(time.Hour)
	f.run()
	if got := f.said(domain.TurnFinal); len(got) != 1 || len(f.brain.rows) != 1 {
		t.Fatalf("rows:\n%s", f.brain.texts())
	}
}

// A user line names its sender the same way. Older lines name none.
func TestAUserLineOfAnotherOriginIsNotTyped(t *testing.T) {
	f := newFixture(t)
	from := func(s string, origin any) string {
		return f.line("user", "demo-app", s, map[string]any{"origin": origin})
	}
	kind := func(k string) map[string]any { return map[string]any{"kind": k} }
	f.write("s-1.jsonl",
		from("KEPT by a person", kind("human")),
		f.line("user", "demo-app", "KEPT with no origin", nil),
		from("KEPT with a null origin", nil),
		f.line("assistant", "demo-app", text("The answer before a peer wrote."), nil),
		from("NEVER a peer", kind("peer")),
		from("NEVER a coordinator", kind("coordinator")),
		from("NEVER a notice", kind("task-notification")),
		from("NEVER a name that is text", kind("NEVER Said This")),
		from("NEVER a kind that is empty", kind("")),
		from("NEVER a shape", "human"),
		f.line("user", "demo-app", []map[string]any{{"type": "tool_result", "content": "NEVER"}}, map[string]any{"origin": kind("peer")}))
	st := f.run()
	if got := f.brain.texts(); strings.Contains(got, "NEVER") || len(f.said(domain.TurnHuman)) != 3 || len(f.said(domain.TurnFinal)) != 1 {
		t.Errorf("rows:\n%s", got)
	}
	if want := map[string]int{"message": 1, "notice": 1, "origin": 4}; !maps.Equal(st.Dropped, want) || st.Users != nil {
		t.Errorf("dropped %v, want %v; users %v", st.Dropped, want, st.Users)
	}
	f.pass.Dry, f.pass.Dir = true, filepath.Join(t.TempDir(), "dry")
	want := map[string]TagCount{"human": {Kept: 1}, "none": {Kept: 2}, "peer": {Dropped: 1}, "coordinator": {Dropped: 1},
		"task-notification": {Dropped: 1}, "other": {Dropped: 3}}
	if st := f.run(); !maps.Equal(st.Users, want) {
		t.Errorf("users = %+v\nwant    %+v", st.Users, want)
	}
}

// An origin nobody can read does not hide where the line was said.
func TestAnOddOriginStillNamesADeniedFolder(t *testing.T) {
	f := newFixture(t)
	f.write("s-1.jsonl",
		f.line("system", "lab", nil, map[string]any{"origin": "odd"}),
		f.line("user", "demo-app", "AFTER-TEXT", nil))
	if st := f.run(); len(f.brain.rows) != 0 || st.Dropped["denied"] != 1 {
		t.Fatalf("rows %d, stats %+v", len(f.brain.rows), st)
	}
}

// The transcript may hold a queued prompt as a user line too, before or after
// it, in the same read or a later one: one turn.
func TestAPromptInBothFormsIsStoredOnce(t *testing.T) {
	for name, windows := range map[string]bool{"one read": false, "many reads": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			user := func(s string) string {
				return f.line("user", "demo-app", s, map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)})
			}
			put := func(l string) {
				f.put("s-1.jsonl", l)
				f.now = f.now.Add(10 * time.Minute)
				if windows {
					f.run()
				}
			}
			put(f.queue("queued first", "prompt", "human", nil))
			put(f.queue("between", "prompt", "human", nil))
			put(user("queued first <system-reminder>NOTE</system-reminder>"))
			put(user("line first"))
			put(f.queue("line first", "prompt", "human", nil))
			put(user("go on")) // said twice, in the same form: two turns
			put(user("go on"))
			put(f.queue("go on", "prompt", "human", nil)) // a copy of one of them
			put(user("yes"))                              // no copy at all: two turns
			put(user("yes"))
			put(user("again"))
			put(f.queue("again", "prompt", "human", nil)) // the copy
			put(f.queue("again", "prompt", "human", nil)) // a message of its own
			put(user("next day"))
			f.now = f.now.Add(20 * time.Hour)
			put(f.queue("next day", "prompt", "human", nil))
			f.run()
			got := map[string]int{}
			for _, s := range f.said(domain.TurnHuman) {
				got[s]++
			}
			want := map[string]int{"queued first": 1, "between": 1, "line first": 1, "go on": 2, "yes": 2, "again": 2, "next day": 2}
			if !maps.Equal(got, want) {
				t.Fatalf("stored %v\nwant   %v", got, want)
			}
			f.brain.fail = true // a copy that was not sent is not a first copy
			f.put("s-1.jsonl", user("while down"))
			if _, err := f.pass.Run(t.Context()); err == nil {
				t.Fatal("the send did not fail")
			}
			f.brain.fail = false
			f.put("s-1.jsonl", f.queue("while down", "prompt", "human", nil))
			if f.run(); len(f.brain.rows) != 12 {
				t.Fatalf("after an outage:\n%s", f.brain.texts())
			}
		})
	}
}
