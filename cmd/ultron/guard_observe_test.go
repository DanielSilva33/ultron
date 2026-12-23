package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
)

// Beside the live guard it may never stop a call nor say a word, whatever
// is wrong with its rules, its home or its disk.
func TestGuardObserveNeverBlocks(t *testing.T) {
	root, home := guardRoot(t), t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	approveRules(t, root)
	file := filepath.Join(home, guard.ObservedName)
	observe := func(what, payload string, args ...string) {
		t.Helper()
		if code, out, errOut := runGuard(payload, append([]string{"observe"}, args...)...); code != 0 || out+errOut != "" {
			t.Errorf("%s: %d %q %q", what, code, out, errOut)
		}
	}
	lines := func() []string {
		b, _ := os.ReadFile(file)
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	observe("harmless", harmless)
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], `,"called":true,"asked":0,"refused":0}`) {
		t.Errorf("the first call of a day left %q", got)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	refusedCall := `{"tool_name":"Bash","session_id":"s-1","tool_input":{"command":"vercel deploy --meta swordfish"}}`
	observe("refused", refusedCall)
	observe("refused again", refusedCall)
	observe("a write", `{"tool_name":"Write","session_id":"no good","tool_input":{"file_path":"/tmp/swordfish/.env"}}`)
	got := lines()
	want := regexp.MustCompile(`^\{"ts":"20[^"]+Z","tool":"Bash","rules":"project","rule":"the \{cmd\} CLI acts on production\.[^"]*","call":"[0-9a-f]{32}","session":"s-1"\}$`)
	if len(got) != 3 || !want.MatchString(got[0]) {
		t.Fatalf("%q", got)
	}
	call := regexp.MustCompile(`"call":"[^"]+"`)
	if call.FindString(got[0]) != call.FindString(got[1]) || call.FindString(got[0]) == call.FindString(got[2]) {
		t.Errorf("the hash does not tell calls apart: %q", got)
	}
	if !strings.Contains(got[2], `"rule":"env files are never written`) || !strings.Contains(got[2], `"session":"?"`) {
		t.Errorf("a write: %q", got[2])
	}
	if all := strings.Join(got, ""); strings.Contains(all, "swordfish") || strings.Contains(all, "deploy") {
		t.Errorf("a word of a command: %q", all)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}

	observe("no payload", "")
	observe("an unknown flag", harmless, "--nope")
	rules := filepath.Join(root, ".claude", "guard.json")
	if err := os.WriteFile(rules, []byte(`{"version": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	approveRules(t, root)
	observe("broken rules", harmless)
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	observe("no project folder", harmless)
	if got = lines(); len(got) != 7 {
		t.Fatalf("%d lines: %q", len(got), got)
	}
	if _, asked, denied, err := guard.LastBeat(home); err != nil || asked != 8 || denied != 7 {
		t.Errorf("%d asked, %d refused, %v", asked, denied, err)
	}
	for i, rule := range []string{"the hook payload cannot be read: {}", "the rules cannot be used: {}", "the rules cannot be used: {}", "the rules cannot be used: {}"} {
		if !strings.Contains(got[3+i], `"rules":"`+[]string{"project", "none", "none", "none"}[i]+`","rule":"`+rule+`"`) {
			t.Errorf("line %d: %q lacks %q", 3+i, got[3+i], rule)
		}
	}

	t.Setenv("CLAUDE_PROJECT_DIR", root)
	t.Setenv("ULTRON_HOME", filepath.Join(home, "gone"))
	observe("no home", refusedCall)
	if _, err := os.Stat(filepath.Join(home, "gone")); err == nil {
		t.Error("it made a home")
	}
	t.Setenv("ULTRON_HOME", "relative")
	observe("a bad home", refusedCall)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil { // where the file should be, as unwritable as a full disk
		t.Fatal(err)
	}
	t.Setenv("ULTRON_HOME", home)
	observe("no file", refusedCall)
}

// A project whose rules file is gone is judged by the general rules, and the
// line says so; a file named on the command line that is gone is not approved.
func TestGuardObserveSaysWhoseRules(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	const refusedByAll = `{"tool_name":"Bash","tool_input":{"command":"cat .env"}}`
	runGuard(refusedByAll, "observe")
	runGuard(refusedByAll, "observe", "--rules", filepath.Join(root, "gone.json"))
	b, _ := os.ReadFile(filepath.Join(home, guard.ObservedName))
	if l := strings.Split(string(b), "\n"); len(l) != 4 || !strings.Contains(l[1], `"rules":"general"`) || !strings.Contains(l[2], `"rules":"unapproved"`) {
		t.Errorf("%q", l)
	}
}

// What stands in place of the key or the log is left alone, and not waited for.
func TestGuardObserveDoesNotWaitForAPipe(t *testing.T) {
	guardRoot(t)
	for _, name := range []string{"guard-observed.key", guard.ObservedName} {
		home := t.TempDir()
		t.Setenv("ULTRON_HOME", home)
		if err := syscall.Mkfifo(filepath.Join(home, name), 0o600); err != nil {
			t.Fatal(err)
		}
		begun := time.Now()
		if code, out, errOut := runGuard(refused, "observe"); code != 0 || out+errOut != "" || time.Since(begun) > 2*time.Second {
			t.Errorf("%s: %d %q after %v", name, code, out+errOut, time.Since(begun))
		}
		if fi, err := os.Lstat(filepath.Join(home, name)); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
			t.Errorf("%s was replaced", name)
		}
	}
}

// The hook line of docs/install.md, word for word, beside binaries that cannot
// observe: an older one, one that crashes, one that is not there.
func TestTheObserveHookLineNeverBlocks(t *testing.T) {
	manual, err := os.ReadFile("../../docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`"command": "(ultron guard observe [^\n]*)", "timeout": 10`).FindSubmatch(manual)
	if m == nil {
		t.Fatal("docs/install.md has no hook line")
	}
	line := strings.ReplaceAll(string(m[1]), `\"`, `"`)
	for name, script := range map[string]string{
		"an older one": "echo 'unknown verb' >&2; exit 2", "one that crashes": "echo 'fatal error' >&2; exit 2", "one that is killed": "kill -KILL $$", "none": "",
	} {
		dir := t.TempDir()
		if script != "" {
			if err := os.WriteFile(filepath.Join(dir, "ultron"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("/bin/sh", "-c", line)
		cmd.Env = []string{"PATH=" + dir, "CLAUDE_PROJECT_DIR=" + dir}
		var said bytes.Buffer
		cmd.Stderr = &said
		if out, err := cmd.Output(); err != nil || len(out) != 0 || said.Len() != 0 && name != "one that is killed" { // there the shell itself says so
			t.Errorf("%s: %v %q %q", name, err, out, said.String())
		}
	}
}

// A project without a rules file has the general rules; one named on the
// command line has to be there.
func TestGuardWithoutRulesFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	if code, _, errOut := runGuard(refused); code != 0 || errOut != "" {
		t.Errorf("a rule of a project: %d %q", code, errOut)
	}
	if code, _, errOut := runGuard(`{"tool_name":"Bash","tool_input":{"command":"cat .env"}}`); code != 2 || !strings.Contains(errOut, "they hold secrets") {
		t.Errorf("a secret file: %d %q", code, errOut)
	}
	t.Setenv("ULTRON_HOME", t.TempDir())
	ok := "ok the general rules, there is no " + filepath.Join(root, ".claude", "guard.json") + "\n"
	if code, out, _ := runGuard("", "check"); code != 0 || out != ok+"guard observe was never called\n" {
		t.Errorf("check: %d %q", code, out)
	}
	runGuard(refused, "observe")
	runGuard(`{"tool_name":"Bash","tool_input":{"command":"cat .env"}}`, "observe")
	if code, out, _ := runGuard("", "check"); code != 0 || !regexp.MustCompile(`^guard observe was last called at 20\S+Z: 2 asked, 1 refused that day\n$`).MatchString(strings.TrimPrefix(out, ok)) {
		t.Errorf("check: %d %q", code, out)
	}
	if code, _, errOut := runGuard(refused, "--rules", filepath.Join(root, "typo.json")); code != 2 || !strings.Contains(errOut, "typo.json is not there") {
		t.Errorf("a named file that is not there: %d %q", code, errOut)
	}
}
