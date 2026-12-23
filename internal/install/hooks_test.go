package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// newHooks is a scratch user whose settings.json says text; "-" is no file.
func newHooks(t *testing.T, text string) Hooks {
	t.Helper()
	user := filepath.Join(t.TempDir(), "Alice Doe")
	h := Hooks{Path: filepath.Join(user, ".claude", "settings.json"), Bin: filepath.Join(user, ".local", "bin", "ultron"), UserHome: user,
		Home: filepath.Join(user, ".config", "ultron"), Now: func() time.Time { return time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) }}
	t.Setenv("HOME", user)
	if err := os.MkdirAll(filepath.Dir(h.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if text != "-" {
		h.put(t, text)
	}
	return h
}

func (h Hooks) put(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(h.Path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h Hooks) text(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(h.Path)
	if os.IsNotExist(err) {
		return "-"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// files are the names beside settings.json.
func (h Hooks) files(t *testing.T) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Dir(h.Path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func (h Hooks) must(t *testing.T, plan func() (*Edit, error)) *Edit {
	t.Helper()
	e, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Events) > 0 {
		if err := e.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

const call = `{"type": "command", "command": "\"$HOME/.local/bin/ultron\" hook", "timeout": 5}`

var ownerFiles = map[string]string{
	"none":          "-",
	"empty object":  "{}",
	"empty hooks":   "{\n  \"hooks\": {}\n}\n",
	"empty event":   "{\n  \"hooks\": {\n    \"Stop\": [],\n    \"PreToolUse\": [ ]\n  }\n}",
	"compact":       `{"z":1,"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"guard.sh"}]}]},"a":2}`,
	"tabs, no hook": "{\n\t\"model\": \"opus\",\n\t\"permissions\": {\"allow\": [\"Bash(ls:*)\"]}\n}\n",
	"crlf":          "{\r\n    \"zeta\": 1.0,\r\n    \"hooks\": {\r\n        \"Stop\": [{\"hooks\": []}]\r\n    }\r\n}\r\n",
	"odd":           "\n {  \"b\" : 1e3 , \"b2\":\"\\u00e9 <&> \\\"hooks\\\"\",\n\n   \"hooks\" :{ \"PreToolUse\": [ {\"unknown\": [1,\n2], \"hooks\":[ {\"command\": \"/opt/other hook\", \"type\":\"command\"} ] } ],\n  \"Later\": {\"x\": null} }, \"a\": 12345678901234567890 }  ",
}

// What is not Ultron's keeps every byte, its order too, and Unwire leaves the
// file as it was.
func TestHooksWireAndUnwire(t *testing.T) {
	for name, text := range ownerFiles {
		t.Run(name, func(t *testing.T) {
			h := newHooks(t, text)
			before := h.files(t)
			e := h.must(t, h.Wire)
			if !slices.Equal(e.Events, HookEvents) {
				t.Fatalf("entries for %q", e.Events)
			}
			wired := h.text(t)
			var s struct {
				Hooks map[string]json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(wired), &s); err != nil {
				t.Fatalf("%v\n%s", err, wired)
			}
			var want any
			_ = json.Unmarshal([]byte(`{"hooks":[`+call+`]}`), &want)
			for _, ev := range HookEvents {
				var groups []any
				if err := json.Unmarshal(s.Hooks[ev], &groups); err != nil || len(groups) == 0 {
					t.Fatalf("%s: %v\n%s", ev, err, wired)
				}
				if last := groups[len(groups)-1]; !reflect.DeepEqual(last, want) {
					t.Fatalf("%s ends with %v", ev, last)
				}
			}
			at := 0
			for i := 0; text != "-" && i < len(text); i++ { // each old byte is there, in its order
				j := strings.IndexByte(wired[at:], text[i])
				if j < 0 {
					t.Fatalf("byte %d of the old file is gone:\n%s", i, wired)
				}
				at += j + 1
			}
			if strings.Contains(text, "\r\n") && strings.Count(wired, "\n") != strings.Count(wired, "\r\n") {
				t.Fatal("mixed line ends")
			}
			if text == "-" {
				if e.Copy != "" || !strings.HasPrefix(wired, "{\n  \"hooks\": {\n    \"SessionStart\": [\n      {\n        \"hooks\": [\n") {
					t.Fatalf("copy %q of no file, or\n%s", e.Copy, wired)
				}
			} else if b, err := os.ReadFile(e.Copy); err != nil || string(b) != text {
				t.Fatalf("the copy says %q, %v", b, err)
			}
			if again := h.must(t, h.Wire); len(again.Events) > 0 || h.text(t) != wired {
				t.Fatalf("a second run adds %q", again.Events)
			}
			if out := h.must(t, h.Unwire); len(out.Events) != len(HookEvents) || h.text(t) != text {
				t.Fatalf("took %q, left\n%q\nwant\n%q", out.Events, h.text(t), text)
			}
			if again := h.must(t, h.Unwire); len(again.Events) > 0 {
				t.Fatalf("a second run takes %q", again.Events)
			}
			for _, f := range h.files(t) {
				if !slices.Contains(before, f) && !strings.HasPrefix(f, "settings.json.ultron-20261223-") {
					t.Fatalf("%s was left", f)
				}
			}
		})
	}
}

// The owner's edits around the entries stay; only the calls go.
func TestHooksUnwireAfterEdits(t *testing.T) {
	for name, c := range map[string]struct{ have, want string }{
		"with a neighbour in the group": {`{"hooks": {"Stop": [{"hooks": [` + call + `, {"type":"command","command":"say done"}], "matcher": ""}]}}`,
			`{"hooks": {"Stop": [{"hooks": [{"type":"command","command":"say done"}], "matcher": ""}]}}`},
		"between two groups": {`{"hooks": {"Stop": [{"hooks": [{"command":"a"}]} , {"matcher":"x","hooks": [` + call + `]}, {"hooks": []}]}}`,
			`{"hooks": {"Stop": [{"hooks": [{"command":"a"}]}, {"hooks": []}]}}`},
		"another timeout, twice, an event of his": {"{\n  \"a\": 1,\n  \"hooks\": {\n    \"Mine\": [{\"hooks\": [{\"command\": \"~/.local/bin/ultron hook\", \"type\": \"command\", \"timeout\": 60}, " + call + "]}],\n    \"Stop\": []\n  }\n}",
			"{\n  \"a\": 1,\n  \"hooks\": {\n    \"Stop\": []\n  }\n}"},
		"nothing else in hooks": {`{"a": 1, "hooks": {"Stop": [{"hooks": [` + call + `]}]}, "b": 2}`, `{"a": 1, "b": 2}`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHooks(t, c.have)
			h.must(t, h.Unwire)
			if got := h.text(t); got != c.want {
				t.Fatalf("left\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestHooksWhoseCall(t *testing.T) {
	h := newHooks(t, "-")
	second := h
	second.Bin, second.Home = h.Bin+"-demo", filepath.Join(h.UserHome, "demo home")
	for _, c := range []struct {
		h    Hooks
		cmd  string
		want string // own, edited or ""
	}{
		{h, `"$HOME/.local/bin/ultron" hook`, "own"}, {h, `${HOME}/.local/bin/ultron  hook `, "own"}, {h, `~/.local/bin/ultron hook`, "own"},
		{h, `"` + h.Bin + `" hook`, "own"}, {h, `ultron hook`, "own"}, {h, `'$HOME/.local/bin/ultron' hook`, "edited"},
		{h, `"$HOME/.local/bin/ultron" hook || true`, "edited"}, {h, `/opt/ultron hook`, "edited"}, {h, `ULTRON_HOME=/tmp/x "$HOME/.local/bin/ultron" hook`, "edited"},
		{h, `"$HOME/.local/bin/ultron" brief`, ""}, {h, `my-ultron hook`, ""}, {h, `echo ultron hooks`, ""}, {h, second.Command(), ""},
		{second, second.Command(), "own"}, {second, h.Command(), ""},
		{second, `"$HOME/.local/bin/ultron-demo" hook`, "edited"}, // it records into the default home
	} {
		got := ""
		if c.h.own(c.cmd) {
			got = "own"
		} else if c.h.mentions(c.cmd) {
			got = "edited"
		}
		if got != c.want {
			t.Errorf("%s of %s is %q, want %q", c.cmd, filepath.Base(c.h.Bin), got, c.want)
		}
	}
	if want := `ULTRON_HOME="$HOME/demo home" "$HOME/.local/bin/ultron-demo" hook`; second.Command() != want {
		t.Errorf("the second home's command is %s, want %s", second.Command(), want)
	}
}

// Two homes on one Mac: neither takes the other's entries.
func TestHooksOfASecondHome(t *testing.T) {
	h := newHooks(t, "{\n  \"a\": 1\n}\n")
	second := h
	second.Bin, second.Home = h.Bin+"-demo", filepath.Join(h.UserHome, "demo")
	h.must(t, h.Wire)
	first := h.text(t)
	if e := h.must(t, second.Wire); len(e.Events) != len(HookEvents) {
		t.Fatalf("the second one added %q", e.Events)
	}
	h.must(t, second.Unwire)
	if h.text(t) != first {
		t.Fatalf("the first one's entries changed:\n%s", h.text(t))
	}
	h.must(t, second.Wire)
	h.must(t, h.Unwire)
	if e, err := second.Wire(); err != nil || len(e.Events) > 0 || strings.Contains(h.text(t), `bin/ultron\"`) {
		t.Fatalf("the second one misses %v, %v", e, err)
	}
}

// An entry he changed is not doubled and not taken: both say its name.
func TestHooksEditedCall(t *testing.T) {
	h := newHooks(t, `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "ultron hook || true"}]}]}}`)
	want := []string{"Stop: ultron hook || true"}
	if e := h.must(t, h.Wire); !slices.Equal(e.Edited, want) || slices.Contains(e.Events, "Stop") || len(e.Events) != len(HookEvents)-1 {
		t.Fatalf("%+v", e)
	}
	if e := h.must(t, h.Unwire); !slices.Equal(e.Edited, want) || !strings.Contains(h.text(t), "ultron hook || true") {
		t.Fatalf("%+v", e)
	}
}

func TestHooksRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		text, says string
		spoil      func(t *testing.T, h Hooks)
	}{
		"comments":      {"{\n  // mine\n  \"a\": 1\n}", "comment", nil},
		"block comment": {"{\"a\": 1 /* mine */}", "comment", nil},
		"cut":           {`{"hooks": {`, "is not JSON", nil},
		"empty":         {"", "is not JSON", nil},
		"a list":        {`[]`, "not an object", nil},
		"odd hooks":     {`{"hooks": []}`, "hooks is not an object", nil},
		"odd event":     {`{"hooks": {"Stop": {}}}`, "hooks.Stop is not a list", nil},
		"twice":         {`{"hooks": {}, "hooks": {}}`, "twice", nil},
		"event twice":   {`{"hooks": {"Stop": [], "Stop": []}}`, "twice", nil},
		"a link": {"{}", "link", func(t *testing.T, h Hooks) {
			if err := os.Rename(h.Path, h.Path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(h.Path+".real", h.Path); err != nil {
				t.Fatal(err)
			}
		}},
		"a second name": {"{}", "link", func(t *testing.T, h Hooks) {
			if err := os.Link(h.Path, h.Path+".real"); err != nil {
				t.Fatal(err)
			}
		}},
		"read-only": {"{}", "read-only", func(t *testing.T, h Hooks) {
			if err := os.Chmod(h.Path, 0o400); err != nil {
				t.Fatal(err)
			}
		}},
		"read-only folder": {"{}", "cannot be written", func(t *testing.T, h Hooks) {
			if err := os.Chmod(filepath.Dir(h.Path), 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(h.Path), 0o700) })
		}},
		"another user's": {"{}", "another user", func(t *testing.T, _ Hooks) {
			real := myUID
			myUID = func() int { return real() + 1 }
			t.Cleanup(func() { myUID = real })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHooks(t, c.text)
			if c.spoil != nil {
				c.spoil(t, h)
			}
			files := h.files(t)
			if _, err := h.Wire(); err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), h.Path) {
				t.Fatalf("got %v, want %q", err, c.says)
			}
			if h.text(t) != c.text || !slices.Equal(h.files(t), files) {
				t.Fatalf("something was written: %q", h.files(t))
			}
		})
	}
}

// What needs no change is not refused: his dotfiles may hold a link.
func TestHooksWiredBehindALink(t *testing.T) {
	h := newHooks(t, "-")
	h.must(t, h.Wire)
	real := filepath.Join(h.UserHome, "real.json")
	if err := os.Rename(h.Path, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, h.Path); err != nil {
		t.Fatal(err)
	}
	if e, err := h.Wire(); err != nil || len(e.Events) > 0 {
		t.Fatalf("%+v, %v", e, err)
	}
	if _, err := h.Unwire(); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("unwire through a link: %v", err)
	}
}

// A build takes minutes: what he or Claude Code wrote meanwhile stays.
func TestHooksChangedAfterThePlan(t *testing.T) {
	h := newHooks(t, `{"a": 1}`)
	e, err := h.Wire()
	if err != nil {
		t.Fatal(err)
	}
	h.put(t, `{"a": 2}`)
	if err := e.Apply(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(e.Copy); string(b) != `{"a": 2}` || !strings.HasPrefix(h.text(t), `{"a": 2,`) {
		t.Fatalf("copy %s, now %s", b, h.text(t))
	}
	h.must(t, h.Unwire)
	if e, err = h.Wire(); err != nil {
		t.Fatal(err)
	}
	h.put(t, `{"hooks": {"Stop": [{"hooks": [`+call+`]}]}}`)
	if err := e.Apply(); err == nil || !strings.Contains(err.Error(), "changed after the plan") {
		t.Fatalf("other entries than the plan's: %v", err)
	}
}

func FuzzHooksRoundTrip(f *testing.F) {
	for _, text := range ownerFiles {
		f.Add(text)
	}
	h := Hooks{Bin: "/Users/alice/.local/bin/ultron", UserHome: "/Users/alice", Home: "/Users/alice/.config/ultron"}
	f.Setenv("HOME", h.UserHome)
	f.Fuzz(func(t *testing.T, text string) {
		var was, now map[string]any
		wired, events, _, err := h.wire([]byte(text))
		if err != nil || len(events) != len(HookEvents) || json.Unmarshal([]byte(text), &was) != nil {
			return
		}
		if err := json.Unmarshal(wired, &now); err != nil {
			t.Fatalf("%v\n%s", err, wired)
		}
		if _, again, _, err := h.wire(wired); err != nil || len(again) > 0 {
			t.Fatalf("a second run adds %q, %v", again, err)
		}
		left, _, _, err := h.unwire(wired)
		if err != nil {
			t.Fatal(err)
		}
		now = nil
		if err := json.Unmarshal(left, &now); err != nil {
			t.Fatal(err)
		}
		// unwire also takes an empty container of his; Unwire then has the copy.
		for _, m := range []map[string]any{was, now} {
			if hooks, ok := m["hooks"].(map[string]any); ok {
				for _, e := range HookEvents {
					if l, ok := hooks[e].([]any); ok && len(l) == 0 {
						delete(hooks, e)
					}
				}
				if len(hooks) == 0 {
					delete(m, "hooks")
				}
			}
		}
		if !reflect.DeepEqual(was, now) {
			t.Fatalf("%q\nbecame\n%q", text, left)
		}
	})
}
