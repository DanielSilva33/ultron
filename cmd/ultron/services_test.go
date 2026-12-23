package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// jobs is a launchd that knows more than one label.
type jobs struct {
	loaded map[string]bool // by label
	lasts  int             // looks an ended job takes to be gone
	ending map[string]int
	calls  []string // without the looks
	fail   string   // a verb that fails
	off    string   // a disabled label
	mute   int      // what every look ends with instead
}

func newJobs(t *testing.T, loaded ...string) *jobs {
	t.Helper()
	j := &jobs{loaded: map[string]bool{}, ending: map[string]int{}}
	for _, l := range loaded {
		j.loaded[l] = true
	}
	real := waitFor
	t.Cleanup(func() { waitFor = real })
	waitFor = func(time.Duration) {}
	was := disabledJobs
	t.Cleanup(func() { disabledJobs = was })
	disabledJobs = func() (string, error) {
		list := "\tdisabled services = {\n\t\t\"dev.example.other\" => disabled\n\t\t\"dev.ultron.agent.old\" => disabled\n\t\t\"dev.ultron.backup\" => enabled\n"
		if j.off != "" {
			list += "\t\t\"" + j.off + "\" => disabled\n"
		}
		return list + "\t}\n", nil
	}
	return j
}

// exitCode is how a command ends, as launchctl's caller sees it.
func exitCode(n int) error { return exec.Command("/bin/sh", "-c", fmt.Sprint("exit ", n)).Run() }

func (j *jobs) ctl(args ...string) error {
	label := strings.TrimSuffix(filepath.Base(args[len(args)-1]), ".plist")
	if args[0] == "print" {
		if n, ok := j.ending[label]; ok {
			if j.ending[label]--; n <= 1 {
				delete(j.ending, label)
				delete(j.loaded, label)
			}
		}
		if j.mute != 0 {
			return exitCode(j.mute)
		}
		if !j.loaded[label] {
			return exitCode(113)
		}
		return nil
	}
	j.calls = append(j.calls, args[0]+" "+label)
	if j.fail == args[0] {
		return errors.New("exit status 5")
	}
	switch args[0] {
	case "bootstrap":
		if j.off == label || j.loaded[label] || !config.Exists(args[2]) {
			return errors.New("exit status 5")
		}
		j.loaded[label] = true
	case "enable":
		j.off = ""
	case "bootout":
		if j.lasts == 0 {
			delete(j.loaded, label)
		}
		j.ending[label] = j.lasts
	}
	return nil
}

func (m *mac) plist(name string) string {
	return filepath.Join(m.user, "Library", "LaunchAgents", "dev.ultron."+name+".plist")
}

func (m *mac) wire(t *testing.T, j *jobs, force bool) (plan string, err error) {
	t.Helper()
	return m.wireAs(t, j, asked{force: force})
}

func (m *mac) wireAs(t *testing.T, j *jobs, ask asked) (plan string, err error) {
	t.Helper()
	var out bytes.Buffer
	w, err := planWiring(m.home, m.user, m.layout(), j.ctl, ask)
	if err != nil {
		t.Fatal(err)
	}
	w.show(&out)
	return out.String(), w.apply(&out)
}

func (m *mac) blocks(t *testing.T) {
	t.Helper()
	u, err := config.LoadUser(m.home)
	if err != nil {
		t.Fatal(err)
	}
	u.Index, u.Backup = []byte(`{"roots":[]}`), backupBlock(m.home)
	if err := config.SaveUser(m.home, u); err != nil {
		t.Fatal(err)
	}
}

func TestServicesInstall(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	plan, err := m.wire(t, j, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dev.ultron.agent: new, ", "dev.ultron.index: not set up, config.json has no `index` block", "dev.ultron.backup: not set up, "} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not say %q:\n%s", want, plan)
		}
	}
	if want := []string{"bootstrap dev.ultron.agent"}; !slices.Equal(j.calls, want) {
		t.Fatalf("launchctl %q, want %q", j.calls, want)
	}
	b, err := os.ReadFile(m.plist("agent"))
	if err != nil || !strings.Contains(string(b), "<string>"+m.user+"/.local/bin/ultron</string>") || !strings.Contains(string(b), "<string>"+m.home+"</string>") ||
		!strings.Contains(string(b), m.user+"/Library/Logs/ultron-agent.log") || strings.Contains(string(b), "__") {
		t.Fatalf("%v\n%s", err, b)
	}
	m.blocks(t)
	if plan, err = m.wire(t, j, false); err != nil || !strings.Contains(plan, "dev.ultron.agent: runs, it stays as it is") {
		t.Fatalf("%v\n%s", err, plan)
	}
	if !j.loaded["dev.ultron.index"] || !j.loaded["dev.ultron.backup"] || len(j.calls) != 3 {
		t.Fatalf("with both blocks: %q", j.calls)
	}
	if b, _ := os.ReadFile(m.plist("backup")); !strings.Contains(string(b), ":/opt/homebrew/bin:") {
		t.Fatalf("the backup job has no PATH:\n%s", b)
	}
	// Again, with nothing to do; then one that somebody stopped.
	w, err := planWiring(m.home, m.user, m.layout(), j.ctl, asked{})
	if err != nil || w.changes() {
		t.Fatalf("a second install has something to do: %v", err)
	}
	delete(j.loaded, "dev.ultron.index")
	for off, says := range map[string]string{"": "you stopped it", "dev.ultron.index": "you disabled it"} {
		j.off, j.calls = off, nil // booted out, and as `launchctl disable` leaves it
		for _, force := range []bool{false, true} {
			if plan, err = m.wire(t, j, force); err != nil || !strings.Contains(plan, "dev.ultron.index: "+says) || !strings.Contains(plan, "--start index") || len(j.calls) > 0 {
				t.Fatalf("%v, launchctl %q\n%s", err, j.calls, plan)
			}
		}
	}
	if plan, err = m.wireAs(t, j, asked{start: []string{"index"}}); err != nil || !j.loaded["dev.ultron.index"] || j.off != "" {
		t.Fatalf("he names it: %v\n%s", err, plan)
	}
}

// An older install under another HOME wrote jobs that do not name it: launchd
// starts them in the login home. Nobody changed those plists by hand.
func TestServicesMendsAPlistWithoutItsHome(t *testing.T) {
	was := loginHome
	t.Cleanup(func() { loginHome = was })
	m, j := newMac(t), newJobs(t)
	older := func() {
		t.Helper()
		loginHome = func() string { return m.user }
		if _, err := m.wire(t, j, true); err != nil {
			t.Fatal(err)
		}
		loginHome = func() string { return "/Users/alice" }
		j.calls = nil
	}
	named := func() bool {
		b, _ := os.ReadFile(m.plist("agent"))
		return strings.Contains(string(b), "<key>HOME</key>\n\t\t<string>"+m.user+"</string>")
	}
	older()
	h := &health{home: m.home, userHome: m.user, layout: m.layout(), launchctl: j.ctl}
	if _, f := h.service(0, "nothing arrives"); f == nil || !strings.Contains(f.what, "dev.ultron.agent does not name this home") {
		t.Errorf("doctor: %+v", f)
	}
	if out, err := m.uninstall(t, j, "--plan"); err != nil || !strings.Contains(out, "dev.ultron.agent") || strings.Contains(out, "somebody changed") {
		t.Errorf("uninstall: %v\n%s", err, out)
	}
	j.calls = nil
	plan, err := m.wire(t, j, false)
	if err != nil || !named() || !j.loaded["dev.ultron.agent"] || len(j.calls) == 0 || !strings.Contains(plan, "dev.ultron.agent: "+m.plist("agent")+" does not name this home") || strings.Contains(plan, "somebody changed") {
		t.Fatalf("one that runs: %v, launchctl %q\n%s", err, j.calls, plan)
	}
	older()
	delete(j.loaded, "dev.ultron.agent")
	if plan, err = m.wire(t, j, false); err != nil || !named() || len(j.calls) > 0 || !strings.Contains(plan, "you stopped it, it stays off") || strings.Contains(strings.ToLower(plan), "somebody changed") {
		t.Fatalf("one he stopped: %v, launchctl %q\n%s", err, j.calls, plan)
	}
	older()
	b, _ := os.ReadFile(m.plist("agent"))
	his := strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1)
	putFile(t, m.plist("agent"), his, 0o644)
	j.loaded["dev.ultron.agent"] = true
	if plan, err = m.wire(t, j, false); err != nil || named() || len(j.calls) > 0 || !strings.Contains(plan, "somebody changed "+m.plist("agent")) {
		t.Fatalf("one he changed too: %v, launchctl %q\n%s", err, j.calls, plan)
	}
}

// His file and his stop are two things: --force writes the file only.
func TestServicesStoppedByHand(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	j.off = "dev.ultron.agent"
	if plan, err := m.wire(t, j, false); err != nil || !strings.Contains(plan, "dev.ultron.agent: you disabled it") || len(j.calls) > 0 || config.Exists(m.plist("agent")) {
		t.Fatalf("disabled before the first install: %v, launchctl %q\n%s", err, j.calls, plan)
	}
	if plan, err := m.wireAs(t, j, asked{start: []string{"agent"}}); err != nil || !j.loaded["dev.ultron.agent"] {
		t.Fatalf("he names it: %v\n%s", err, plan)
	}
	b, _ := os.ReadFile(m.plist("agent"))
	putFile(t, m.plist("agent"), strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1), 0o644)
	delete(j.loaded, "dev.ultron.agent")
	j.calls = nil
	plan, err := m.wire(t, j, true)
	if now, _ := os.ReadFile(m.plist("agent")); err != nil || !bytes.Equal(now, b) || len(j.calls) > 0 || !strings.Contains(plan, "you stopped it") {
		t.Fatalf("--force: %v, launchctl %q\n%s", err, j.calls, plan)
	}
	// Disabled while it runs: launchd would not take it back.
	putFile(t, m.plist("agent"), strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1), 0o644)
	j.loaded["dev.ultron.agent"], j.off, j.calls = true, "dev.ultron.agent", nil
	if plan, err := m.wire(t, j, true); err != nil || !slices.Equal(j.calls, []string{"bootout dev.ultron.agent"}) || !strings.Contains(plan, "you disabled it") {
		t.Fatalf("--force of a disabled one: %v, launchctl %q\n%s", err, j.calls, plan)
	}
}

// A list that cannot be read is no leave to enable what he disabled.
func TestServicesDisabledUnread(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	disabledJobs = func() (string, error) { return "", exitCode(1) }
	j.off = "dev.ultron.agent"
	if _, err := m.wire(t, j, false); err == nil || !strings.Contains(err.Error(), "--start agent") || j.off == "" {
		t.Fatalf("%v, launchctl %q", err, j.calls)
	}
}

// One that runs may still be disabled: unread is no "it stays as it is" for
// the one he names.
func TestServicesStartWithTheDisabledListUnread(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	disabledJobs = func() (string, error) { return "", exitCode(1) }
	j.off, j.calls = "dev.ultron.agent", nil
	if plan, err := m.wire(t, j, false); err != nil || len(j.calls) > 0 {
		t.Fatalf("nobody names it: %v, launchctl %q\n%s", err, j.calls, plan)
	}
	plan, err := m.wireAs(t, j, asked{start: []string{"agent"}})
	if err != nil || !slices.Equal(j.calls, []string{"enable dev.ultron.agent"}) || j.off != "" {
		t.Fatalf("%v, launchctl %q\n%s", err, j.calls, plan)
	}
	says(t, plan, "launchctl does not say whether you disabled it", "it is enabled")
}

// Only 113 says that launchd does not have a job.
func TestServicesLaunchdDoesNotSay(t *testing.T) {
	m, j, _ := installed(t)
	before := tree(t, m.user)
	j.mute = 125
	plan, err := m.wire(t, j, true)
	if err != nil || !strings.Contains(plan, "dev.ultron.agent: launchctl does not say whether it runs") || len(j.calls) > 0 {
		t.Fatalf("%v, launchctl %q\n%s", err, j.calls, plan)
	}
	if d := differ(before, tree(t, m.user)); len(d) > 0 {
		t.Fatalf("it changed %q", d)
	}
	out, err := m.uninstall(t, j, "--yes")
	if err == nil {
		t.Fatalf("no error\n%s", out)
	}
	says(t, err.Error(), "launchctl does not say whether dev.ultron.agent runs", "dev.ultron.lane.demo-app")
	if !config.Exists(m.plist("agent")) || !config.Exists(m.plist("lane.demo-app")) {
		t.Error("the file of a job that may run is gone")
	}
}

// Comments and blank space are not an edit: the first jobs were made with sed
// from templates with other comments.
func TestServicesChangedByHand(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.plist("agent"))
	mine := string(b)
	putFile(t, m.plist("agent"), strings.ReplaceAll(strings.Replace(mine, "<!--", "<!-- older words", 1), "\t", "  "), 0o644)
	if plan, err := m.wire(t, j, true); err != nil || !strings.Contains(plan, "dev.ultron.agent: runs, ") {
		t.Fatalf("%v\n%s", err, plan)
	}
	his := strings.Replace(mine, "<integer>5</integer>", "<integer>12</integer>", 1)
	putFile(t, m.plist("agent"), his, 0o644)
	j.calls = nil
	plan, err := m.wire(t, j, false)
	if b, _ = os.ReadFile(m.plist("agent")); err != nil || string(b) != his || len(j.calls) > 0 || !strings.Contains(plan, "dev.ultron.agent: somebody changed "+m.plist("agent")) || !strings.Contains(plan, "--force") {
		t.Fatalf("%v, launchctl %q\n%s", err, j.calls, plan)
	}
	j.lasts = 3
	if plan, err = m.wire(t, j, true); err != nil || !strings.Contains(plan, "is written again") {
		t.Fatalf("%v\n%s", err, plan)
	}
	if b, _ = os.ReadFile(m.plist("agent")); string(b) != mine || !j.loaded["dev.ultron.agent"] ||
		!slices.Equal(j.calls, []string{"bootout dev.ultron.agent", "bootstrap dev.ultron.agent"}) {
		t.Fatalf("launchctl %q\n%s", j.calls, b)
	}
}

// The backup job of an older install is written again, one changed by hand is not.
func TestServicesRenewsTheBackupJob(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	was := loginHome
	t.Cleanup(func() { loginHome = was })
	loginHome = func() string { return m.user }
	withBackup(t, m.home)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.plist("backup"))
	now := string(b)
	const flag = "\t\t<key>ULTRON_BACKUP_IF_DUE</key>\n\t\t<string>1</string>\n"
	if !strings.Contains(now, flag) || !strings.Contains(now, "<key>RunAtLoad</key>\n\t<true/>") {
		t.Fatalf("no run at a login:\n%s", now)
	}
	old := strings.Replace(strings.Replace(now, flag, "", 1), "<true/>\n\t<key>LowPriorityIO", "<false/>\n\t<key>LowPriorityIO", 1)
	if strings.Count(old, "<false/>") != 1 {
		t.Fatalf("not the old job:\n%s", old)
	}
	his := strings.Replace(old, "21600", "86400", 1)
	putFile(t, m.plist("backup"), his, 0o644)
	plan, err := m.wire(t, j, false)
	if b, _ = os.ReadFile(m.plist("backup")); err != nil || string(b) != his || !strings.Contains(plan, "somebody changed "+m.plist("backup")) {
		t.Fatalf("%v\n%s", err, plan)
	}
	out, _ := m.doctor(t)
	says(t, out, "dev.ultron.backup is loaded, with changes made by hand")
	putFile(t, m.plist("backup"), old, 0o644)
	out, err = m.doctor(t)
	if err != nil {
		t.Error(err)
	}
	says(t, out, "warn  jobs      dev.ultron.backup is loaded, of an older install", "install")
	j.calls, j.loaded["dev.ultron.backup"] = nil, true
	plan, err = m.wire(t, j, false)
	if b, _ = os.ReadFile(m.plist("backup")); err != nil || string(b) != now || !strings.Contains(plan, "of an older install") ||
		!slices.Equal(j.calls, []string{"bootout dev.ultron.backup", "bootstrap dev.ultron.backup"}) {
		t.Fatalf("%v, launchctl %q\n%s\n%s", err, j.calls, plan, b)
	}
	// One that names no HOME either starts in the login's: that is the fault to tell.
	loginHome = func() string { return "/Users/alice" }
	putFile(t, m.plist("backup"), old, 0o644)
	h := &health{home: m.home, userHome: m.user, layout: m.layout(), launchctl: j.ctl}
	if _, f := h.service(2, "no backup is made"); f == nil || !strings.Contains(f.what, "dev.ultron.backup does not name this home") {
		t.Errorf("doctor: %+v", f)
	}
	if plan, err = m.wire(t, j, false); err != nil || !strings.Contains(plan, "dev.ultron.backup: "+m.plist("backup")+" does not name this home") {
		t.Errorf("%v\n%s", err, plan)
	}
	if b, _ = os.ReadFile(m.plist("backup")); !strings.Contains(string(b), flag) || !strings.Contains(string(b), "<key>HOME</key>") {
		t.Errorf("not written again:\n%s", b)
	}
}

// Going back moves the binary and leaves the plists, and an older binary
// refuses a flag it does not know: no backup, and no word of it.
func TestAnOlderBinaryTakesTheBackupJob(t *testing.T) {
	_, rest, _ := strings.Cut(launchd.Backup, "<key>ProgramArguments</key>")
	args, _, _ := strings.Cut(rest, "</array>")
	var got []string
	for _, a := range regexp.MustCompile(`<string>(.*?)</string>`).FindAllStringSubmatch(args, -1) {
		got = append(got, a[1])
	}
	if !slices.Equal(got, []string{"__ULTRON_BIN__", "backup", "run"}) {
		t.Errorf("the job starts %q", got)
	}
}

// The hooks do not wait for a job that launchd refuses, and the error names it.
func TestServicesThatDoNotStart(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	putFile(t, m.settings(), "{}", 0o600)
	j.fail = "bootstrap"
	if _, err := m.wire(t, j, false); err == nil || !strings.Contains(err.Error(), "dev.ultron.agent") {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(m.settingsText(t), "ultron") {
		t.Fatal("no hook")
	}
}

func TestServicesOfASecondHome(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(m.plist("agent"))
	m2 := *m
	m2.home = filepath.Join(m.user, "demo")
	if err := config.SaveUser(m2.home, config.User{Version: 1, Roots: []string{m.user}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: "telemetry",
		Brain: []byte(`{"project":"demo","subnet":"10.221.0.16/28","port":7943,"postgres_port":5543}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(m.plist("agent")), "dev.ultron-demo.agent.plist"))
	if after, _ := os.ReadFile(m.plist("agent")); !bytes.Equal(first, after) || !j.loaded["dev.ultron-demo.agent"] || !strings.Contains(string(b), "<string>"+m2.home+"</string>") {
		t.Fatalf("launchctl %q\n%s", j.calls, b)
	}
}

// The job files of two homes, and the manual's lines about them in the shell
// of a second one: they name the default home's job, or the one they are told
// by name, and never the one's file with the other's home in it.
func TestReadmeServicesKeepTheHomesApart(t *testing.T) {
	var manual []byte
	for _, name := range []string{"operations", "memory"} { // the agent and the backup, the indexer
		b, err := os.ReadFile("../../docs/" + name + ".md")
		if err != nil {
			t.Fatal(err)
		}
		manual = append(manual, b...)
	}
	m, j := newMac(t), newJobs(t)
	m.blocks(t)
	second := *m
	second.home = filepath.Join(m.user, "trial")
	u, err := config.LoadUser(m.home)
	if err != nil {
		t.Fatal(err)
	}
	u.Brain = []byte(`{"project":"trial","subnet":"10.221.0.16/28","port":7943,"postgres_port":5543}`)
	if err := config.SaveUser(second.home, u); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		m    *mac
		slug string
	}{{m, "ultron"}, {&second, "ultron-trial"}} {
		w, err := planWiring(c.m.home, c.m.user, install.DefaultLayout(c.m.user, placeOf(c.m.home).Slug()), j.ctl, asked{})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.apply(&bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		for _, service := range []string{"agent", "index", "backup"} {
			label := "dev." + c.slug + "." + service
			file := filepath.Join(m.user, "Library", "LaunchAgents", label+".plist")
			plist, err := os.ReadFile(file)
			if err != nil || !j.loaded[label] {
				t.Errorf("%s: loaded %v, %v", label, j.loaded[label], err)
				continue
			}
			for _, want := range []string{"<string>" + label + "</string>", "<string>" + c.m.home + "</string>", "/.local/bin/" + c.slug + "</string>"} {
				if !strings.Contains(string(plist), want) {
					t.Errorf("%s: the plist has no %s", label, want)
				}
			}
			// The manual: how it stops, its log, and what another home changes.
			says := regexp.MustCompile("(?m)^- stop: `(launchctl bootout .*\\." + service + ")`\n- log: `(.*)`\n\nIn another home, `ultron-<project>` stands for `ultron` in these names\\.$").FindStringSubmatch(string(manual))
			if says == nil {
				t.Fatalf("docs/ does not say how the %s stops", service)
			}
			cmd := exec.Command("/bin/sh", "-ec", "echo "+strings.ReplaceAll(says[1]+" "+says[2], "ultron", c.slug))
			cmd.Env = []string{"HOME=" + m.user, "PATH=/usr/bin:/bin", "ULTRON_HOME=" + second.home}
			out, err := cmd.CombinedOutput()
			want := "launchctl bootout " + guiDomain() + "/" + label + " " + filepath.Join(m.user, "Library", "Logs", c.slug+"-"+service+".log")
			if err != nil || strings.TrimSpace(string(out)) != want || !strings.Contains(string(plist), strings.Fields(want)[3]) {
				t.Errorf("docs/ says %s, want %s (%v)", out, want, err)
			}
		}
	}
}

// What he took out by hand stays out, also when it is all of it, and is no
// question that would stop an update with no terminal.
func TestInstallKeepsOutWhatHeTookOut(t *testing.T) {
	m, j, _ := installed(t)
	settings := "{\n  \"model\": \"opus\"\n}\n"
	putFile(t, m.settings(), settings, 0o600)
	if err := os.Remove(m.plist("backup")); err != nil {
		t.Fatal(err)
	}
	delete(j.loaded, "dev.ultron.backup")
	for range 2 { // the update after this one knows it too
		w, err := planWiring(m.home, m.user, m.layout(), j.ctl, asked{})
		if err != nil || w.changes() {
			t.Fatalf("it asks: %v", err)
		}
		plan, err := m.wire(t, j, true)
		if b, _ := os.ReadFile(m.settings()); err != nil || string(b) != settings || config.Exists(m.plist("backup")) || len(j.calls) > 0 {
			t.Fatalf("it came back: %v, launchctl %q\n%s", err, j.calls, plan)
		}
		says(t, plan, "somebody took every entry out", "--all-hooks adds them", "dev.ultron.backup: you took", "--start backup")
	}
	out, err := m.doctor(t)
	if err == nil {
		t.Fatalf("the doctor is green\n%s", out)
	}
	says(t, out, "Claude Code does not call ultron\n", "install --all-hooks", "dev.ultron.backup has no plist", "install --start backup")
	plan, err := m.wireAs(t, j, asked{allHooks: true, start: []string{"backup"}})
	if b, _ := os.ReadFile(m.settings()); err != nil || !strings.Contains(string(b), "PostCompact") || !j.loaded["dev.ultron.backup"] {
		t.Fatalf("he asks for them: %v\n%s", err, plan)
	}
	// Without settings.json at all it is the same choice.
	if err := os.Remove(m.settings()); err != nil {
		t.Fatal(err)
	}
	if plan, err := m.wire(t, j, false); err != nil || config.Exists(m.settings()) || !strings.Contains(plan, "somebody took every entry out") {
		t.Fatalf("no settings.json: %v\n%s", err, plan)
	}
}

// What never went in was not taken out: a first install that failed half way,
// a block that is new, one that was away meanwhile.
func TestInstallPutsInWhatNeverWas(t *testing.T) {
	m, j, _ := installed(t)
	if err := errors.Join(os.RemoveAll(m.layout().Root+"/placed"), os.Remove(m.plist("agent"))); err != nil {
		t.Fatal(err)
	}
	putFile(t, m.settings(), "{}\n", 0o600)
	delete(j.loaded, "dev.ultron.agent")
	if plan, err := m.wire(t, j, false); err != nil || !strings.Contains(plan, "hooks: 12 entries go into") || !j.loaded["dev.ultron.agent"] {
		t.Fatalf("no install put them in: %v\n%s", err, plan)
	}
	u, err := config.LoadUser(m.home)
	if err != nil {
		t.Fatal(err)
	}
	was := u.Backup
	u.Backup = nil
	if err := errors.Join(config.SaveUser(m.home, u), os.Remove(m.plist("backup"))); err != nil {
		t.Fatal(err)
	}
	delete(j.loaded, "dev.ultron.backup")
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	u.Backup = was
	if err := config.SaveUser(m.home, u); err != nil {
		t.Fatal(err)
	}
	if plan, err := m.wire(t, j, false); err != nil || !j.loaded["dev.ultron.backup"] {
		t.Fatalf("the block went and came back: %v\n%s", err, plan)
	}
}

// What an install could not look at keeps its note: when it can again, what he
// took out stays out.
func TestInstallKeepsTheNoteOfWhatItDidNotSee(t *testing.T) {
	for name, c := range map[string]struct {
		hide func(*testing.T, *mac, *jobs) (mend func())
		says string
	}{
		"an unknown key in config.json": {func(t *testing.T, m *mac, _ *jobs) func() {
			b, err := os.ReadFile(config.ConfigPath(m.home))
			if err != nil {
				t.Fatal(err)
			}
			putFile(t, config.ConfigPath(m.home), strings.Replace(string(b), "{", `{"colour":"red",`, 1), 0o600)
			return func() { putFile(t, config.ConfigPath(m.home), string(b), 0o600) }
		}, "dev.ultron.backup: not looked at"},
		"a launchctl that does not say": {func(_ *testing.T, _ *mac, j *jobs) func() {
			j.mute = 125
			return func() { j.mute = 0 }
		}, "dev.ultron.backup: launchctl does not say"},
		"a job disabled too": {func(_ *testing.T, _ *mac, j *jobs) func() {
			j.off = "dev.ultron.backup"
			return func() { j.off = "" }
		}, "dev.ultron.backup: you disabled it"},
		"~/.claude away": {func(t *testing.T, m *mac, _ *jobs) func() {
			dir := filepath.Dir(m.settings())
			if err := os.Rename(dir, dir+".away"); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Rename(dir+".away", dir); err != nil {
					t.Fatal(err)
				}
			}
		}, "run install --all-hooks"},
	} {
		t.Run(name, func(t *testing.T) {
			m, j, _ := installed(t)
			const none = "{\n  \"model\": \"opus\"\n}\n"
			putFile(t, m.settings(), none, 0o600)
			if err := os.Remove(m.plist("backup")); err != nil {
				t.Fatal(err)
			}
			delete(j.loaded, "dev.ultron.backup")
			mend := c.hide(t, m, j)
			plan, err := m.wire(t, j, false)
			if err != nil {
				t.Fatal(err)
			}
			says(t, plan, c.says)
			mend()
			plan, err = m.wire(t, j, false)
			if b, _ := os.ReadFile(m.settings()); err != nil || string(b) != none || config.Exists(m.plist("backup")) || len(j.calls) > 0 {
				t.Fatalf("it came back: %v, launchctl %q\n%s", err, j.calls, plan)
			}
		})
	}
}

// A note with no install beside it is an old one's: the next is a first one.
func TestInstallTakesNoNoteOfAnInstallThatIsGone(t *testing.T) {
	m, j, _ := installed(t)
	if err := errors.Join(os.Remove(m.layout().Bin), os.Remove(m.plist("agent")), os.Remove(m.plist("backup"))); err != nil {
		t.Fatal(err)
	}
	putFile(t, m.settings(), "{}\n", 0o600)
	clear(j.loaded)
	plan, err := m.wire(t, j, false)
	if err != nil || !j.loaded["dev.ultron.agent"] || !j.loaded["dev.ultron.backup"] {
		t.Fatalf("%v, launchctl %q\n%s", err, j.calls, plan)
	}
	says(t, plan, "hooks: 12 entries go into", "dev.ultron.backup: new")
}

// Disabled while it runs, the next login leaves it out: to name it enables it.
func TestServicesStartOfADisabledOneThatRuns(t *testing.T) {
	m, j := newMac(t), newJobs(t)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.plist("agent"))
	for name, text := range map[string]string{"as installed": string(b), "changed by hand": strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1)} {
		putFile(t, m.plist("agent"), text, 0o644)
		j.off, j.calls = "dev.ultron.agent", nil
		if _, err := m.wire(t, j, false); err != nil || len(j.calls) > 0 {
			t.Fatalf("%s, nobody names it: %v, launchctl %q", name, err, j.calls)
		}
		ask := asked{start: []string{"agent"}}
		if w, err := planWiring(m.home, m.user, m.layout(), j.ctl, ask); err != nil || !w.changes() {
			t.Fatalf("%s: it is no change: %v", name, err)
		}
		plan, err := m.wireAs(t, j, ask)
		if now, _ := os.ReadFile(m.plist("agent")); err != nil || string(now) != text || !slices.Equal(j.calls, []string{"enable dev.ultron.agent"}) || !strings.Contains(plan, "it is enabled") {
			t.Fatalf("%s: %v, launchctl %q\n%s", name, err, j.calls, plan)
		}
		j.off, j.calls, j.fail = "dev.ultron.agent", nil, "enable"
		if _, err := m.wireAs(t, j, ask); err == nil || !strings.Contains(err.Error(), "launchctl enable") {
			t.Fatalf("%s, launchd refuses: %v", name, err)
		}
		j.fail = ""
	}
}

// launchd starts a job in the login home, whatever HOME the install had: the
// agent then reads another home's transcripts than the hooks were put in.
func TestServicesOfAnotherLoginHome(t *testing.T) {
	was := loginHome
	t.Cleanup(func() { loginHome = was })
	_ = newJobs(t)
	home, user := t.TempDir(), t.TempDir()
	l := install.DefaultLayout(user, "ultron")
	plists := func(login string) (all []string) {
		t.Helper()
		loginHome = func() string { return login }
		js, err := planServices(home, user, l, newJobs(t).ctl, asked{})
		if err != nil || len(js) != len(jobNames) {
			t.Fatalf("planServices: %d jobs, %v", len(js), err)
		}
		for _, j := range js {
			all = append(all, string(j.want))
		}
		return all
	}
	const key = "<key>HOME</key>"
	for i, p := range plists("/Users/alice") {
		if want := key + "\n\t\t<string>" + user + "</string>"; strings.Count(p, want) != 1 {
			t.Errorf("%s: the job of an install under another HOME starts without that HOME:\n%s", jobNames[i], p)
		}
	}
	for _, login := range []string{user, ""} { // "" is a login home nobody knows
		for i, p := range plists(login) {
			if strings.Contains(p, key) {
				t.Errorf("%s, login home %q: the plist of an ordinary install changed", jobNames[i], login)
			}
		}
	}
}
