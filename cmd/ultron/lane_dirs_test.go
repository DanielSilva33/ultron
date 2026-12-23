package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// anExecutor is a process that ignores nothing, in the journal of dir as its
// executor. gone says that it ended.
func anExecutor(t *testing.T, dir string) (gone func() bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "60")
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	pid := cmd.Process.Pid
	if err := (lane.Journal{Path: lane.JournalPath(dir)}).Append(lane.Entry{At: time.Now(), Kind: lane.EntryExecutor, PID: pid, Born: lane.Born(pid)}); err != nil {
		t.Fatal(err)
	}
	return func() bool {
		select {
		case <-done:
			return true
		case <-time.After(3 * time.Second):
			return false
		}
	}
}

// TestStopAndKillNeedNoLaneFile: what runs is found though lane.json is
// broken, has a key of another version, lost the project or the root, or is gone.
func TestStopAndKillNeedNoLaneFile(t *testing.T) {
	for _, c := range []struct {
		name, file string
		noted      bool
	}{
		{"broken", `{"root": `, true},
		{"gone", "", true},
		{"another root", `{"root": "/Users/alice/other", "projects": {}}`, true},
		{"no root", `{"projects": {"demo-app": {"repo": "/Users/alice/demo-app"}}}`, true},
		// One that an older binary started has no note.
		{"cut after the root", `{"root": "ROOT", "projects": {`, false},
		{"a key it does not know", `{"projects": {"demo-app": {"new": 1}}, "root": "ROOT"}`, false},
		{"without the project", `{"root": "ROOT", "projects": {}}`, false},
	} {
		home, dir := stopHome(t)
		gone := anExecutor(t, dir)
		if c.noted {
			if err := noteLaneDir(home, "demo-app", dir); err != nil {
				t.Fatal(err)
			}
		}
		if c.file == "" {
			_ = os.Remove(config.LanePath(home))
		} else if err := os.WriteFile(config.LanePath(home), []byte(strings.ReplaceAll(c.file, "ROOT", filepath.Dir(dir))), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := laneFiles(home, []string{"stop", "demo-app"}, time.Now(), noLaunchd, nil, &out); err != nil {
			t.Errorf("%s: stop: %v", c.name, err)
		}
		if why, err := lane.Stopped(dir); why != "by hand" || err != nil {
			t.Errorf("%s: the executor's folder has no stop: %q %v", c.name, why, err)
		}
		if err := haltLanes(t.Context(), home, &out); err != nil || !strings.Contains(out.String(), "lane demo-app: killed its executor") || !gone() {
			t.Errorf("%s: kill: %v\n%s", c.name, err, out.String())
		}
	}
	home, _ := stopHome(t)
	err := laneFiles(home, []string{"stop", "demo-ap"}, time.Now(), noLaunchd, nil, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "not a project of lane.json") {
		t.Errorf("a slug nobody knows: %v", err)
	}
}

// TestStopAndKillOnAFullDisk: what cannot be held by a file is ended.
func TestStopAndKillOnAFullDisk(t *testing.T) {
	w := newServiceWorld(t)
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	gone := anExecutor(t, w.dir)
	noSpace(t, w.dir)
	w.launchd.calls = nil
	var out bytes.Buffer
	err := laneFiles(w.home, []string{"stop", "demo-app"}, time.Now(), w.launchd.ctl, func(time.Duration) {}, &out)
	if err == nil || !strings.Contains(err.Error(), "its service is off until") || !gone() || w.launchd.loaded || !w.launchd.disabled {
		t.Errorf("stop: %v, %+v\n%s", err, w.launchd, out.String())
	}

	home, dir := stopHome(t)
	gone = anExecutor(t, dir)
	noSpace(t, home)
	err = haltCmd(home, []string{"--hard"}, time.Now(), &out)
	if err == nil || !strings.Contains(err.Error(), "the halt is NOT set") || !gone() {
		t.Errorf("halt --hard: %v\n%s", err, out.String())
	}
}

// TestNoteLaneDir: one note is enough, because no executor starts beside one
// that lives in another folder.
func TestNoteLaneDir(t *testing.T) {
	home, dir := stopHome(t)
	other := filepath.Join(t.TempDir(), "demo-app")
	anExecutor(t, dir)
	if err := noteLaneDir(home, "demo-app", dir); err != nil {
		t.Fatal(err)
	}
	if err := noteLaneDir(home, "demo-app", other); err == nil || notedLaneDir(home, "demo-app") != dir {
		t.Errorf("over a living one: %v", err)
	}
	if err := (lane.Journal{Path: lane.JournalPath(dir)}).Append(lane.Entry{At: time.Now(), Kind: lane.EntryExecutor, PID: 1, Born: "never"}); err != nil {
		t.Fatal(err)
	}
	if err := noteLaneDir(home, "demo-app", other); err != nil || notedLaneDir(home, "demo-app") != other {
		t.Errorf("after its end: %v", err)
	}
	if err := config.WriteSecret(dirNote(home, "demo-app"), []byte("/Users/alice\n")); err != nil {
		t.Fatal(err)
	}
	if got := notedLaneDir(home, "demo-app"); got != "" {
		t.Errorf("a folder that is no project's is taken: %s", got)
	}
}
