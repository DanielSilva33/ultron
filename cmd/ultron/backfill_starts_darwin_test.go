package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

func bornAt(t *testing.T, home, run string, b time.Time) {
	t.Helper()
	p := filepath.Join(home, "projects", "demo", "s", "subagents", "agent-"+run+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, b, b); err != nil { // APFS moves the birth time back with it
		t.Fatal(err)
	}
}

// A run whose first call came late reads as copied to the brain; the birth
// time of its transcript keeps it, for a dry run and for a write.
func TestStartsRepairKeepsAStartItsTranscriptAgreesWith(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	to := t0.Add(time.Hour)
	res := &api.RunStarts{Runs: 3, Inherited: []string{"late1", "copied"}, Fixes: []api.StartFix{
		{Run: "late1", From: t0, To: to, By: api.StartByUsage, Called: true}, {Run: "copied", From: t0, To: to, By: api.StartByUsage, Called: true}},
		Looks: []api.StartLook{{Run: "slow", From: t0, To: &to, Why: api.LookUsageNotInherited}}}
	run, moved, home := startsBrain(t, res)
	bornAt(t, home, "late1", t0.Add(time.Second))
	bornAt(t, home, "copied", to.Add(-20*time.Second))
	bornAt(t, home, "slow", t0)
	args := []string{"--dry-run"}
	for range 2 {
		out, err := run(args...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"subagent_runs=3 right=1 keep=1 skip=0 move=1 look=0 ", "agrees=1 differs=0 not_checked=0\n",
			"  keep late1 2026-12-20T05:00:00Z, not 2026-12-20T06:00:00Z (usage, birth agrees) birth 2026-12-20T05:00:01Z\n",
			"  move copied 2026-12-20T05:00:00Z -> 2026-12-20T06:00:00Z (+1h0m0s, usage) birth 2026-12-20T05:59:40Z\n"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q in\n%s", args, want, out)
			}
		}
		if args[0] == "--dry-run" {
			args = []string{"--expect", expected(t, out)}
		}
	}
	if len(*moved) != 1 || (*moved)[0].Run != "copied" {
		t.Errorf("moved %+v", *moved)
	}
}
