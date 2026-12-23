package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// The writer the edge agent runs reads the meter from the host's limit
// files, with no brain to ask.
func TestGovernorWriterReadsLocalSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	old, cur, other := filepath.Join(home, "old.json"), filepath.Join(home, "cur.json"), filepath.Join(home, "other.json")
	write := func(p, body string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(old, `{"rate_limits":{"five_hour":{"used_percentage":11,"resets_at":1797948000}}}`, time.Hour)
	write(cur, `{"rate_limits":{"five_hour":{"used_percentage":96.5,"resets_at":1797948000},"seven_day":{"used_percentage":40}}}`, time.Minute)
	write(other, `{"rate_limits":{"five_hour":{"used_percentage":77}}}`, time.Second)
	cfg := fmt.Sprintf(`{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","limits":{"sources":[`+
		`{"path":%q,"shape":"claude-statusline","meter":"anthropic-plan"},`+
		`{"path":%q,"shape":"claude-statusline","meter":"anthropic-plan"},`+
		`{"path":%q,"shape":"claude-statusline","meter":"anthropic-plan"},`+
		`{"path":%q,"shape":"claude-statusline","meter":"openai-plan"}]}}`, old, cur, filepath.Join(home, "absent.json"), other)
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	w := governorWriter(home, "http://127.0.0.1:1")
	if err := w.Pass(context.Background()); err == nil {
		t.Error("no agent token: the pass must say the board was left out")
	}
	st, fail := governor.Load(governor.StatePath(home), time.Now())
	if fail != "" {
		t.Fatalf("state: %s", fail)
	}
	if st.Board != nil {
		t.Errorf("board %+v, want none without a token", st.Board)
	}
	// The newest Anthropic reading wins; another plan's meter is not read.
	if st.Meter == nil || len(st.Meter.Windows) != 2 {
		t.Fatalf("meter %+v", st.Meter)
	}
	five, week := st.Meter.Windows[0], st.Meter.Windows[1]
	if five.Minutes != governor.FiveHours || five.Utilization != 96.5 || five.ResetsAt == nil || five.ResetsAt.Unix() != 1797948000 {
		t.Errorf("5h window %+v", five)
	}
	if week.Minutes != governor.SevenDays || week.Utilization != 40 || week.ResetsAt != nil {
		t.Errorf("7d window %+v", week)
	}
}

// A plain-http brain off this host never gets the agent token.
func TestGovernorBrainRefusesAnUnsafeURL(t *testing.T) {
	home := t.TempDir()
	if err := config.WriteSecret(agentTokenFile(home), []byte("tok\n")); err != nil {
		t.Fatal(err)
	}
	if governorBrain(home, "http://brain.example:7730")() != nil {
		t.Error("http to another host got a client")
	}
	if governorBrain(home, "http://127.0.0.1:7730")() == nil {
		t.Error("loopback with a token got no client")
	}
	if governorBrain(t.TempDir(), "http://127.0.0.1:7730")() != nil {
		t.Error("no token file got a client")
	}
}

func denyAll() governor.Rules {
	r := governor.DefaultRules()
	r.Modes = map[governor.Rule]governor.Mode{}
	for _, rule := range governor.AllRules {
		r.Modes[rule] = governor.ModeDeny
	}
	return r
}

var agentCall = governor.Event{Tool: "Agent", Description: "Ada - backend-dev | ULT-1", SubagentType: "backend-dev", Project: "demo-app"}

// haltedHome is a home the operator halted, with a fresh state.
func haltedHome(t *testing.T, now time.Time) string {
	t.Helper()
	home := t.TempDir()
	st := governor.State{WrittenAt: now, Board: &governor.Board{Agents: []governor.Agent{}, Projects: []string{"demo-app"}, Items: []string{"ULT-1"}}}
	if err := governor.Write(governor.StatePath(home), st); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionfile.Store{Home: home}).SetHalt(time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC), ""); err != nil {
		t.Fatal(err)
	}
	return home
}

// hotHome is a home whose state holds every spawn on the 5-hour window.
func hotHome(t *testing.T, now time.Time) string {
	t.Helper()
	home := t.TempDir()
	st := governor.State{WrittenAt: now, Meter: &governor.Meter{SampledAt: now, Windows: []governor.Window{{Minutes: governor.FiveHours, Utilization: 99}}},
		Board: &governor.Board{Agents: []governor.Agent{}, Projects: []string{"demo-app"}, Items: []string{"ULT-1"}}}
	if err := governor.Write(governor.StatePath(home), st); err != nil {
		t.Fatal(err)
	}
	return home
}

// What a session receives: Claude Code's deny decision with the rule's
// sentence in deny mode, and nothing at all in observe mode.
func TestAnswerSpawn(t *testing.T) {
	now := time.Now()
	home := haltedHome(t, now)
	var out bytes.Buffer
	answerSpawn(home, denyAll(), agentCall, now, &out)
	want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":` +
		`"Ultron governor (rule halt): Ultron has been halted since 2026-12-22 11:00Z, so no agent starts; stop here, save your state and wait for the operator to run \"ultron resume\"; do not run it yourself."}}` + "\n"
	if out.String() != want {
		t.Errorf("deny\n got %s\nwant %s", out.String(), want)
	}

	out.Reset()
	answerSpawn(home, governorRules(&config.Governor{Rules: map[string]string{"halt": "observe"}}), agentCall, now, &out)
	if out.Len() != 0 {
		t.Errorf("observe printed %q", out.String())
	}
	log := governor.ReadLog(governor.LogPath(home), now.Add(-time.Minute))
	if len(log) != 2 || log[0].Mode != governor.ModeDeny || log[1].Mode != governor.ModeObserve || log[1].Rule != governor.RuleHalt || log[1].Item != "ULT-1" {
		t.Errorf("log %+v", log)
	}

	out.Reset()
	answerSpawn(home, denyAll(), governor.Event{Tool: "Bash"}, now, &out)
	if out.Len() != 0 {
		t.Errorf("another tool printed %q", out.String())
	}
}

type signalWriter chan string

func (w signalWriter) Write(b []byte) (int, error) { w <- string(b); return len(b), nil }

// The log is a pipe nobody reads: writing to it blocks, and the refusal is
// out before.
func TestAnswerSpawnPrintsBeforeItLogs(t *testing.T) {
	now := time.Now()
	home := haltedHome(t, now)
	log := governor.LogPath(home)
	if err := syscall.Mkfifo(log, 0o600); err != nil {
		t.Fatal(err)
	}
	out, done := make(signalWriter, 1), make(chan struct{})
	go func() { answerSpawn(home, governor.DefaultRules(), agentCall, now, out); close(done) }()
	select {
	case s := <-out:
		if !strings.Contains(s, "(rule halt)") {
			t.Errorf("printed %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Error("the refusal waited for the log")
	}
	r, err := os.Open(log) // lets the write go on
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	<-done
}

// Each unusable state prints nothing and is counted in the log, with the
// rules in deny mode and a state on disk that would refuse.
func TestAnswerSpawnFailsOpen(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		home func(t *testing.T) string
		now  time.Time
		want string
	}{
		{"missing", func(t *testing.T) string { return t.TempDir() }, now, governor.FailMissing},
		{"stale", func(t *testing.T) string { return hotHome(t, now) }, now.Add(governor.MaxAge + time.Second), governor.FailStale},
		{"unreadable", func(t *testing.T) string {
			home := hotHome(t, now)
			if err := os.Chmod(governor.StatePath(home), 0); err != nil {
				t.Fatal(err)
			}
			return home
		}, now, governor.FailUnreadable},
		{"malformed", func(t *testing.T) string {
			home := hotHome(t, now)
			if err := os.WriteFile(governor.StatePath(home), []byte(`{"v":1,"meter":`), 0o600); err != nil {
				t.Fatal(err)
			}
			return home
		}, now, governor.FailMalformed},
		{"newer version", func(t *testing.T) string {
			home := hotHome(t, now)
			body := fmt.Sprintf(`{"v":%d,"written_at":%[2]q,"meter":{"sampled_at":%[2]q,"windows":[{"minutes":300,"utilization":99}]}}`, governor.StateVersion+1, now.UTC().Format(time.RFC3339))
			if err := os.WriteFile(governor.StatePath(home), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			return home
		}, now, governor.FailNewer},
	} {
		home := c.home(t)
		var out bytes.Buffer
		answerSpawn(home, denyAll(), agentCall, c.now, &out)
		if out.Len() != 0 {
			t.Errorf("%s: printed %q", c.name, out.String())
		}
		log := governor.ReadLog(governor.LogPath(home), now.Add(-time.Minute))
		if len(log) != 1 || log[0].Fail != c.want || log[0].Rule != "" {
			t.Errorf("%s: log %+v, want one fail-open %q", c.name, log, c.want)
		}
	}
}

// With the status-line feed gone the meter rules let everything through:
// status counts each call once, and a rule that did fire keeps its count.
func TestGovernorStatusCountsNoMeter(t *testing.T) {
	now := time.Now()
	home := haltedHome(t, now) // no meter in its state
	var out bytes.Buffer
	answerSpawn(home, denyAll(), agentCall, now, &out)
	if !strings.Contains(out.String(), "(rule halt)") {
		t.Errorf("halted: printed %q", out.String())
	}
	if err := os.Remove(filepath.Join(home, "halt")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	answerSpawn(home, denyAll(), agentCall, now, &out)
	if out.Len() != 0 {
		t.Errorf("no meter: printed %q, want an allow", out.String())
	}
	governorStatus(home, denyAll(), now, &out)
	for _, want := range []string{"last 24h refused: 1 (halt 1)\n", "last 24h observed: 0\n", "last 24h fail-open: 2 (no_meter 2)\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
}

func agentPayload(cwd string) []byte {
	return []byte(fmt.Sprintf(`{"session_id":"s1","cwd":%q,"hook_event_name":"PreToolUse","tool_name":"Agent",`+
		`"tool_input":{"subagent_type":"backend-dev","description":"Ada - backend-dev | ULT-1"},"tool_use_id":"toolu_1"}`, cwd))
}

// With no governor block in the config the binary refuses on the
// operator's halt alone, and logs what the other rules would have refused.
func TestHookBinaryGovernorDefaults(t *testing.T) {
	bin := buildUltron(t)
	now := time.Now()
	home := hotHome(t, now)
	env := baseEnv("ULTRON_HOME=" + home)
	r := runHookBin(t, bin, env, agentPayload("/Users/alice/code/demo-app"))
	if r.exit != 0 || r.stdout != "" || r.stderr != "" {
		t.Fatalf("exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	log := governor.ReadLog(governor.LogPath(home), now.Add(-time.Minute))
	if len(log) != 1 || log[0].Rule != governor.RuleFiveHour || log[0].Mode != governor.ModeObserve {
		t.Errorf("log %+v, want the 5-hour rule observed once", log)
	}
	// The halt holds with no state at all: neither the agent nor the brain runs.
	if err := os.Remove(governor.StatePath(home)); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionfile.Store{Home: home}).SetHalt(now, "stop"); err != nil {
		t.Fatal(err)
	}
	if r := runHookBin(t, bin, env, agentPayload("/Users/alice/code/demo-app")); r.exit != 0 || !strings.Contains(r.stdout, `"permissionDecision":"deny"`) || !strings.Contains(r.stdout, "(rule halt)") {
		t.Errorf("halted: exit %d stdout %q", r.exit, r.stdout)
	}
}

// A config that does not load switches the capture and the rules off, not
// the operator's halt.
func TestHookBinaryHaltHoldsOnABrokenConfig(t *testing.T) {
	bin := buildUltron(t)
	for _, block := range []string{`,"governor":{"max_agents":-1}`, `,"governor":{"hold_5h":"95"}`, `,"governor":{"hold5h":95}`} {
		home := hotHome(t, time.Now())
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(governorCfg, block)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadHook(home); err == nil {
			t.Fatalf("%s: anchor: the config loads", block)
		}
		env := baseEnv("ULTRON_HOME=" + home)
		if r := runHookBin(t, bin, env, agentPayload("/Users/alice/code/demo-app")); r.exit != 0 || r.stdout != "" {
			t.Errorf("%s, not halted: exit %d stdout %q", block, r.exit, r.stdout)
		}
		if _, err := (sessionfile.Store{Home: home}).SetHalt(time.Now(), "stop"); err != nil {
			t.Fatal(err)
		}
		if r := runHookBin(t, bin, env, agentPayload("/Users/alice/code/demo-app")); r.exit != 0 || !strings.Contains(r.stdout, `"permissionDecision":"deny"`) || !strings.Contains(r.stdout, "(rule halt)") {
			t.Errorf("%s, halted: exit %d stdout %q", block, r.exit, r.stdout)
		}
	}
}

// stormHome is a home whose fresh state fires every rule for agentCall.
func stormHome(t *testing.T, now time.Time) string {
	t.Helper()
	home := t.TempDir()
	reset := now.Add(time.Hour)
	st := governor.State{WrittenAt: now,
		Meter: &governor.Meter{SampledAt: now, Windows: []governor.Window{
			{Minutes: governor.FiveHours, Utilization: 99, ResetsAt: &reset},
			{Minutes: governor.SevenDays, Utilization: 99, ResetsAt: &reset}}},
		Board: &governor.Board{Agents: []governor.Agent{{ID: "a1", Item: "ULT-1", StartedAt: now.Add(-time.Minute)}, {ID: "a2", StartedAt: now.Add(-2 * time.Hour)}, {ID: "a3", StartedAt: now}}, Projects: []string{"demo-app"}, Items: []string{}}}
	if err := governor.Write(governor.StatePath(home), st); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionfile.Store{Home: home}).SetHalt(now, "storm"); err != nil {
		t.Fatal(err)
	}
	return home
}

// The mode table: for every rule, what each value of governor.rules.<rule>
// does to a spawn that the rule would refuse. The other rules fire too and
// stay in observe mode, so only the rule under test can refuse.
func TestGovernorModeTable(t *testing.T) {
	week := 55.0
	now := time.Now()
	for _, rule := range governor.AllRules {
		def, denies := governor.ModeObserve, false
		if rule == governor.RuleHalt {
			def, denies = governor.ModeDeny, true
		}
		for _, c := range []struct {
			value   string
			set     bool
			refused bool
			logged  governor.Mode // "" when the rule leaves no line
		}{
			{"", false, denies, def}, // not named: the default
			{"off", true, false, ""},
			{"observe", true, false, governor.ModeObserve},
			{"deny", true, true, governor.ModeDeny},
			{"denny", true, denies, def}, // unknown: the default
			{"Deny", true, denies, def},
			{"", true, denies, def},
		} {
			name := fmt.Sprintf("%s=%q set=%v", rule, c.value, c.set)
			g := &config.Governor{Hold7d: &week, Rules: map[string]string{"halt": "observe"}}
			if rule == governor.RuleHalt {
				delete(g.Rules, "halt")
			}
			if c.set {
				g.Rules[string(rule)] = c.value
			}
			home := stormHome(t, now)
			var out bytes.Buffer
			answerSpawn(home, governorRules(g), agentCall, now, &out)
			refused := strings.Contains(out.String(), `"permissionDecision":"deny"`)
			if refused != c.refused {
				t.Errorf("%s: refused %v, want %v (%q)", name, refused, c.refused, out.String())
			}
			if refused && !strings.Contains(out.String(), "(rule "+string(rule)+")") {
				t.Errorf("%s: refused by another rule: %q", name, out.String())
			}
			var got governor.Mode
			lines := governor.ReadLog(governor.LogPath(home), now.Add(-time.Minute))
			for _, e := range lines {
				if e.Rule == rule {
					got = e.Mode
				} else if e.Mode != governor.ModeObserve {
					t.Errorf("%s: rule %s logged %s, want observe", name, e.Rule, e.Mode)
				}
			}
			if want := len(governor.AllRules); c.logged == "" {
				want--
				if len(lines) != want {
					t.Errorf("%s: %d log lines, want %d", name, len(lines), want)
				}
			}
			if got != c.logged {
				t.Errorf("%s: logged %q, want %q", name, got, c.logged)
			}
		}
	}
}

func TestGovernorRulesFromConfig(t *testing.T) {
	n := func(v int) *int { return &v }
	f := func(v float64) *float64 { return &v }
	def := governor.DefaultRules()
	if def.MaxAgents != 3 || def.Hold5h != 95 || def.Hold7d != 0 {
		t.Errorf("defaults %+v", def)
	}
	for _, g := range []*config.Governor{nil, {}} {
		if r := governorRules(g); r.MaxAgents != 3 || r.Hold5h != 95 || r.Hold7d != 0 || len(r.ItemExempt) != 4 {
			t.Errorf("%+v: %+v, want the defaults", g, r)
		}
	}
	r := governorRules(&config.Governor{MaxAgents: n(5), Hold5h: f(85), Hold7d: f(60)})
	if r.MaxAgents != 5 || r.Hold5h != 85 || r.Hold7d != 60 {
		t.Errorf("set numbers: %+v", r)
	}
	if got, want := governorLine(governorRules(&config.Governor{Hold5h: f(92.5), Rules: map[string]string{"halt": "deny", "item": "off", "agents": "x"}})),
		"governor: max_agents 3, hold_5h 92.5%, hold_7d none (rule seven_day is off); halt=deny five_hour=observe seven_day=observe agents=observe item=off"; got != want {
		t.Errorf("line\n got %s\nwant %s", got, want)
	}
}

const governorCfg = `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"%s}`

// doctor --config prints the rules and fails on a name or a mode the hook
// reads as observe.
func TestDoctorConfigReportsGovernorTypos(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	for _, c := range []struct {
		block string
		line  string
		errs  []string
	}{
		{``, "halt=deny five_hour=observe seven_day=observe agents=observe item=observe", nil},
		{`,"governor":{"max_agents":2,"rules":{"halt":"deny","item":"off"}}`, "max_agents 2, hold_5h 95%, hold_7d none (rule seven_day is off); halt=deny", nil},
		{`,"governor":{"max_agents":0,"hold_5h":0,"hold_7d":55}`, "governor: max_agents none (rule agents is off), hold_5h none (rule five_hour is off), hold_7d 55%; halt=deny", nil},
		{`,"governor":{"rules":{"halt":"denny","agents":"x","five_hours":"deny","item":"deny"}}`, "halt=deny five_hour=observe seven_day=observe agents=observe item=deny",
			[]string{`governor.rules.halt: unknown mode "denny", read as deny`, `governor.rules.agents: unknown mode "x", read as observe`, "governor.rules.five_hours: no such rule"}},
	} {
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(governorCfg, c.block)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := checkConfig(&out)
		if !strings.Contains(out.String(), c.line) {
			t.Errorf("%s: output %q lacks %q", c.block, out.String(), c.line)
		}
		if (err == nil) != (len(c.errs) == 0) {
			t.Errorf("%s: err %v", c.block, err)
		}
		for _, want := range c.errs {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err %v lacks %q", c.block, err, want)
			}
		}
	}
}

// A hold written as a fraction passes the range check, so doctor warns; 0
// is the way to turn a rule off and 10 is somebody's low number.
func TestDoctorConfigWarnsOnAFractionForAHold(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	for block, want := range map[string][]string{
		`"hold_5h":0.95`:                {"governor.hold_5h is 0.95%"},
		`"hold_7d":9.9`:                 {"governor.hold_7d is 9.9%"},
		`"hold_5h":0.95,"hold_7d":0.55`: {"governor.hold_5h is 0.95%", "governor.hold_7d is 0.55%"},
		`"hold_5h":10,"hold_7d":10`:     nil,
		`"hold_5h":0,"hold_7d":0`:       nil,
		`"max_agents":3`:                nil,
	} {
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(governorCfg, `,"governor":{`+block+`}`)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := checkConfig(&out); err != nil {
			t.Errorf("%s: %v", block, err)
		}
		if n := strings.Count(out.String(), "not a fraction"); n != len(want) {
			t.Errorf("%s: %d warnings, want %d:\n%s", block, n, len(want), out.String())
		}
		for _, w := range want {
			if !strings.Contains(out.String(), "warning: "+w) {
				t.Errorf("%s: no %q in\n%s", block, w, out.String())
			}
		}
	}
}

// The key keeps publishing closed until it is good, and --config says how it
// stands. It names nobody, and is no failure: only publishing reads the key.
func TestDoctorConfigSaysWhoIsNeverPublished(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	for more, want := range map[string]string{
		"": "never_publish: not there, so nothing can be published\n",
		`,"never_publish":["other-org","third-org"]`: "never_publish: 2 owners\n",
		`,"never_publish":["other-org/x"]`:           "never_publish: no good, so nothing can be published: config.json: never_publish: want a list",
		`,"never_publish":["example-org"]`:           "never_publish: no good, so nothing can be published: config.json: never_publish still has the example's name",
	} {
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(governorCfg, more)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := checkConfig(&out); err != nil {
			t.Errorf("%s: %v", more, err)
		}
		if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "other-org") {
			t.Errorf("%s: want %q in\n%s", more, want, out.String())
		}
	}
}

// The switch, end to end through the binary: "deny" in config.json makes
// the hook refuse, from the JSON and from the compiled cache alike; a typo
// or taking the line out goes back to observing.
func TestHookBinaryGovernorDeniesOnlyWhenTheConfigSaysSo(t *testing.T) {
	bin := buildUltron(t)
	now := time.Now()
	home := hotHome(t, now)
	env := baseEnv("ULTRON_HOME=" + home)
	run := func(block string, compile bool) string {
		t.Helper()
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(governorCfg, block)), 0o600); err != nil {
			t.Fatal(err)
		}
		if compile {
			u, err := config.LoadUser(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := config.CompileHook(home, u); err != nil {
				t.Fatal(err)
			}
		}
		r := runHookBin(t, bin, env, agentPayload("/Users/alice/code/demo-app"))
		if r.exit != 0 || r.stderr != "" {
			t.Fatalf("%s: exit %d stderr %q", block, r.exit, r.stderr)
		}
		return r.stdout
	}
	const deny = `"permissionDecision":"deny","permissionDecisionReason":"Ultron governor (rule five_hour): `
	for _, compile := range []bool{false, true} {
		if out := run(`,"governor":{"rules":{"five_hour":"deny"}}`, compile); !strings.Contains(out, deny) {
			t.Errorf("deny (cache %v): stdout %q", compile, out)
		}
		for _, block := range []string{``, `,"governor":{}`, `,"governor":{"rules":{"five_hour":"observe"}}`, `,"governor":{"rules":{"five_hour":"denny"}}`,
			`,"governor":{"rules":{"five_hour":"off"}}`, `,"governor":{"rules":{"item":"deny"}}`} {
			if out := run(block, compile); out != "" {
				t.Errorf("%s (cache %v): stdout %q, want none", block, compile, out)
			}
		}
	}
}

// halt and resume reach the hook at once, whatever the state is.
func TestHaltAndResumeReachTheHook(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	held := func() bool {
		f := governor.Check(home, agentCall, governor.DefaultRules(), now).Deny()
		return f != nil && f.Rule == governor.RuleHalt
	}
	var out bytes.Buffer
	if held() {
		t.Fatal("held before the halt")
	}
	if err := haltCmd(home, []string{"--reason", "runaway loop"}, now, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"refuses NEW agents in every project on this Mac, Explore included, except projects set to off and sessions run with ULTRON_OFF=1", "stops nothing that runs",
		"A message to a working agent passes; send it to the agent's name.", "By id it is refused when Ultron lists the agent as finished", "woken by name", "closed while it still worked",
		"wakes a finished agent", `run "ultron resume"`, "delete the file $ULTRON_HOME/halt"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("halt output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "always passes") {
		t.Errorf("halt output promises that every message passes:\n%s", out.String())
	}
	if !held() || !strings.Contains(out.String(), "(runaway loop)") || strings.Contains(out.String(), "warning") {
		t.Errorf("after halt: held %v, output %q", held(), out.String())
	}
	if err := haltCmd(home, []string{"--clear"}, now, &out); err != nil { // what `ultron resume` runs
		t.Fatal(err)
	}
	if held() {
		t.Error("held after resume")
	}
	for _, args := range [][]string{{"--reason", "a", "b"}, {"--clear", "--reason", "a"}, {"--clear", "b"}} {
		if err := haltCmd(home, args, now, &out); err == nil || !strings.Contains(err.Error(), "usage: ultron halt") {
			t.Errorf("%v: err %v", args, err)
		}
	}
}

func TestGovernorStatus(t *testing.T) {
	now := time.Now()
	home := stormHome(t, now.Add(-4*time.Second))
	for i, o := range []governor.Outcome{
		{Decision: governor.Decision{Findings: []governor.Finding{{Rule: governor.RuleHalt, Mode: governor.ModeDeny}, {Rule: governor.RuleItem, Mode: governor.ModeObserve}}}},
		{Decision: governor.Decision{Findings: []governor.Finding{{Rule: governor.RuleHalt, Mode: governor.ModeDeny}}}},
		{Fail: governor.FailStale},
	} {
		if err := governor.Record(governor.LogPath(home), now.Add(-time.Duration(i)*time.Hour), agentCall, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := governor.Record(governor.LogPath(home), now.Add(-25*time.Hour), agentCall, governor.Outcome{Fail: governor.FailMissing}); err != nil {
		t.Fatal(err)
	}
	week := 55.0
	rules := governorRules(&config.Governor{Hold7d: &week, Rules: map[string]string{"halt": "deny", "item": "deny"}})
	var out bytes.Buffer
	governorStatus(home, rules, now, &out)
	for _, want := range []string{
		"state: fresh, written 4s ago\n",
		"meter: 300m at 99% (resets ",
		"board: 3 live agents, 0 items being worked on\n  live: a1 (ULT-1), started 1m4s ago\n  live: a2 (no item), started 2h0m4s ago\n  live: a3 ",
		"An agent that died without its stop event keeps its place until it has been silent for 30 minutes.\n",
		"halt: since ",
		"It stops nothing that runs.",
		"governor: max_agents 3, hold_5h 95%, hold_7d 55%; halt=deny five_hour=observe seven_day=observe agents=observe item=deny\n",
		"now: an Agent call would be refused: Ultron governor (rule halt): ",
		"now: an Agent call would be logged and allowed (observe): Ultron governor (rule five_hour): ",
		"now: an Agent call would be logged and allowed (observe): Ultron governor (rule agents): 3 agents are live across all projects and hosts and the limit is 3",
		"last 24h refused: 2 (halt 2)\n",
		"last 24h observed: 1 (item 1)\n",
		"last 24h fail-open: 1 (stale 1)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "not used") {
		t.Errorf("a fresh reading is called unused:\n%s", out.String())
	}
	if strings.Contains(out.String(), "(rule item)") {
		t.Errorf("the preview judged the item rule without a call:\n%s", out.String())
	}

	// An old reading: the 5-hour window has a reset ahead, the 7-day one has none.
	oldMeter := stormHome(t, now)
	st, _ := governor.Load(governor.StatePath(oldMeter), now)
	st.Meter.Windows[1].ResetsAt = nil
	status := func(sampled, reset, at time.Time) string {
		t.Helper()
		st.Meter.SampledAt, st.Meter.Windows[0].ResetsAt = sampled, &reset
		if err := governor.Write(governor.StatePath(oldMeter), *st); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		governorStatus(oldMeter, rules, at, &out)
		return out.String()
	}
	const unused = "10080m at 99% (no reset time; not used: older than 15 minutes, with no usable reset time); "
	reset := now.Add(time.Hour)
	stampUTC := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04Z") }
	if got, want := status(now.Add(-20*time.Minute), reset, now), "300m at 99% (old reading, holds until "+stampUTC(reset)+"); "+unused+"sampled 20m0s ago\n"; !strings.Contains(got, want) ||
		!strings.Contains(got, "(rule five_hour)") || strings.Contains(got, "(rule seven_day)") {
		t.Errorf("an old reading: want %q and the 5-hour rule alone in\n%s", want, got)
	}
	if got, want := status(now.Add(-20*time.Minute), now.Add(-time.Minute), now), "300m at 99% (resets "+stampUTC(now.Add(-time.Minute))+"; not used: its reset has passed); "; !strings.Contains(got, want) || strings.Contains(got, "(rule five_hour)") {
		t.Errorf("a passed reset: want %q and no 5-hour rule in\n%s", want, got)
	}
	if got := status(now.Add(5*time.Minute), reset, now); strings.Count(got, "not used: no time, or dated in the future") != 2 || strings.Contains(got, "(rule five_hour)") {
		t.Errorf("a reading from the future:\n%s", got)
	}
	// A stale state holds nothing, so nor does its reading.
	if got := status(now.Add(-20*time.Minute), reset, now.Add(20*time.Minute)); strings.Contains(got, "holds until") || !strings.Contains(got, "state: stale") {
		t.Errorf("a stale state:\n%s", got)
	}

	out.Reset()
	governorStatus(t.TempDir(), governor.DefaultRules(), now, &out)
	for _, want := range []string{"state: missing, so only a halt holds a spawn\n", "hold_7d none (rule seven_day is off);", "now: an Agent call for a claimed item would start\n", "last 24h refused: 0\n", "last 24h fail-open: 0\n"} {
		if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "live") {
			t.Errorf("no state: status lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	governorStatus(home, rules, now.Add(time.Hour), &out)
	if !strings.Contains(out.String(), "state: stale (written 1h0m4s ago), so only a halt holds a spawn\n") || strings.Count(out.String(), "now: ") != 1 || !strings.Contains(out.String(), "would be refused: Ultron governor (rule halt)") {
		t.Errorf("stale: %s", out.String())
	}
}
