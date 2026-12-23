package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
)

// guardRoot is a project folder with the example rules in place, approved.
func guardRoot(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../deploy/guard.example.json")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".claude", "guard.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	t.Setenv("ULTRON_HOME", t.TempDir())
	approveRules(t, root)
	return root
}

func runGuard(payload string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = guardMain(args, strings.NewReader(payload), &out, &errOut)
	return code, out.String(), errOut.String()
}

const (
	harmless = `{"tool_name":"Bash","tool_input":{"command":"ls"}}`
	refused  = `{"tool_name":"Bash","tool_input":{"command":"vercel deploy"}}`
	sentence = "BLOCKED by guard_bash: the vercel CLI acts on production. That is Alice's, from a dashboard or his own terminal."
)

// Claude Code blocks a call on exit 2 alone: every way the guard can fail
// must end there.
func TestGuardExitCodes(t *testing.T) {
	root := guardRoot(t)
	if code, out, errOut := runGuard(harmless); code != 0 || out+errOut != "" {
		t.Errorf("harmless: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := runGuard(refused); code != 2 || out != "" || errOut != sentence+"\n" {
		t.Errorf("refused: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runGuard(harmless, "--nope"); code != 2 || !strings.Contains(errOut, "BLOCKED by guard: ") {
		t.Errorf("unknown flag: %d %q", code, errOut)
	}
	if code, _, errOut := runGuard("", "check"); code != 1 || !strings.Contains(errOut, `checkout "demo-api" is not a folder`) {
		t.Errorf("check without the checkouts: %d %q", code, errOut)
	}
	t.Setenv("HOME", root)
	for _, d := range []string{"demo-app", "demo-api", "docs", "qa", "code/ultron"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if code, out, errOut := runGuard("", "check"); code != 0 || !strings.HasPrefix(out, "ok ") {
		t.Errorf("check: %d %q %q", code, out, errOut)
	}
	rules := filepath.Join(root, ".claude", "guard.json")
	if err := os.WriteFile(rules, []byte(`{"version": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	approveRules(t, root) // by an older binary, say
	if code, _, errOut := runGuard(harmless); code != 2 || !strings.Contains(errOut, `"shell_tools" is missing`) || !strings.Contains(errOut, "guard check --rules '"+rules+"'") {
		t.Errorf("broken rules: %d %q", code, errOut)
	}
	if code, _, errOut := runGuard("", "check"); code != 1 || !strings.Contains(errOut, `"shell_tools" is missing`) {
		t.Errorf("check of broken rules: %d %q", code, errOut)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	if code, _, errOut := runGuard(harmless); code != 2 || !strings.Contains(errOut, "no project folder") {
		t.Errorf("no folder: %d %q", code, errOut)
	}
}

func TestGuardDiff(t *testing.T) {
	root := guardRoot(t)
	sh := func(script string) []string { return []string{"diff", "--", "/bin/sh", "-c", script} }
	for _, c := range []struct {
		name, payload, other string
		want                 []string
	}{
		{"both allow", harmless, "exit 0", nil},
		{"both refuse", refused, `echo "` + sentence + `" >&2; exit 2`, nil},
		{"the other refuses", harmless, "echo no >&2; exit 2", []string{"guard diff: verdict", "tool=Bash", `ultron=allow ""`, `other=deny "no"`, "program=ls sha="}},
		{"the other allows", refused, "exit 0", []string{"guard diff: verdict", `ultron=deny "BLOCKED by guard_bash`, "other=allow"}},
		{"another sentence", refused, "echo no >&2; exit 2", []string{"guard diff: sentence", `other=deny "no"`}},
		{"the other crashes", harmless, "echo Trace >&2; exit 1", []string{"guard diff: verdict", `other=error "exit status 1"`}},
		{"the other gets the payload", harmless, `grep -q '"command":"ls"' && exit 2`, []string{"other=deny"}},
		{"an MCP call", `{"tool_name":"mcp__vercel__update_project"}`, "exit 0", []string{"tool=mcp__vercel__update_project agent= sha=", "ultron=deny"}},
	} {
		// It is registered with onFailure block: any other code would refuse the call.
		code, out, errOut := runGuard(c.payload, sh(c.other)...)
		if code != 0 || errOut != "" || (len(c.want) == 0) != (out == "") {
			t.Errorf("%s: %d %q %q", c.name, code, out, errOut)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: %q lacks %q", c.name, out, w)
			}
		}
	}
	for _, args := range [][]string{{"diff"}, {"diff", "--nope"}} {
		if code, _, errOut := runGuard(harmless, args...); code != 0 || errOut == "" {
			t.Errorf("%v: exit %d %q", args, code, errOut)
		}
	}
	if code, out, _ := runGuard(harmless, "diff", "--", "/nonexistent"); code != 0 || !strings.Contains(out, "other=error") {
		t.Errorf("no such guard: %d %q", code, out)
	}
	// The other guard copies a doc before a write: it must not be asked again.
	ran := filepath.Join(root, "ran")
	for _, payload := range []string{`{"tool_name":"Write","tool_input":{"file_path":"PLAN.md"}}`, `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"a.ipynb"}}`} {
		if code, out, _ := runGuard(payload, sh("touch '"+ran+"'; exit 2")...); code != 0 || out != "" {
			t.Errorf("a write: %d %q", code, out)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the other guard was asked about a write")
	}
}

// The line goes to a log: it holds the program and the hash, and no word of
// the command, also where a sentence quotes it.
func TestGuardDiffKeepsTheCommandOut(t *testing.T) {
	guardRoot(t)
	for _, command := range []string{
		"PGPASSWORD=short psql -h x", "mysql --password hunter2", "curl -u alice:swordfish https://example.com",
		"vercel deploy --token swordfish", "cat swordfish/.env", "git -C demo-api reset --hard swordfish",
	} {
		payload, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}})
		code, out, _ := runGuard(string(payload), "diff", "--", "/bin/sh", "-c", "echo 'BLOCKED by x: "+command+"' >&2; exit 2")
		if code != 0 || !strings.Contains(out, "program=") {
			t.Fatalf("%s: %d %q", command, code, out)
		}
		for _, w := range []string{"short", "hunter2", "alice", "swordfish"} {
			if strings.Contains(out, w) {
				t.Errorf("%s: the line holds %q: %s", command, w, out)
			}
		}
	}
}

// Both guards together stay under the time a hook is given.
func TestGuardDiffHasOneDeadline(t *testing.T) {
	guardRoot(t)
	start := time.Now()
	r, w := io.Pipe() // a payload that never ends
	defer w.Close()
	var out, errOut bytes.Buffer
	if code := guardMain([]string{"diff", "--", "/usr/bin/true"}, r, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "does not end") {
		t.Errorf("%d %q", code, errOut.String())
	}
	if took := time.Since(start); took > guard.Timeout+time.Second {
		t.Errorf("no payload took %s", took)
	}
	start = time.Now()
	if code, line, _ := runGuard(harmless, "diff", "--", "/bin/sleep", "30"); code != 0 || !strings.Contains(line, "other=error") {
		t.Errorf("a hanging guard: %d %q", code, line)
	}
	if took := time.Since(start); took > guard.Timeout+time.Second {
		t.Errorf("a hanging guard took %s", took)
	}
}
