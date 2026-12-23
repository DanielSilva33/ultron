package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

var nextLine = regexp.MustCompile(`(?m)^next: (?:go run \./cmd/ultron|'[^']*/\.local/bin/ultron') (.*)$`)

// The whole way of a new person, each step the one that the step before
// names, and the way back. Only Docker and launchd are stand-ins.
func TestOnePathFromInitToUninstall(t *testing.T) {
	repo, sha := checkoutCopy(t)
	installHome(t) // keeps the Go caches out of the next home
	m, j, e := newMac(t), newJobs(t), &engine{alone: true}
	noDocker(t, e.docker)
	if err := os.RemoveAll(filepath.Join(m.user, ".config")); err != nil { // what newMac set up already
		t.Fatal(err)
	}
	for _, p := range []string{m.settings(), m.layout().Bin} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"Library/LaunchAgents", "Library/Logs", ".local/share"} {
		if err := os.MkdirAll(filepath.Join(m.user, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"version":"` + sha + `"}`)) }))
	defer srv.Close()
	brainHealthz = srv.URL
	t.Cleanup(func() { brainHealthz = "" })
	t.Chdir(repo)
	before := tree(t, m.user)
	answer(t, true)

	step := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		var err error
		switch args[0] {
		case "init":
			err = runInit(args[1:], strings.NewReader(""), false, &out)
		case "install":
			err = installCmd(t.Context(), args[1:], j.ctl, 0, &out)
		case "brain":
			err = brainCmd(t.Context(), args[1:], &out)
		case "doctor":
			err = doctorAll(t.Context(), j.ctl, &out)
		case "uninstall":
			err = uninstallCmd(t.Context(), args[1:], j.ctl, &out)
		default:
			t.Fatalf("no verb %q", args)
		}
		t.Logf("$ ultron %s\n%s", strings.Join(args, " "), out.String())
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		return out.String()
	}
	next := func(said, want string) []string {
		t.Helper()
		n := nextLine.FindAllStringSubmatch(said, -1)
		if len(n) != 1 || n[0][1] != want {
			t.Fatalf("the next command is %q, want %q, in\n%s", n, want, said)
		}
		return strings.Fields(want)
	}

	said := step("init", "--root", filepath.Join(m.user, "code"), "--host", "mac-1", "--port", strings.TrimPrefix(m.brain.URL, "http://127.0.0.1:"))
	said = step(next(said, "install")...)
	said = step(next(said, "brain up")...)
	if !slices.Contains(e.up, "ultron-brain") || !config.Exists(filepath.Join(m.layout().Root, "brain", sha, "compose.yaml")) {
		t.Fatalf("docker %+v", e)
	}
	said = step(next(said, "doctor")...)
	if strings.Contains(said, "RED") || !strings.Contains(said, "The board: ") {
		t.Fatalf("the doctor at the end:\n%s", said)
	}
	if said = step("install"); !strings.Contains(said, "it stays as it is") { // the brain is there by now
		t.Fatalf("a second install:\n%s", said)
	}
	next(said, "doctor")

	said = step("uninstall")
	if !e.clean() || len(e.volume) != 1 || len(j.loaded) != 0 {
		t.Errorf("docker %+v, launchd %v", e, j.loaded)
	}
	check := func(said string, home bool) {
		t.Helper()
		for _, p := range differ(before, tree(t, m.user)) {
			switch {
			case strings.HasPrefix(p, "Library/Application Support"): // Go's own
			case home && (p == ".config" || strings.HasPrefix(p, ".config/ultron")):
			case strings.HasPrefix(p, ".claude/settings.json.ultron-") && strings.Contains(said, filepath.Base(p)):
			default:
				t.Errorf("%s is not as it was", p)
			}
		}
	}
	check(said, true)
	said = step("uninstall", "--data", "ultron")
	if len(e.volume) != 0 || config.Exists(m.home) {
		t.Errorf("volumes %q, home there %v", e.volume, config.Exists(m.home))
	}
	if err := os.Remove(filepath.Dir(m.home)); err != nil { // the folder above, which the first init made
		t.Error(err)
	}
	check(said, false)
}

// A plan and a no sign nothing: the names stay free for another home.
func TestInstallSignsOnlyWhatItDoes(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	from := []string{"--from", filepath.Join(m.user, "nowhere")}
	answer(t, false)
	if err := installCmd(t.Context(), append(from, "--plan"), j.ctl, 0, &bytes.Buffer{}); err != nil || config.Exists(m.layout().Root) {
		t.Errorf("--plan: %v, versions folder there: %v", err, config.Exists(m.layout().Root))
	}
	if err := installCmd(t.Context(), from, j.ctl, 0, &bytes.Buffer{}); err == nil || config.Exists(m.layout().Root) {
		t.Errorf("a no: %v, versions folder there: %v", err, config.Exists(m.layout().Root))
	}
}

func TestInstallBeforeInitSaysInit(t *testing.T) {
	installHome(t)
	err := installCmd(t.Context(), nil, newJobs(t).ctl, 0, &bytes.Buffer{})
	if err == nil || !strings.HasSuffix(err.Error(), "\nnext: go run ./cmd/ultron init") {
		t.Errorf("%v", err)
	}
}

// The doctor finds in a job what the install would do to it.
func TestDoctorAsksTheInstallAboutServices(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	doctor := func() (string, error) {
		var out bytes.Buffer
		err := doctorAll(t.Context(), j.ctl, &out)
		return out.String(), err
	}
	red := func(name string, want ...string) {
		t.Helper()
		out, err := doctor()
		if err == nil || strings.Count(out, "RED ") != 1 {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		says(t, out, want...)
		if mend := out[strings.Index(out, "-> ")+3:]; !strings.HasSuffix(err.Error(), "\nnext: "+strings.TrimSpace(strings.SplitN(mend, "\n", 2)[0])) {
			t.Errorf("%s: the error does not end with the mend: %v", name, err)
		}
	}
	j.loaded["dev.ultron.agent"] = true // and its file is gone
	red("no file", "RED   agent     dev.ultron.agent is not installed, so nothing reaches the brain", " install   (in the folder")
	delete(j.loaded, "dev.ultron.agent")
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	if out, err := doctor(); err != nil || strings.Contains(out, "jobs") {
		t.Fatalf("without blocks: %v\n%s", err, out)
	}
	m.blocks(t)
	red("a block and no job", "RED   jobs      dev.ultron.index is not installed", " install   (in the folder")
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	if out, err := doctor(); err != nil || !strings.Contains(out, "wait  jobs      dev.ultron.index is loaded, dev.ultron.backup is loaded, with no good copy yet of db, notes: the next run makes it\n") {
		t.Fatalf("with both: %v\n%s", err, out)
	}
	j.loaded = map[string]bool{"dev.ultron.agent": true}
	red("both", "dev.ultron.index is not loaded, so no document gets into the search; dev.ultron.backup is not loaded, so no backup is made", "dev.ultron.index.plist', or take the `index` block out of config.json; ", "or take the `backup` block out")
	j.off, j.loaded["dev.ultron.index"] = "dev.ultron.backup", true
	red("a disabled one", "launchctl enable gui/$(id -u)/dev.ultron.backup && launchctl bootstrap ")
	j.off = ""
	red("a job that is not loaded", "RED   jobs      dev.ultron.backup is not loaded", "launchctl bootstrap gui/$(id -u) '"+m.plist("backup")+"'")
	j.loaded["dev.ultron.backup"] = true
	b, _ := os.ReadFile(m.plist("agent"))
	putFile(t, m.plist("agent"), strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1), 0o644)
	if out, err := doctor(); err != nil || !strings.Contains(out, "dev.ultron.agent is loaded, with changes made by hand\n") {
		t.Fatalf("changed by hand: %v\n%s", err, out)
	}
	// His file, not loaded: only his word starts it, as he wrote it.
	delete(j.loaded, "dev.ultron.agent")
	red("changed and not loaded", "RED   agent     dev.ultron.agent is not loaded")
	his, _ := os.ReadFile(m.plist("agent"))
	if plan, err := m.wire(t, j, false); err != nil || j.loaded["dev.ultron.agent"] {
		t.Fatalf("it started what he stopped: %v\n%s", err, plan)
	}
	if plan, err := m.wireAs(t, j, asked{start: []string{"agent"}}); err != nil || !j.loaded["dev.ultron.agent"] || !strings.Contains(plan, "somebody changed "+m.plist("agent")) {
		t.Fatalf("%v\n%s", err, plan)
	}
	if now, _ := os.ReadFile(m.plist("agent")); !bytes.Equal(now, his) {
		t.Error("the install wrote over his file")
	}
}

// A home that the install leaves alone is told so, not sent to install again.
func TestDoctorOfAHomeWithTheDefaultNames(t *testing.T) {
	m := newMac(t)
	other := filepath.Join(m.user, "other")
	if err := os.Rename(m.home, other); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ULTRON_HOME", other)
	out, err := m.doctor(t)
	if err == nil || strings.Contains(out, " install   (in the folder") {
		t.Fatalf("%v\n%s", err, out)
	}
	says(t, out, "is not the default home and has the default one's names", "a `project` of its own")
}

// Another home signed the names: its hooks, jobs, command and brain stay.
func TestUninstallOfNamesAnotherHomeSigned(t *testing.T) {
	m, j, e := installed(t)
	first := filepath.Join(m.user, "first")
	putFile(t, filepath.Join(m.layout().Root, "owner"), first+"\n", 0o644)
	if err := os.Mkdir(first, 0o700); err != nil {
		t.Fatal(err)
	}
	before := tree(t, m.user)
	if out, err := m.uninstall(t, j, "--yes"); err == nil || !strings.Contains(err.Error(), "nothing was touched: ") || !strings.Contains(err.Error(), "belongs to the Ultron home "+first) {
		t.Errorf("%v\n%s", err, out)
	}
	if d := differ(before, tree(t, m.user)); len(d) > 0 || len(j.calls) > 0 || len(e.made) != 3 {
		t.Errorf("it changed %q, launchctl %q, docker %+v", d, j.calls, e)
	}
}

// brain.volume names an empty place and the data is in another volume: the
// home has the password that opens it, so --data takes neither.
func TestUninstallDataLooksWhereTheDataIs(t *testing.T) {
	m, j, e := installed(t)
	e.data, e.volume = "old-pgdata", []string{"old-pgdata"}
	if out, err := m.uninstall(t, j, "--yes", "--data", "ultron"); err == nil || !strings.Contains(err.Error(), "nothing was touched: ") || !strings.Contains(err.Error(), "old-pgdata") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(e.made) != 3 || len(j.calls) > 0 || !config.Exists(config.PGPasswordPath(m.home)) {
		t.Fatalf("docker %+v, launchctl %q", e, j.calls)
	}
	out, err := m.uninstall(t, j, "--yes")
	if err != nil || !e.clean() || len(e.volume) != 1 {
		t.Fatalf("%v, %+v\n%s", err, e, out)
	}
	says(t, out, "old-pgdata")
	// With the containers gone, the volume's own label says it.
	if _, err := m.uninstall(t, j, "--yes", "--data", "ultron"); err == nil || !strings.Contains(err.Error(), "old-pgdata") || !config.Exists(m.home) {
		t.Fatalf("without a container: %v", err)
	}
}

// After a `brain up` and no install there is a lock to take, too.
func TestUninstallWaitsForABrainThatStarts(t *testing.T) {
	m, j, e := installed(t)
	l := m.layout()
	if err := os.RemoveAll(filepath.Join(l.Root, "versions")); err != nil {
		t.Fatal(err)
	}
	release, err := l.Hold() // as `brain up` does
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.uninstall(t, j, "--yes"); err == nil || !strings.Contains(err.Error(), "install.lock") || len(e.made) != 3 {
		t.Errorf("%v, docker %+v", err, e)
	}
	release()
	if out, err := m.uninstall(t, j, "--yes"); err != nil || config.Exists(l.Root) {
		t.Errorf("%v\n%s", err, out)
	}
}

// The volume opens only with the password it was made with: a new one would
// fail in the brain's first migration, after a long build.
func TestNoNewPasswordOverAnOldVolume(t *testing.T) {
	m := newMac(t)
	e := &engine{alone: true, volume: []string{"ultron-pgdata"}}
	noDocker(t, e.docker)
	pg := config.PGPasswordPath(m.home)
	portTaken = func(int) bool { return true } // the brain whose home is gone still runs
	const back, away = "put the file back from your backup", " brain down --data ultron-pgdata`"
	refused := func(what, said string) {
		t.Helper()
		if !strings.Contains(said, back) || !strings.Contains(said, away) || config.Exists(pg) {
			t.Errorf("%s: a new password %v, and it says\n%s", what, config.Exists(pg), said)
		}
	}
	init := func() string {
		var out bytes.Buffer
		return fmt.Sprint(runInit([]string{"--root", filepath.Join(m.user, "code"), "--port", fmt.Sprint(m.port)}, strings.NewReader(""), false, &out))
	}
	if err := os.Remove(pg); err != nil {
		t.Fatal(err)
	}
	refused("token init", fmt.Sprint(token([]string{"init"})))
	said, _ := m.doctor(t)
	refused("doctor", said)
	if err := os.RemoveAll(m.home); err != nil {
		t.Fatal(err)
	}
	refused("init", init())

	// What the sentence names leads on.
	if err := brainCmd(t.Context(), []string{"down", "--data", "ultron-pgdata"}, io.Discard); err != nil || len(e.volume) != 0 {
		t.Fatalf("%v, volumes %q", err, e.volume)
	}
	portTaken = func(int) bool { return false }
	if said := init(); said != "<nil>" || !config.Exists(pg) {
		t.Errorf("init with the volume gone: %s", said)
	}
	// Another home's volume is no reason.
	if err := os.Remove(pg); err != nil {
		t.Fatal(err)
	}
	e.volume, e.label = []string{"ultron-pgdata"}, "/Users/alice/other"
	if err := token([]string{"init"}); err != nil {
		t.Errorf("another home's volume: %v", err)
	}
}
