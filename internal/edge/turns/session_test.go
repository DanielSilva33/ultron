package turns

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// put appends to a transcript that is still being written.
func (f *fixture) put(name, s string) {
	f.t.Helper()
	p := filepath.Join(f.trans, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	fh, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(s); err != nil {
		f.t.Fatal(err)
	}
	f.now = f.now.Add(time.Millisecond)
	f.touch(p, f.now)
}

const agentPath = "s-1/subagents/agent-a1.jsonl"

func tool(cmd string) []map[string]any {
	return []map[string]any{{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": cmd}}}
}

func TestADeniedFolderEndsTheSessionForGood(t *testing.T) {
	a1 := map[string]any{"agentId": "a1"}
	for name, deny := range map[string]func(f *fixture){
		"a prompt":        func(f *fixture) { f.put("s-1.jsonl", f.line("user", "lab", "SECRET-WORK prompt", nil)) },
		"a tool line":     func(f *fixture) { f.put("s-1.jsonl", f.line("assistant", "acme-api", tool("ls"), nil)) },
		"a harness line":  func(f *fixture) { f.put("s-1.jsonl", f.line("progress", "quiet", nil, nil)) },
		"a nested folder": func(f *fixture) { f.put("s-1.jsonl", f.line("assistant", "demo-app/.worktrees/lab", tool("ls"), nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.put("s-1.jsonl", f.line("user", "demo-app", "said before", nil))
			f.put(agentPath, f.line("assistant", "demo-app", text("INTERIM"), a1))
			f.run()
			deny(f)
			f.run()
			f.put("s-1.jsonl", f.line("assistant", "demo-app", text("SECRET-WORK answer"), nil)+f.line("user", "demo-app", "SECRET-WORK follow up", nil))
			f.put(agentPath, f.line("assistant", "demo-app", text("SECRET-WORK report"), a1))
			f.run()
			f.now = f.now.Add(time.Hour)
			f.run()
			if got := f.brain.texts(); got != "human/typed/active/demo-app: said before" {
				t.Fatalf("stored:\n%s", got)
			}
		})
	}
}

// The daemon reads a session in many windows, a backfill in one: the same
// transcript must give the same rows, whatever the folders were.
func TestLiveAndBackfillGiveTheSameRows(t *testing.T) {
	stored, denied, split, late := 0, 0, 0, 0
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 7))
		f := newFixture(t)
		cwds := []string{"demo-app", "demo-app", "demo-app/sub", "demo-app/.worktrees/web", "demo-app"}
		bad := []string{"lab", "acme-api", "demo-app/.worktrees/lab/X", "../outside"}
		firstDenied := map[string]int{} // by file, the event number
		said := map[string]struct {
			n    int
			file string
		}{}
		tail := map[string]string{} // the rest of a line cut in half
		for n := range 6 + r.IntN(30) {
			name, extra := "s-1.jsonl", map[string]any(nil)
			if r.IntN(3) == 0 {
				name, extra = agentPath, map[string]any{"agentId": "a1"}
			}
			cwd := cwds[r.IntN(len(cwds))]
			if r.IntN(12) == 0 {
				cwd = bad[r.IntN(len(bad))]
				if _, ok := firstDenied[name]; !ok {
					firstDenied[name] = n
				}
			}
			body := fmt.Sprintf("event-%d.", n)
			if len(tail) == 0 && r.IntN(4) == 0 { // a tool that runs, a lid that is shut
				f.now = f.now.Add(time.Duration(30+r.IntN(600)) * time.Second)
				f.run()
				late++
			}
			extra = maps.Clone(extra)
			if extra == nil {
				extra = map[string]any{}
			}
			extra["timestamp"] = f.now.Format(time.RFC3339Nano)
			said[body] = struct {
				n    int
				file string
			}{n, name}
			var l string
			switch r.IntN(6) {
			case 0, 1:
				l = f.line("user", cwd, body, extra)
			case 2, 3:
				l = f.line("assistant", cwd, text(body), extra)
			case 4:
				extra["isMeta"] = true
				l = f.line("user", cwd, body, extra)
			default:
				l = f.line("assistant", cwd, tool(body), extra)
			}
			l = tail[name] + l
			delete(tail, name)
			if r.IntN(4) == 0 {
				cut := len(l) - 1 - r.IntN(40)
				l, tail[name] = l[:cut], l[cut:]
			}
			f.put(name, l)
			if r.IntN(3) == 0 {
				f.run()
			}
		}
		for name, l := range tail {
			f.put(name, l)
		}
		f.now = f.now.Add(time.Hour)
		f.run()

		back := &brain{rows: maps.Clone(f.brain.rows)}
		clear(back.rows)
		f.pass.Dir, f.pass.Client = filepath.Join(t.TempDir(), "backfill"), back
		f.run()
		live := f.brain.rows
		if !maps.Equal(live, back.rows) {
			t.Fatalf("seed %d: live %d rows, backfill %d:\n%s\n--\n%s", seed, len(live), len(back.rows), f.brain.texts(), back.texts())
		}
		for _, row := range back.rows {
			ev := said[strings.TrimSpace(row.Text)]
			main, mok := firstDenied["s-1.jsonl"]
			own, ook := firstDenied[ev.file]
			if mok && ev.n >= main || ook && ev.n >= own {
				t.Fatalf("seed %d: %q was said after a denied line (main %d, own %d)", seed, row.Text, main, own)
			}
			stored++
		}
		if len(firstDenied) > 0 {
			denied++
			if len(live) > 0 {
				split++
			}
		}
	}
	if stored < 200 || denied < 50 || split < 20 || late < 300 {
		t.Fatalf("stored %d, denied %d, split %d, idle jumps %d: the property was not exercised", stored, denied, split, late)
	}
}

// A remark on the way to a tool is no answer, however long the tool runs, and
// a harness's note in the middle of an exchange ends nothing.
func TestARemarkBeforeAToolIsNoFinalAnswer(t *testing.T) {
	f := newFixture(t)
	say := func(typ string, content any, extra map[string]any) {
		m := map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)}
		maps.Copy(m, extra)
		f.put("s-1.jsonl", f.line(typ, "demo-app", content, m))
	}
	say("user", "run the gate", nil)
	say("assistant", text("REMARK running it"), nil)
	say("assistant", tool("scripts/check.sh"), nil)
	f.run()
	f.now = f.now.Add(10 * time.Minute)
	f.run()
	say("assistant", text("REMARK it is done"), nil)
	f.run()
	say("user", "stop hook feedback", map[string]any{"isMeta": true})
	f.run()
	say("assistant", text("The gate is green."), nil)
	f.now = f.now.Add(10 * time.Minute)
	f.run()
	// The answer stood when the harness woke the session again.
	say("user", "a scheduled note", map[string]any{"isMeta": true})
	say("assistant", tool("ls"), nil)
	f.run()
	want := map[string]string{"run the gate": "human", "The gate is green.": "final"}
	check := func(name string, b *brain) {
		t.Helper()
		got := map[string]string{}
		for _, r := range b.rows {
			got[r.Text] = r.Role
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%s:\n%s", name, b.texts())
		}
	}
	check("live", f.brain)
	back := &brain{rows: map[string]domain.Turn{}}
	f.pass.Dir, f.pass.Client = t.TempDir(), back
	f.run()
	check("backfill", back)
}
