package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
)

// approveRules is the owner's yes to the rules of root, in the home of the test.
func approveRules(t *testing.T, root string) {
	t.Helper()
	file := filepath.Join(root, ".claude", "guard.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Approve(os.Getenv("ULTRON_HOME"), file, b, time.Now()); err != nil {
		t.Fatal(err)
	}
}

type fakeTTY struct {
	io.Reader
	io.Writer
}

func (fakeTTY) Close() error { return nil }

// ownerSays gives the owner's terminal one line; "" is no terminal at all.
func ownerSays(t *testing.T, said string) *strings.Builder {
	asked, was := &strings.Builder{}, ownerTerminal
	t.Cleanup(func() { ownerTerminal = was })
	ownerTerminal = func() (io.ReadWriteCloser, error) {
		if said == "" {
			return nil, errors.New("device not configured")
		}
		return fakeTTY{strings.NewReader(said), asked}, nil
	}
	return asked
}

// Rules nobody approved, or that were changed or deleted since, let a call
// only look, whoever wrote them.
func TestGuardBelievesOnlyApprovedRules(t *testing.T) {
	root := guardRoot(t)
	rules := filepath.Join(root, ".claude", "guard.json")
	const write = `{"tool_name":"Write","tool_input":{"file_path":"/tmp/x"}}`
	const build = `{"tool_name":"Bash","tool_input":{"command":"go build ./..."}}`
	const mcp = `{"tool_name":"mcp__demo__list"}`
	locked := func(what, why string, args ...string) {
		t.Helper()
		if code, _, errOut := runGuard(harmless, args...); code != 0 || errOut != "" {
			t.Errorf("%s: ls: %d %q", what, code, errOut)
		}
		if code, _, errOut := runGuard(`{"tool_name":"Read"}`, args...); code != 0 || errOut != "" {
			t.Errorf("%s: Read: %d %q", what, code, errOut)
		}
		for _, p := range []string{build, write, mcp, `{"tool_name":"SomethingNew"}`} {
			if code, _, errOut := runGuard(p, args...); code != 2 || !strings.Contains(errOut, rules+" is "+why) || !strings.Contains(errOut, "ultron guard approve --rules '"+rules+"'") {
				t.Errorf("%s: %s: %d %q", what, p, code, errOut)
			}
		}
	}
	open := func(what string, args ...string) {
		t.Helper()
		for _, p := range []string{harmless, build, write} {
			if code, _, errOut := runGuard(p, args...); code != 0 {
				t.Errorf("%s: %s: %d %q", what, p, code, errOut)
			}
		}
	}
	open("approved")
	open("approved and named", "--rules", rules)

	b, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, append(b[:len(b):len(b)], '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	const vercel = `{"tool_name":"Bash","tool_input":{"command":"vercel deploy"}}`
	followed := func(what, why string, args ...string) {
		t.Helper()
		in := func(p, session string) string { return strings.Replace(p, "{", `{"session_id":"`+session+`",`, 1) }
		first, second := what+" 1", what+" 2"
		if code, out, errOut := runGuard(in(build, first), args...); code != 0 || errOut != "" || !strings.HasPrefix(out, `{"systemMessage":"`) ||
			!strings.Contains(out, rules+" is "+why) || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: the first call: %d %q %q", what, code, out, errOut)
		}
		if code, out, errOut := runGuard(in(write, first), args...); code != 0 || out+errOut != "" {
			t.Errorf("%s: the second call: %d %q %q", what, code, out, errOut)
		}
		if code, out, errOut := runGuard(in(vercel, second), args...); code != 2 || out != "" || !strings.Contains(errOut, "acts on production") || !strings.Contains(errOut, rules+" is "+why) {
			t.Errorf("%s: a refusal: %d %q %q", what, code, out, errOut)
		}
		if code, out, errOut := runGuard(in(vercel, second), args...); code != 2 || out != "" || strings.Contains(errOut, why) {
			t.Errorf("%s: the next refusal: %d %q %q", what, code, out, errOut)
		}
		// A refusal is read by the model alone, so the owner is still told.
		if code, out, errOut := runGuard(in(build, second), args...); code != 0 || errOut != "" || !strings.Contains(out, "systemMessage") || !strings.Contains(out, rules+" is "+why) {
			t.Errorf("%s: the first allowed call behind a refusal: %d %q %q", what, code, out, errOut)
		}
		if code, out, errOut := runGuard(in(write, second), args...); code != 0 || out+errOut != "" {
			t.Errorf("%s: the owner is told once: %d %q %q", what, code, out, errOut)
		}
		runGuard(vercel, append([]string{"observe"}, args...)...)
		seen, _ := os.ReadFile(filepath.Join(os.Getenv("ULTRON_HOME"), guard.ObservedName))
		if l := strings.Split(strings.TrimSpace(string(seen)), "\n"); !strings.Contains(l[len(l)-1], `"rules":"edited","rule":"`) {
			t.Errorf("%s: observe wrote %q", what, l[len(l)-1])
		}
	}
	followed("one byte more", "changed after")
	followed("one byte more, named", "changed after", "--rules", rules)
	if err := os.WriteFile(rules, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	followed("no rules any more", "changed after")
	if err := os.Remove(rules); err != nil {
		t.Fatal(err)
	}
	followed("deleted", "gone")
	followed("deleted and named", "gone", "--rules", rules)
	if err := os.Mkdir(rules, 0o755); err != nil {
		t.Fatal(err)
	}
	followed("a folder in its place", "not readable")
	if err := os.Remove(rules); err != nil {
		t.Fatal(err)
	}

	// An approval of an older ultron holds a sum and no bytes.
	approvals := filepath.Join(os.Getenv("ULTRON_HOME"), guard.ApprovedName)
	var kept map[string]guard.Approval
	raw, err := os.ReadFile(approvals)
	if err == nil {
		err = json.Unmarshal(raw, &kept)
	}
	if err != nil || !bytes.Equal(kept[rules].Rules, b) {
		t.Fatalf("the approved bytes are not kept: %v", err)
	}
	keep := func(a guard.Approval) {
		t.Helper()
		out, _ := json.Marshal(map[string]guard.Approval{rules: a})
		if err := os.WriteFile(approvals, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep(guard.Approval{SHA256: kept[rules].SHA256})
	locked("deleted, no bytes", "gone")
	if err := os.WriteFile(rules, b, 0o644); err != nil {
		t.Fatal(err)
	}
	open("the approved file, no bytes")
	if err := os.WriteFile(rules, append(b[:len(b):len(b)], '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	locked("changed, no bytes", "changed after")
	keep(guard.Approval{SHA256: kept[rules].SHA256, Rules: []byte("{}")})
	if code, _, errOut := runGuard(harmless); code != 2 || !strings.Contains(errOut, "are not the ones its sum names") {
		t.Errorf("bytes of another sum: %d %q", code, errOut)
	}
	if err := os.Remove(rules); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	locked("never there and named", "not there", "--rules", rules)
	open("a project without rules")
	if err := os.WriteFile(rules, b, 0o644); err != nil {
		t.Fatal(err)
	}
	locked("not approved", "not approved")
	runGuard(harmless, "observe")
	if code, out, errOut := runGuard(build, "observe"); code != 0 || out+errOut != "" {
		t.Errorf("observe: %d %q %q", code, out, errOut)
	}
	seen, _ := os.ReadFile(filepath.Join(home, guard.ObservedName))
	if strings.Count(string(seen), "\n") != 2 || !strings.Contains(string(seen), `"rules":"unapproved","rule":"the rules file {arg} is {cmd}`) {
		t.Errorf("observe wrote %q", seen)
	}
	if err := os.WriteFile(filepath.Join(home, guard.ApprovedName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runGuard(harmless); code != 2 || !strings.Contains(errOut, "holds no approvals") {
		t.Errorf("broken approvals: %d %q", code, errOut)
	}
}

// Only the owner approves: the operator token and a yes at a terminal.
func TestGuardApprove(t *testing.T) {
	root := guardRoot(t)
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("HOME", root)
	for _, d := range []string{"demo-app", "demo-api", "docs", "qa", "code/ultron"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rules := filepath.Join(root, ".claude", "guard.json")
	refusesTo := func(what, why string, args ...string) {
		t.Helper()
		file := filepath.Join(os.Getenv("ULTRON_HOME"), guard.ApprovedName)
		before, _ := os.ReadFile(file)
		if code, out, errOut := runGuard("", append([]string{"approve"}, args...)...); code != 1 || out != "" || !strings.Contains(errOut, why) {
			t.Errorf("%s: %d %q %q", what, code, out, errOut)
		}
		if after, _ := os.ReadFile(file); string(after) != string(before) {
			t.Errorf("%s changed the approvals", what)
		}
	}
	check := func(code int, want string) {
		t.Helper()
		if got, out, errOut := runGuard("", "check"); got != code || !strings.Contains(out+errOut, want) {
			t.Errorf("check: %d %q %q, want %q", got, out, errOut, want)
		}
	}
	ownerSays(t, "yes\n")
	refusesTo("no token", "needs the operator token")
	writeTokens(t, home)
	lockOperator(t, home)
	refusesTo("an agent's token alone", "needs the operator token")
	home = t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	writeTokens(t, home)
	ownerSays(t, "")
	refusesTo("no terminal", "needs a terminal")
	ownerSays(t, "y\n")
	refusesTo("another answer", "no yes")
	check(1, "is not approved by the owner")

	asked := ownerSays(t, "yes\n")
	if code, out, errOut := runGuard("", "approve"); code != 0 || out != "approved "+rules+"\n" || !strings.Contains(asked.String(), "sha256 ") {
		t.Fatalf("approve: %d %q %q %q", code, out, errOut, asked)
	}
	if fi, err := os.Stat(filepath.Join(home, guard.ApprovedName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the approvals: %v %v", fi, err)
	}
	check(0, "ok approved "+rules)
	b, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, []byte(`{"version": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	refusesTo("broken rules", `"shell_tools" is missing`)
	if !strings.Contains(asked.String(), "no approved rules to compare with") {
		t.Errorf("the first approval: %q", asked)
	}
	edited := strings.Replace(string(b), "\n", "\n  \u001b[8m\u202e\n", 1)
	if err := os.WriteFile(rules, []byte(strings.Replace(edited, `"version": 1`, `"version":  1`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runGuard("", "approve"); code != 1 || !strings.Contains(errOut, "invalid character") {
		t.Errorf("no JSON: %d %q", code, errOut)
	}
	edited = strings.Replace(string(b), `"version": 1,`, "\"version\":  1,\n", 1)
	if err := os.WriteFile(rules, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	check(1, "is changed after the owner approved it: the guard follows the rules approved before")
	asked = ownerSays(t, "no\n")
	refusesTo("a look at the diff", "no yes")
	if said := asked.String(); !strings.Contains(said, "\n-  \"version\": 1,\n+  \"version\":  1,\n+\n") || strings.Count(said, "\n+") != 2 || strings.Count(said, "\n-") != 1 {
		t.Errorf("the diff: %q", said)
	}
	if err := os.Remove(rules); err != nil {
		t.Fatal(err)
	}
	refusesTo("a deleted file", "is gone")
	check(1, "is gone, and the owner had approved it")
	ownerSays(t, "yes\n")
	if code, out, errOut := runGuard("", "approve", "--forget"); code != 0 || out != "taken back "+rules+"\n" {
		t.Errorf("forget: %d %q %q", code, out, errOut)
	}
	check(0, "ok the general rules")
}
