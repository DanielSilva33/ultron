package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// fakeLaunchd keeps what launchctl would: what is loaded, and what is disabled.
type fakeLaunchd struct {
	calls    []string
	loaded   bool
	disabled bool
	lingers  int // looks a bootout takes to be over
	fail     string
	ends     bool // a bootout that failed ends the job all the same
	mute     int  // looks that end with another code than launchd's "not here"
}

func (f *fakeLaunchd) ctl(args ...string) error {
	if args[0] == "print" {
		if f.lingers > 0 {
			f.lingers--
			if f.lingers == 0 {
				f.loaded = false
			}
		}
		if f.mute > 0 {
			f.mute--
			return exitCode(5)
		}
		if !f.loaded {
			return exitCode(113)
		}
		return nil
	}
	f.calls = append(f.calls, strings.Join(args, " "))
	switch {
	case f.fail == args[0]:
		if f.ends && args[0] == "bootout" { // as launchd does while the job takes its time
			f.lingers = 3
		}
		return errors.New("exit status 5")
	case args[0] == "enable":
		f.disabled = false
	case args[0] == "disable":
		f.disabled = true
	case args[0] == "bootstrap" && f.disabled:
		return errors.New("exit status 5")
	case args[0] == "bootstrap":
		f.loaded = true
	case args[0] == "bootout":
		f.lingers = 3
	}
	return nil
}

// noLaunchd is a Mac where launchd has nothing of ours.
func noLaunchd(args ...string) error {
	if args[0] != "print" {
		panic("launchctl " + strings.Join(args, " "))
	}
	return exitCode(113)
}

// serviceWorld is a scratch user home with an installed ultron and a lane.
type serviceWorld struct {
	t                         *testing.T
	user, home, dir, plist, g string
	launchd                   *fakeLaunchd
	waited                    time.Duration
}

func newServiceWorld(t *testing.T) *serviceWorld {
	t.Helper()
	user := filepath.Join(t.TempDir(), "alice & co")
	w := &serviceWorld{t: t, user: user, home: filepath.Join(user, ".config", "ultron"), launchd: &fakeLaunchd{}, g: fmt.Sprintf("gui/%d", os.Getuid()),
		plist: filepath.Join(user, "Library/LaunchAgents/dev.ultron.lane.demo-app.plist")}
	t.Setenv("HOME", user)
	was := loginHome
	t.Cleanup(func() { loginHome = was })
	loginHome = func() string { return user } // an ordinary install
	t.Setenv("ULTRON_HOME", "")
	t.Setenv("ULTRON_BRAIN_URL", "")
	t.Setenv("ULTRON_SHELL_SECRET", "hunter2")
	root := filepath.Join(user, "lane")
	w.dir = filepath.Join(root, "demo-app")
	for _, d := range []string{w.home, filepath.Join(user, ".local/bin"), root} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTokens(t, w.home)
	w.write(filepath.Join(user, ".local/bin/ultron"), "#!/bin/sh\n", 0o755)
	w.write(config.LanePath(w.home), fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": "/Users/alice/demo-app"}}}`, root), 0o600)
	return w
}

func (w *serviceWorld) write(path, text string, mode os.FileMode) {
	w.t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		w.t.Fatal(err)
	}
}

// do runs one verb and checks the calls it made, but for its looks.
func (w *serviceWorld) do(ok bool, says, calls string, args ...string) string {
	w.t.Helper()
	w.launchd.calls = nil
	var out bytes.Buffer
	err := laneServiceCmd(w.home, args, w.launchd.ctl, func(d time.Duration) { w.waited += d }, &out)
	if all := fmt.Sprint(out.String(), err); (err == nil) != ok || !strings.Contains(all, says) {
		w.t.Fatalf("%v: %s\nwant %q", args, all, says)
	}
	want := strings.NewReplacer("GUI", w.g, "ME", w.g+"/dev.ultron.lane.demo-app", "PLIST", w.plist).Replace(calls)
	if got := strings.Join(w.launchd.calls, ", "); got != want {
		w.t.Fatalf("%v: launchctl %s\nwant %s", args, got, want)
	}
	return out.String()
}

func TestLaneServiceFromInstallToRemove(t *testing.T) {
	w := newServiceWorld(t)
	w.do(false, "usage", "", "install")
	w.do(false, "usage", "", "bounce", "demo-app")
	w.do(false, "not a project of lane.json", "", "install", "other")
	w.do(false, "ultron lane service install demo-app", "", "start", "demo-app")
	w.do(false, "not installed", "", "stop", "demo-app")
	w.do(true, "not installed", "", "status", "demo-app")

	w.do(true, "now and after a login", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	b, err := os.ReadFile(w.plist)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>dev.ultron.lane.demo-app</string>", "alice &amp; co/.local/bin/ultron</string>", "<string>--service</string>",
		"<key>RunAtLoad</key>\n\t<true/>", "<key>KeepAlive</key>\n\t<true/>", "<key>ThrottleInterval</key>\n\t<integer>60</integer>", "Library/Logs/ultron-lane-demo-app.log"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the plist has no %s", want)
		}
	}
	if s := string(b); strings.Contains(s, "__") || strings.Contains(s, "EnvironmentVariables") || strings.Contains(s, "hunter2") || strings.Contains(s, "tok") || xml.Unmarshal(b, new(struct{})) != nil {
		t.Errorf("the plist is\n%s", s)
	}
	w.do(true, "now and after a login", "enable ME, kickstart ME", "install", "demo-app") // again: nothing is cut
	w.do(true, "loaded", "", "status", "demo-app")

	// A stop stands: launchd's mark, and one the edge agent reads.
	w.do(true, "after a reboot too", "disable ME, bootout ME", "stop", "demo-app")
	if !w.launchd.disabled || w.launchd.loaded || !config.Exists(serviceOff(w.dir)) || w.waited == 0 {
		t.Errorf("after a stop: %+v, waited %s", w.launchd, w.waited)
	}
	w.do(true, "stopped by you", "", "status", "demo-app")
	w.do(false, "you stopped it", "", "restart", "demo-app")
	w.do(true, "now and after a login", "enable ME, bootstrap GUI PLIST", "start", "demo-app")
	if config.Exists(serviceOff(w.dir)) {
		t.Error("the mark of a stop outlives the start")
	}

	// A new template never replaces one that runs.
	w.write(w.plist, "<plist/>", 0o644)
	w.do(false, "ultron lane service stop demo-app", "", "install", "demo-app")
	w.do(true, "is removed", "disable ME, bootout ME", "remove", "demo-app")
	if config.Exists(w.plist) || !config.Exists(serviceOff(w.dir)) {
		t.Error("after a remove: the plist stays, or nothing says that he did it")
	}
	w.launchd.fail = "bootstrap"
	w.do(false, "launchctl bootstrap", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
}

// TestLaneServiceAsksForHisToken: an agent may stop the loop, never start one.
func TestLaneServiceAsksForHisToken(t *testing.T) {
	w := newServiceWorld(t)
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	if err := os.Chmod(config.TokenPath(w.home, "operator"), 0); err != nil {
		t.Fatal(err)
	}
	w.do(true, "is stopped", "disable ME, bootout ME", "stop", "demo-app")
	w.do(false, "needs the operator token", "", "start", "demo-app")
	w.do(false, "needs the operator token", "", "install", "demo-app")
}

// TestLaneServiceStopAlwaysWorks: neither lane.json nor a full disk keeps a
// loop on. A folder no one may write in stands for the disk.
func TestLaneServiceStopAlwaysWorks(t *testing.T) {
	for name, text := range map[string]string{"broken": `{"root": `, "a key it does not know": `{"root": "ROOT", "projects": {"demo-app": {"new": 1}}}`,
		"without the project": `{"root": "ROOT", "projects": {}}`, "gone": ""} {
		w := newServiceWorld(t)
		w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
		if err := noteLaneDir(w.home, "demo-app", w.dir); err != nil {
			t.Fatal(err)
		}
		if text == "" {
			_ = os.Remove(config.LanePath(w.home))
		} else {
			w.write(config.LanePath(w.home), strings.ReplaceAll(text, "ROOT", filepath.Dir(w.dir)), 0o600)
		}
		w.do(true, "after a reboot too", "disable ME, bootout ME", "stop", "demo-app")
		if w.launchd.loaded || !config.Exists(serviceOff(w.dir)) {
			t.Errorf("%s: loaded %v, or no mark for the edge agent", name, w.launchd.loaded)
		}
		w.do(false, "stopped by you", "", "status", "demo-app")
		w.do(true, "is removed", "disable ME", "remove", "demo-app")
		if config.Exists(w.plist) {
			t.Errorf("%s: the plist stays", name)
		}
	}
	for _, verb := range []string{"stop", "remove"} {
		w := newServiceWorld(t)
		w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
		noSpace(t, filepath.Dir(w.dir))
		w.do(false, "could not be noted", "disable ME, bootout ME", verb, "demo-app")
		if w.launchd.loaded || !w.launchd.disabled || config.Exists(w.plist) != (verb == "stop") {
			t.Errorf("a full disk: %s leaves %+v, or the wrong plist", verb, w.launchd)
		}
	}
	w := newServiceWorld(t)
	w.do(false, "not a project slug", "", "stop", "../demo-app")
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	w.launchd.fail = "disable"
	w.do(false, "the next login may start it again", "disable ME, bootout ME", "stop", "demo-app")
	if w.launchd.loaded {
		t.Error("a failed disable leaves the job loaded")
	}
}

// Only launchd's own code says that a job is not there. On any other a start
// changes nothing, and a stop goes on until launchd says that it is gone.
func TestLaneServiceWhereLaunchdDoesNotSay(t *testing.T) {
	const words = "launchctl does not say whether dev.ultron.lane.demo-app runs: exit status 5"
	w := newServiceWorld(t)
	w.launchd.mute = 1
	w.do(false, words, "", "install", "demo-app")
	if config.Exists(w.plist) {
		t.Error("it wrote the plist, which a login loads")
	}
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	for _, args := range [][]string{{"start", "demo-app"}, {"restart", "demo-app"}, {"restart", "--now", "demo-app"}, {"install", "demo-app"}} {
		w.launchd.mute = 1
		w.do(false, words, "", args...)
	}
	w.launchd.mute = 1
	if out := w.do(true, words, "", "status", "demo-app"); strings.Contains(out, "not loaded") {
		t.Errorf("status:\n%s", out)
	}
	w.launchd.mute = 2
	w.do(true, "is stopped", "disable ME, bootout ME", "stop", "demo-app")
	if w.launchd.loaded {
		t.Error("the stop left it loaded")
	}
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "start", "demo-app")
	w.launchd.mute, w.waited = 1000, 0
	if out := w.do(false, "after 1m0s "+words, "disable ME, bootout ME", "remove", "demo-app"); strings.Contains(out, "still ends") {
		t.Errorf("nobody knows that:\n%s", out)
	}
	if !config.Exists(w.plist) || w.waited != serviceEnds {
		t.Errorf("the plist of a job that may run is gone, or it gave up early: waited %s", w.waited)
	}
}

// TestLaneServiceStopOutlastsAnError: launchctl gives up on a job in the
// middle of a gate, and the job still ends.
func TestLaneServiceStopOutlastsAnError(t *testing.T) {
	w := newServiceWorld(t)
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	w.launchd.fail, w.launchd.ends = "bootout", true
	w.do(true, "is removed", "disable ME, bootout ME", "remove", "demo-app")
	if config.Exists(w.plist) || w.launchd.loaded || w.waited == 0 {
		t.Errorf("it is removed too early or not at all: %+v, waited %s", w.launchd, w.waited)
	}
	w.launchd.fail = ""
	w.do(true, "", "enable ME, bootstrap GUI PLIST", "install", "demo-app")
	w.launchd.fail, w.launchd.ends, w.waited = "bootout", false, 0
	w.do(false, "launchctl bootout", "disable ME, bootout ME", "remove", "demo-app")
	if !config.Exists(w.plist) || w.waited != serviceEnds {
		t.Errorf("one that never ends: waited %s", w.waited)
	}
}

func noSpace(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestLaneServiceTakesNoShell(t *testing.T) {
	w := newServiceWorld(t)
	t.Setenv("ULTRON_BRAIN_URL", "http://127.0.0.1:1")
	w.do(false, "unset ULTRON_BRAIN_URL", "", "install", "demo-app")
	t.Setenv("ULTRON_BRAIN_URL", "")
	if err := os.Remove(filepath.Join(w.user, ".local/bin/ultron")); err != nil {
		t.Fatal(err)
	}
	w.do(false, "ultron install first", "", "install", "demo-app")
}

// TestLaneServiceBesideAnExecutor: one by hand keeps the service out, and a
// restart of the service's own waits for the end of its step.
func TestLaneServiceBesideAnExecutor(t *testing.T) {
	w := newServiceWorld(t)
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j := lane.Journal{Path: filepath.Join(w.dir, "journal.jsonl")}
	if err := j.Append(lane.Entry{At: time.Now(), Kind: lane.EntryExecutor, PID: os.Getpid(), Born: lane.Born(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	w.do(false, "started by hand", "", "install", "demo-app")
	if config.Exists(w.plist) {
		t.Error("a refused install leaves a plist, which the next login loads")
	}
	w.launchd.loaded = true
	w.do(true, "as soon as the step that runs is over", "", "restart", "demo-app")
	if !config.Exists(restartFile(w.dir)) {
		t.Error("nothing asks the executor to end")
	}
	w.do(true, "starts again", "kickstart -k ME", "restart", "--now", "demo-app")
	if err := j.Append(lane.Entry{At: time.Now(), Kind: lane.EntryExecutor, PID: 1, Born: "never"}); err != nil {
		t.Fatal(err)
	}
	w.do(true, "starts again", "kickstart ME", "restart", "demo-app")
}

// TestStartedFrom: a swap of the installed link, an edit of a file and his
// word end an executor; a file that could start none, and one that cannot be
// read for a moment, do not.
func TestStartedFrom(t *testing.T) {
	home, dir, bin := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "ultron")
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to string) {
		t.Helper()
		put(filepath.Join(filepath.Dir(bin), to), to)
		_ = os.Remove(bin)
		if err := os.Symlink(to, bin); err != nil {
			t.Fatal(err)
		}
	}
	link("v1")
	put(config.LanePath(home), "a")
	put(config.ConfigPath(home), "a")
	var bad error
	var out bytes.Buffer
	is := func(want string) {
		t.Helper()
		s := newStartedFrom(bin, home, dir, func() error { return bad }, &out)
		if got := s.stale(); got != "" {
			t.Fatalf("at once: %q", got)
		}
		switch want {
		case "a new ultron is installed":
			_ = os.Remove(bin)
			if got := s.stale(); got != "" {
				t.Errorf("in the middle of a swap: %q", got)
			}
			link("v2")
		case "lane.json changed":
			put(config.LanePath(home), "b")
		case "config.json changed":
			put(config.ConfigPath(home), "b")
		case "you asked for it":
			put(restartFile(dir), "now")
		}
		bad = errors.New("no such key")
		out.Reset()
		if want == "a new ultron is installed" { // the old one cannot judge files that are for it
			if got := s.stale(); got != want {
				t.Errorf("%s, with a key this one does not know: %q", want, got)
			}
		} else if a, b := s.stale(), s.stale(); a != "" || b != "" || strings.Count(out.String(), "this one goes on: no such key") != 1 {
			t.Errorf("%s, and it could start none: %q %q, said %q", want, a, b, out.String())
		}
		if bad = nil; s.stale() != want {
			t.Errorf("%q, want %q", s.stale(), want)
		}
	}
	is("a new ultron is installed")
	is("lane.json changed")
	is("config.json changed")
	is("you asked for it")
}

func TestBoundedLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "x.log")
	for i := range 4 { // each a process that writes and dies
		l, err := openBoundedLog(path, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for j := range 40 {
			if _, err := fmt.Fprintf(l, "%d-%02d %s\n", i, j, strings.Repeat("x", 40)); err != nil {
				t.Fatal(err)
			}
		}
		l.f.Close()
	}
	now, err := os.ReadFile(path)
	was, werr := os.ReadFile(path + ".1")
	if err != nil || werr != nil || len(now) == 0 || len(now) > 1000 || len(was) == 0 || len(was) > 1000 {
		t.Fatalf("%d and %d bytes, %v %v", len(now), len(was), err, werr)
	}
	if !strings.Contains(string(now), "3-39 ") || !strings.HasSuffix(string(was), "x\n") || bytes.IndexByte(now, 0) >= 0 {
		t.Errorf("the log is %q", now)
	}
	// What a crash wrote past the bound goes with the next start.
	if err := os.WriteFile(path, bytes.Repeat([]byte("p\n"), 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := openBoundedLog(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer l.f.Close()
	if fi, _ := l.f.Stat(); fi.Size() != 0 {
		t.Errorf("%d bytes stay", fi.Size())
	}
}
