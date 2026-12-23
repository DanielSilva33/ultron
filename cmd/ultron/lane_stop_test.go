package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func stopHome(t *testing.T) (home, dir string) {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	writeTokens(t, home)
	if err := os.WriteFile(config.LanePath(home), fmt.Appendf(nil, `{"root": %q, "projects": {"demo-app": {"repo": "/Users/alice/demo-app"}}}`, root), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(root, "demo-app")
}

func TestLaneStopResumeStatus(t *testing.T) {
	home, dir := stopHome(t)
	now := time.Now()
	do := func(ok bool, want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := laneFiles(home, args, now, noLaunchd, nil, &out)
		if all := fmt.Sprint(out.String(), err); (err == nil) != ok || !strings.Contains(all, want) {
			t.Fatalf("%v: %s\nwant %q", args, all, want)
		}
	}
	do(true, "lane demo-app · no executor", "status")
	do(false, "not a project of lane.json", "stop", "../demo-app")
	do(false, "usage", "stop")
	do(true, "demo-app is stopped", "stop", "demo-app", "--reason", "too\nfast")
	do(true, "no executor · stopped: too fast", "status", "demo-app")

	// Three interruptions stopped it: a resume must not stop it again.
	j := lane.Journal{Path: filepath.Join(dir, "journal.jsonl")}
	for range 3 {
		if err := j.Append(lane.Entry{At: now, Kind: lane.EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: dlane.ExitInterrupted, Why: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	op := config.TokenPath(home, domain.ClassOperator)
	if err := os.Chmod(op, 0); err != nil {
		t.Fatal(err)
	}
	do(false, "lane resume needs the operator token", "resume", "demo-app")
	do(true, "stopped: too fast", "status", "demo-app")
	do(true, "demo-app is stopped", "stop", "demo-app", "--reason", "too fast") // no token asked
	if err := os.Chmod(op, 0o600); err != nil {
		t.Fatal(err)
	}
	do(true, "may go on (it was stopped: too fast)", "resume", "demo-app")
	do(true, "was not stopped", "resume", "demo-app")
	es, err := j.Read()
	if tally := lane.Fold(es, now); err != nil || tally.Interrupted != 0 {
		t.Errorf("after the resume: %d interruptions (%v)", tally.Interrupted, err)
	}
	do(true, "DEMO-1 · 0 attempts · 0 tokens · last interrupted: x", "status")

	// A question is what waits for him, whatever came before it.
	add := func(kind string) {
		t.Helper()
		if err := j.Append(lane.Entry{At: now, Kind: kind, Item: "DEMO-1", Why: "w"}); err != nil {
			t.Fatal(err)
		}
	}
	add(lane.EntryNotRun)
	add(lane.EntryAsk)
	do(true, "DEMO-1 · 0 attempts · 0 tokens · asked you at "+now.UTC().Format("2006-01-02 15:04Z")+": ultron item show DEMO-1 · the gate did not run 1 times: w", "status")
	add(lane.EntryStart)
	do(true, "DEMO-1 · 0 attempts · 0 tokens · the gate did not run 1 times: w", "status")
}

// TestDoctorSaysTheLaneStoppedItself: its log is not what he looks at.
func TestDoctorSaysTheLaneStoppedItself(t *testing.T) {
	home, dir := stopHome(t)
	var out bytes.Buffer
	if err := lanesStopped(home, &out); err != nil || out.Len() != 0 {
		t.Errorf("a lane that may run: %q %v", out.String(), err)
	}
	if err := lane.WriteStop(dir, "three sessions in a row were interrupted"); err != nil {
		t.Fatal(err)
	}
	if err := lanesStopped(home, &out); err != nil || out.String() != "lane demo-app: stopped (warning): three sessions in a row were interrupted; ultron lane resume demo-app\n" {
		t.Errorf("a stopped one: %q %v", out.String(), err)
	}
	if err := lanesStopped(t.TempDir(), &out); err != nil {
		t.Errorf("no lane.json: %v", err)
	}
}

// Where the stop file cannot be written, the executor is ended before launchd
// is asked or waited for, and what launchd started meanwhile after it.
func TestLaneStopOnAFullDiskKillsFirst(t *testing.T) {
	w := newServiceWorld(t)
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j := lane.Journal{Path: lane.JournalPath(w.dir)}
	start := func() int {
		cmd := exec.Command("/bin/sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
		go func() { _ = cmd.Wait() }()
		if err := j.Append(lane.Entry{At: time.Now(), Kind: lane.EntryExecutor, PID: cmd.Process.Pid, Born: lane.Born(cmd.Process.Pid)}); err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid
	}
	lives := func(pid int) bool { return lane.Born(pid) != "" && syscall.Kill(pid, 0) == nil }
	first, second := start(), 0
	noSpace(t, w.dir) // the journal itself still takes a line
	w.launchd.calls, w.launchd.mute = nil, 1000
	var early []string
	ctl := func(args ...string) error {
		if lives(first) {
			early = append(early, args[0])
		}
		if args[0] == "disable" { // launchd starts the next one before the bootout
			second = start()
		}
		return w.launchd.ctl(args...)
	}
	waited := time.Duration(0)
	var out bytes.Buffer
	err := laneStop(w.home, "demo-app", "x", ctl, func(d time.Duration) {
		if lives(first) {
			early = append(early, "wait")
		}
		waited += d
	}, &out)
	if err == nil || len(early) > 0 || second == 0 || lives(first) || lives(second) {
		t.Fatalf("%v; before the first one's end: %q; alive: %v and %v\n%s", err, early, lives(first), lives(second), out.String())
	}
	says(t, err.Error(), "the stop could not be written", "nothing keeps it from a new start", "launchctl does not say whether")
	if waited != serviceEnds || strings.Count(out.String(), "ended its executor") != 2 {
		t.Errorf("waited %s\n%s", waited, out.String())
	}
}

// TestHaltHardKillsTheLane: an executor that hangs, a session that ignores
// SIGTERM and a child that left its group are gone in five seconds. There is
// no brain here.
func TestHaltHardKillsTheLane(t *testing.T) {
	needFence(t)
	home, dir := stopHome(t)
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	pids := filepath.Join(dir, "pids")
	start := func(script string) int {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = work
		cmd.Env = []string{"PATH=/usr/bin:/bin", "PIDS=" + pids}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
		go func() { _ = cmd.Wait() }()
		return cmd.Process.Pid
	}
	const stubborn = `trap "" TERM; echo $$ >>"$PIDS"; while :; do sleep 0.2; done`
	// The first is the executor, outside its own folder as he starts it.
	executor := start(`cd /; ` + stubborn)
	session := start(stubborn)
	left := start(`cd "` + work + `"; ` + stubborn)
	var all []string
	for end := time.Now().Add(5 * time.Second); len(all) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(pids)
		all = strings.Fields(string(b))
	}
	if len(all) < 3 {
		t.Fatalf("%d of 3 fakes are up", len(all))
	}
	j := lane.Journal{Path: filepath.Join(dir, "journal.jsonl")}
	for _, e := range []lane.Entry{{Kind: lane.EntryExecutor, PID: executor, Born: lane.Born(executor)},
		{Kind: lane.EntryStart, Item: "DEMO-1", Role: dlane.RoleWriter, Session: "s", PID: session, Born: lane.Born(session)}} {
		if e.At = time.Now(); e.Born == "" {
			t.Fatal("a fake has no start time")
		}
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := haltCmd(home, []string{"--reason", "x"}, time.Now(), &out); err != nil || lane.Born(session) == "" || lane.Born(executor) == "" {
		t.Fatalf("a halt alone must stop nothing that runs: %v %s", err, out.String())
	}
	out.Reset()
	began := time.Now()
	err := haltCmd(home, []string{"--hard"}, began, &out)
	took := time.Since(began)
	if err != nil || took > 5*time.Second || !strings.Contains(out.String(), "lane demo-app: killed its session, its executor, ") || !strings.Contains(out.String(), "processes left behind") {
		t.Errorf("after %s: %v\n%s", took, err, out.String())
	}
	for name, pid := range map[string]int{"executor": executor, "session": session, "left behind": left} {
		if b := lane.Born(pid); b != "" && syscall.Kill(pid, 0) == nil {
			t.Errorf("the %s (%s) lives", name, strconv.Itoa(pid))
		}
	}
	if _, err := os.Stat(filepath.Join(home, "halt")); err != nil {
		t.Error("no halt file")
	}
	out.Reset()
	if err := haltLanes(context.Background(), home, &out); err != nil || !strings.Contains(out.String(), "nothing was running") {
		t.Errorf("again: %v %s", err, out.String())
	}
	if err := haltCmd(home, []string{"--clear", "--hard"}, began, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("clear and hard: %v", err)
	}
}
