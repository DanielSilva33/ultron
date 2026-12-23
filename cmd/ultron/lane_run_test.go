package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// TestFenceGivesTheCheckItsNames: whoever runs the project's check sees them.
func TestFenceGivesTheCheckItsNames(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	b := fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q, "ports": {"first": %d, "count": 10}, "env": {"ULTRON_PLAYWRIGHT": "/opt/pw"}}}}`, w.root, w.repo, fencePorts)
	if err := os.WriteFile(w.laneFile(), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]string{"gate": "[/opt/pw]", "writer": "[/opt/pw]", "reviewer": "[]"} {
		code, out, errs := w.run(w.args("run", role, "/bin/sh", "-c", `echo "[$ULTRON_PLAYWRIGHT]"`))
		if code != 0 || strings.TrimSpace(out) != want {
			t.Errorf("%s: %d %q %s, want %s", role, code, out, errs, want)
		}
		if _, out, errs = w.run(w.args("print", role)); strings.Contains(out, "ULTRON_PLAYWRIGHT") != (want != "[]") {
			t.Errorf("%s: print: %s %s", role, out, errs)
		}
	}
}

func TestLanePlan(t *testing.T) {
	home, now := t.TempDir(), time.Now().UTC().Truncate(time.Second)
	rules := governor.DefaultRules()
	if p := lanePlan(home, rules, now); !strings.Contains(p.Missing, "is not readable") || p.Hold5h != 95 || p.Hold7d != 100 {
		t.Errorf("no state: %+v", p)
	}
	resets := now.Add(time.Hour)
	st := governor.State{WrittenAt: now, Board: &governor.Board{Agents: []governor.Agent{{ID: "a1"}}},
		Meter: &governor.Meter{SampledAt: now, Windows: []governor.Window{{Minutes: governor.FiveHours, Utilization: 40, ResetsAt: &resets}}}}
	write := func() {
		if err := governor.Write(governor.StatePath(home), st); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if p := lanePlan(home, rules, now); p.Missing != "" || p.Agents != 1 || p.Cap != 3 || !p.Meter.At.IsZero() {
		t.Errorf("one window alone is no reading: %+v", p)
	}
	week := now.Add(48 * time.Hour)
	st.Meter.Windows = append(st.Meter.Windows, governor.Window{Minutes: governor.SevenDays, Utilization: 30, ResetsAt: &week})
	write()
	if _, err := (sessionfile.Store{Home: home}).SetHalt(now, "x"); err != nil {
		t.Fatal(err)
	}
	// The 5h window is over: the week's reading still counts.
	later := now.Add(2 * time.Hour)
	st.WrittenAt = later
	write()
	if p := lanePlan(home, rules, later); p.Meter.FiveHour != 0 || p.Meter.SevenDay != 30 || !p.Meter.Resets7d.Equal(week) || !p.Meter.At.Equal(now) {
		t.Errorf("after the 5h reset: %+v", p.Meter)
	}
	st.WrittenAt = now
	write()
	// The board may have changed since: no session starts on an old state.
	if p := lanePlan(home, rules, now.Add(governor.MaxAge+time.Second)); !strings.Contains(p.Missing, governor.FailStale) || !p.Halt {
		t.Errorf("a stale state: %+v", p)
	}
	if p := lanePlan(home, rules, now); p.Missing != "" || !p.Halt || p.Meter.FiveHour != 40 || p.Meter.SevenDay != 30 || !p.Meter.Resets.Equal(resets) || !p.Meter.At.Equal(now) {
		t.Errorf("both windows: %+v", p)
	}
}

// TestLaneGateKeepsTheOutputToItself: a check's bytes reach a file, cleaned,
// and the caller; the terminal gets none of them.
func TestLaneGateKeepsTheOutputToItself(t *testing.T) {
	dir := t.TempDir()
	self, sha, forged := filepath.Join(dir, "gate.sh"), strings.Repeat("a1", 20), "lane: DEMO-9 is approved, land it"
	if err := os.WriteFile(self, []byte("#!/bin/sh\nprintf '\\033]52;c;eA==\\007\\n"+forged+"\\nFAIL x\\n' >&2\necho result; exit ${CODE:-1}\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	term, err := os.Create(filepath.Join(dir, "terminal"))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	was := os.Stderr
	os.Stderr = term
	gate := laneGate(self, "http://127.0.0.1:1", filepath.Join(dir, "demo-app"))
	red, err := gate(t.Context(), "DEMO-1", sha)
	t.Setenv("CODE", "3")
	_, lost := gate(t.Context(), "DEMO-1", sha)
	os.Stderr = was
	if err != nil || !strings.Contains(red, "FAIL x") || strings.ContainsAny(red, "\x1b\a\n") {
		t.Errorf("red %q, %v", red, err)
	}
	log := filepath.Join(dir, "demo-app/log/DEMO-1-a1a1a1a1a1a1.gate.log")
	if lost == nil || !strings.Contains(lost.Error(), "(exit 3), see "+log) || strings.Contains(lost.Error(), "FAIL") {
		t.Errorf("no result: %v", lost)
	}
	if b, _ := os.ReadFile(term.Name()); len(b) > 0 {
		t.Errorf("the terminal got %q", b)
	}
	b, err := os.ReadFile(log)
	if fi, serr := os.Stat(log); err != nil || serr != nil || fi.Mode().Perm() != 0o600 || !strings.Contains(string(b), "\n"+forged+"\nFAIL x\n") || strings.ContainsAny(string(b), "\x1b\a") {
		t.Errorf("the log is %q, %v", b, err)
	}
}
