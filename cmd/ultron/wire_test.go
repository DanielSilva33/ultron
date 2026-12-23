package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

func (m *mac) layout() install.Layout { return install.DefaultLayout(m.user, placeOf(m.home).Slug()) }

func (m *mac) settingsText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(m.settings())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// answer stands in for the person at the terminal; it counts the questions.
func answer(t *testing.T, yes bool) *int {
	t.Helper()
	real, n := confirm, 0
	t.Cleanup(func() { confirm = real })
	confirm = func(context.Context, io.Writer, string) (bool, error) {
		n++
		if !yes {
			return false, errors.New("nothing was changed")
		}
		return true, nil
	}
	return &n
}

func TestWiringHooks(t *testing.T) {
	m := newMac(t)
	const his = "{\n  \"model\": \"opus\"\n}\n"
	putFile(t, m.settings(), his, 0o600)
	w, err := planWiring(m.home, m.user, m.layout(), newJobs(t, "dev.ultron.agent").ctl, asked{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w.show(&out)
	for _, want := range []string{"12 entries go into " + m.settings(), "SessionStart, SessionEnd, ", `"$HOME/.local/bin/ultron" hook`, "settings.json.ultron-"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the plan does not say %q:\n%s", want, out.String())
		}
	}
	if !w.changes() || m.settingsText(t) != his {
		t.Fatal("a plan that says nothing changes, or changed something")
	}
	if err := w.apply(&out); err != nil {
		t.Fatal(err)
	}
	if said, err := m.doctor(t); err != nil || !strings.Contains(said, "calls ultron on 12 events") {
		t.Fatalf("the doctor does not see them: %v\n%s", err, said)
	}
	if w, err = planWiring(m.home, m.user, m.layout(), newJobs(t, "dev.ultron.agent").ctl, asked{}); err != nil || w.changes() {
		t.Fatalf("a second install has something to do: %v", err)
	}
}

func TestWiringLeavesAlone(t *testing.T) {
	m := newMac(t)
	if err := os.RemoveAll(filepath.Dir(m.settings())); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w, err := planWiring(m.home, m.user, m.layout(), newJobs(t, "dev.ultron.agent").ctl, asked{})
	if err != nil || w.edit != nil {
		t.Fatalf("no Claude Code: %v", err)
	}
	if w.show(&out); !strings.Contains(out.String(), "Start Claude Code once") || config.Exists(filepath.Dir(m.settings())) {
		t.Fatalf("no Claude Code: %s", out.String())
	}
	other := filepath.Join(m.user, "other") // with the first home's names
	out.Reset()
	if w, err = planWiring(other, m.user, m.layout(), newJobs(t, "dev.ultron.agent").ctl, asked{}); err != nil || w.changes() {
		t.Fatalf("a home without names of its own: %v", err)
	}
	if w.show(&out); !strings.Contains(out.String(), "left alone") {
		t.Fatalf("a home without names of its own: %s", out.String())
	}
}

// An entry that a complete install lacks is his no, or one that is new in this
// version: it is offered, and an unattended update does not wait for it.
func TestInstallLeavesOutWhatAnEarlierOneLacks(t *testing.T) {
	m, j, _ := installed(t)
	all := m.settingsText(t)
	i := strings.Index(all, "\"PostCompact\"")
	if i < 0 {
		t.Fatal(all)
	}
	putFile(t, m.settings(), all[:i]+strings.Replace(all[i:], "PostCompact", "HisOwnKey", 1), 0o600)
	delete(j.loaded, "dev.ultron.index")
	his := m.settingsText(t)
	real := confirm // no terminal, as in a script
	t.Cleanup(func() { confirm = real })
	questions := 0
	confirm = func(context.Context, io.Writer, string) (bool, error) {
		questions++
		return false, errors.New("nobody is there")
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := installCmd(t.Context(), append(args, "--from", filepath.Join(m.user, "nowhere")), j.ctl, 0, &out)
		return out.String(), err
	}
	for _, args := range [][]string{{"--watch", "30m"}, {"--yes"}} {
		out, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), "nowhere") || questions != 0 {
			t.Fatalf("%q did not go on to the build: %v, %d questions\n%s", args, err, questions, out)
		}
		says(t, out, "hooks: left out, as the install before this one did: PostCompact. --all-hooks adds", "dev.ultron.index: you stopped it")
	}
	// A link refuses an edit, and there is none to make.
	if err := errors.Join(os.Rename(m.settings(), m.settings()+".his"), os.Symlink(m.settings()+".his", m.settings())); err != nil {
		t.Fatal(err)
	}
	if out, err := run("--watch", "30m"); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("a link stops an update with nothing to write: %v\n%s", err, out)
	}
	if err := os.Rename(m.settings()+".his", m.settings()); err != nil {
		t.Fatal(err)
	}
	if out, err := run("--all-hooks"); err == nil || questions != 1 || !strings.Contains(out, "1 entries go into") {
		t.Fatalf("--all-hooks: %v, %d questions\n%s", err, questions, out)
	}
	if out, err := m.wire(t, j, false); err != nil || m.settingsText(t) != his {
		t.Fatalf("added without his word: %v\n%s", err, out)
	}
	if out, _ := m.doctor(t); !strings.Contains(out, " install --all-hooks ") {
		t.Errorf("the doctor names an install that leaves it out\n%s", out)
	}
	if out, err := m.wireAs(t, j, asked{allHooks: true}); err != nil || !strings.Contains(m.settingsText(t), "PostCompact") {
		t.Fatalf("--all-hooks: %v\n%s", err, out)
	}
}

// Entries by hand and no install yet: the first one is whole.
func TestFirstInstallCompletesTheHooks(t *testing.T) {
	m := newMac(t)
	putFile(t, m.settings(), `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "ultron hook"}]}]}}`, 0o600)
	if out, err := m.wire(t, newJobs(t, "dev.ultron.agent"), false); err != nil || !strings.Contains(out, "11 entries go into") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The question, the refusals and --plan come before the build: --from names
// no repository, so a build would say so.
func TestInstallAsksBeforeItBuilds(t *testing.T) {
	m := newMac(t)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := installCmd(t.Context(), append(args, "--from", filepath.Join(m.user, "nowhere")), func(...string) error { return nil }, 0, &out)
		return out.String(), err
	}
	putFile(t, m.settings(), `{"a": 1}`, 0o600)
	n := answer(t, false)
	if out, err := run("--plan"); err != nil || *n != 0 || !strings.Contains(out, "12 entries go into") {
		t.Fatalf("--plan: %v, %d questions\n%s", err, *n, out)
	}
	if out, err := run(); err == nil || err.Error() != "nothing was changed" || *n != 1 || !strings.Contains(out, "12 entries go into") {
		t.Fatalf("a no: %v, %d questions\n%s", err, *n, out)
	}
	if _, err := run("--yes"); err == nil || *n != 1 || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("--yes: %v, %d questions", err, *n)
	}
	if got := m.settingsText(t); got != `{"a": 1}` {
		t.Fatalf("a build that failed wired %s", got)
	}
	putFile(t, m.settings(), "{\n // mine\n}", 0o600)
	if _, err := run("--yes"); err == nil || !strings.Contains(err.Error(), "comment") {
		t.Fatalf("comments: %v", err)
	}
}
