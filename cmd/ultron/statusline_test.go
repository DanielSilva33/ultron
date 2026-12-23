package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func statusInput(now time.Time) string {
	return fmt.Sprintf(`{"session_id":"s-1","cwd":"/Users/alice/code/demo-app","transcript_path":"/Users/alice/t.jsonl",
"model":{"id":"claude-opus-5-5","display_name":"Opus"},"cost":{"total_cost_usd":1.234},"context_window":{"used_percentage":8.4},
"rate_limits":{"five_hour":{"used_percentage":42,"resets_at":%d},"seven_day":{"used_percentage":81.5,"resets_at":%d}}}`,
		now.Add(130*time.Minute+30*time.Second).Unix(), now.Add(50*time.Hour+30*time.Second).Unix())
}

func statusHome(t *testing.T, limits string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("NO_COLOR", "1")
	putFile(t, config.ConfigPath(home), `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"`+limits+`}`, 0o600)
	return home
}

func TestStatuslineSaysAndKeeps(t *testing.T) {
	now := time.Now()
	home := statusHome(t, "")
	var out bytes.Buffer
	statusline(strings.NewReader(statusInput(now)), &out, now)
	if want := "Opus │ ctx 8% │ 5h ███░░░░░ 42% ↻2h10m │ 7d ███████░ 82% ↻2d2h │ $1.23\n"; out.String() != want {
		t.Errorf("\n got %q\nwant %q", out.String(), want)
	}
	b, err := os.ReadFile(filepath.Join(home, "limits.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"alice", "s-1", "t.jsonl"} {
		if strings.Contains(string(b), private) {
			t.Errorf("the file keeps %q: %s", private, b)
		}
	}
	if m := governorMeter(home); m == nil || len(m.Windows) != 2 || m.Windows[0].Utilization != 42 || m.Unused(m.Windows[0], now) != "" {
		t.Errorf("the governor reads %+v", m)
	}

	// The agents are the ones the edge agent saw, while its file is young.
	st := governor.State{Board: &governor.Board{Agents: []governor.Agent{{ID: "a"}, {ID: "b"}}}}
	for _, c := range []struct {
		age  time.Duration
		want bool
	}{{time.Minute, true}, {time.Hour, false}} {
		st.WrittenAt = now.Add(-c.age)
		if err := governor.Write(governor.StatePath(home), st); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		statusline(strings.NewReader(statusInput(now)), &out, now)
		if strings.HasSuffix(out.String(), " │ 2 agents\n") != c.want {
			t.Errorf("a state %s old: %q", c.age, out.String())
		}
	}
}

func TestStatuslineWritesWhereTheLimitsBlockSays(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	mine, theirs := filepath.Join(dir, "new", "mine.json"), filepath.Join(dir, "theirs.json")
	for name, c := range map[string]struct {
		block string
		kept  bool
	}{
		"its source": {fmt.Sprintf(`,"limits":{"sources":[{"path":%q,"shape":"pixel","meter":"anthropic-plan"},{"path":%q,"shape":"claude-statusline","meter":"openai-plan"},{"path":%q,"shape":"claude-statusline","meter":"anthropic-plan"}]}`,
			theirs, theirs, mine), true},
		"no source of its shape": {fmt.Sprintf(`,"limits":{"sources":[{"path":%q,"shape":"pixel","meter":"anthropic-plan"}]}`, theirs), false},
		"none wanted":            {`,"limits":{"sources":[]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(mine)
			home := statusHome(t, c.block)
			var out bytes.Buffer
			statusline(strings.NewReader(statusInput(now)), &out, now)
			if !strings.Contains(out.String(), "5h ███░░░░░ 42%") {
				t.Errorf("the line: %q", out.String())
			}
			if byDefault := filepath.Join(home, "limits.json"); config.Exists(mine) != c.kept || config.Exists(theirs) || config.Exists(byDefault) {
				t.Errorf("mine %v, theirs %v, the default %v", config.Exists(mine), config.Exists(theirs), config.Exists(byDefault))
			}
		})
	}
}

// One line, exit 0, nothing on stderr: Claude Code blanks the line otherwise.
func TestStatuslineNeverFailsLoud(t *testing.T) {
	home := statusHome(t, "")
	bin := buildUltron(t)
	run := func(in io.Reader, env ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "statusline")
		cmd.Env = append([]string{"NO_COLOR=1", "ULTRON_HOME=" + home}, env...)
		var out, errb bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &out, &errb
		if err := cmd.Run(); err != nil || errb.Len() > 0 {
			t.Errorf("%v, stderr %q", err, errb.String())
		}
		if s := out.String(); strings.Count(s, "\n") != 1 || !strings.HasSuffix(s, "\n") || len(s) < 3 {
			t.Errorf("not one line: %q", s)
		}
		return out.String()
	}
	for _, in := range []string{``, `not json`, `[]`, `null`, `{}`, `{"model":7}`, `{"rate_limits":{"five_hour":{"used_percentage":"x"}}}`,
		`{"model":{"display_name":"Opus\n\u001b[2Jred\u202e"},"context_window":{"used_percentage":null},"cost":null}`} {
		if s := run(strings.NewReader(in)); strings.ContainsAny(s, "\x1b\u202e") {
			t.Errorf("%q moves the terminal: %q", in, s)
		}
	}
	if config.Exists(filepath.Join(home, "limits.json")) {
		t.Error("a broken input wrote the meters")
	}
	// One field of an odd type does not hide the others.
	if s := run(strings.NewReader(`{"model":7,"cost":{"total_cost_usd":2}}`)); !strings.Contains(s, "$2.00") {
		t.Errorf("got %q", s)
	}
	good := statusInput(time.Now())
	// A home that is not there is not made, and a broken config keeps nothing.
	gone := filepath.Join(home, "gone")
	if s := run(strings.NewReader(good), "ULTRON_HOME="+gone); !strings.HasPrefix(s, "Opus") || config.Exists(gone) {
		t.Errorf("no home: %q, made %v", s, config.Exists(gone))
	}
	putFile(t, config.ConfigPath(home), `{`, 0o600)
	if s := run(strings.NewReader(good)); !strings.HasPrefix(s, "Opus") || config.Exists(filepath.Join(home, "limits.json")) {
		t.Errorf("a broken config: %q", s)
	}
	if s := run(strings.NewReader(good), "ULTRON_HOME=relative"); !strings.HasPrefix(s, "Opus") {
		t.Errorf("no home at all: %q", s)
	}
	// The writer may leave stdin open.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	if _, err := pw.WriteString(good); err != nil {
		t.Fatal(err)
	}
	if s := run(pr); !strings.HasPrefix(s, "Opus") {
		t.Errorf("stdin left open: %q", s)
	}
}

func TestDoctorSaysWhoFeedsTheLimits(t *testing.T) {
	now := time.Now()
	line := func(command string) func(*testing.T, *mac) {
		return func(t *testing.T, m *mac) {
			b, err := os.ReadFile(m.settings())
			if err != nil {
				t.Fatal(err)
			}
			putFile(t, m.settings(), `{"statusLine":{"type":"command","command":`+command+`},`+strings.TrimPrefix(string(b), "{"), 0o600)
		}
	}
	read := func(age time.Duration) func(*testing.T, *mac) {
		return func(t *testing.T, m *mac) {
			p := filepath.Join(m.home, "limits.json")
			putFile(t, p, fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":42,"resets_at":%d}}}`, now.Add(time.Hour).Unix()), 0o600)
			if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
	}
	block := func(s string) func(*testing.T, *mac) {
		return func(t *testing.T, m *mac) {
			u, err := config.LoadUser(m.home)
			if err != nil {
				t.Fatal(err)
			}
			u.Limits = []byte(s)
			if err := config.SaveUser(m.home, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	const ours = `"\"$HOME/.local/bin/ultron\" statusline"`
	for name, c := range map[string]struct {
		set  []func(*testing.T, *mac)
		want []string
	}{
		"no status line": {nil, []string{"warn  limits    no status line feeds the plan limits",
			`"statusLine": {"type": "command", "command": ` + ours + `}`, "/.claude/settings.json"}},
		"another one": {[]func(*testing.T, *mac){line(`"~/line.sh"`)},
			[]string{"warn  limits    the status line of Claude Code does not feed the plan limits"}},
		"ours, no answer yet": {[]func(*testing.T, *mac){line(ours)}, []string{"wait  limits    none read yet"}},
		"ours, read":          {[]func(*testing.T, *mac){line(`"ultron statusline"`), read(2 * time.Minute)}, []string{"ok    limits    the plan limits were read 2m ago"}},
		"another one that writes the file": {[]func(*testing.T, *mac){line(`"~/line.sh"`), read(2 * time.Minute)},
			[]string{"ok    limits    the plan limits were read 2m ago"}},
		"an old file nobody feeds": {[]func(*testing.T, *mac){read(72 * time.Hour)}, []string{"warn  limits    no status line feeds the plan limits, last read 3d ago"}},
		"not wanted":               {[]func(*testing.T, *mac){block(`{"sources":[]}`)}, nil},
		"a bad block": {[]func(*testing.T, *mac){block(`{"sources":[{"path":"rel","shape":"pixel","meter":"anthropic-plan"}]}`)},
			[]string{"warn  limits    limits.sources[0].path"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			for _, set := range c.set {
				set(t, m)
			}
			out, err := m.doctor(t)
			if err != nil {
				t.Errorf("a home without meters works: %v", err)
			}
			if len(c.want) == 0 && strings.Contains(out, " limits ") {
				t.Errorf("said\n%s", out)
			}
			says(t, out, c.want...)
		})
	}
}
