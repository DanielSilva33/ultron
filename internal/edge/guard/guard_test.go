package guard

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bashCall(command, agent, cwd string) []byte {
	b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}, "cwd": cwd, "agent_type": agent})
	return b
}

// Where this guard reads the shell better than the one it replaces, its
// answer is another one. Each line is a difference on purpose: before says
// what the old guard answers.
func TestAnswersThatDifferOnPurpose(t *testing.T) {
	g := newGuard(t, exampleRules(t), "/w")
	for _, c := range []struct {
		name, command string
		before, want  string
	}{
		{"a quoted operator is a word", "rg '>' x.go", "deny", "allow"},
		{"a quoted separator is a word", "rg ';' x.go", "deny", "allow"},
	} {
		v, err := g.Check(bashCall(c.command, "code-reviewer", "/w"))
		if err != nil {
			t.Fatal(err)
		}
		if got := map[bool]string{true: "deny", false: "allow"}[v.Denied()]; got != c.want || c.want == c.before {
			t.Errorf("%s: %q: %s (%s), want %s", c.name, c.command, got, v.Reason, c.want)
		}
	}
}

// The file a commit or a PR takes its message from is read too.
func TestMessageFile(t *testing.T) {
	g := newGuard(t, exampleRules(t), "/w")
	dir := t.TempDir()
	for name, text := range map[string]string{"clean": "Fix it\n", "signed": "Fix it\n\nCo-Authored-By: x\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const refusal = "commit message file carries an attribution trailer."
	for command, want := range map[string]string{
		"git commit -F clean":                    "",
		"git commit -F absent":                   "",
		"git commit -F signed":                   refusal,
		"git commit --file=signed":               refusal,
		"gh pr create -t x --body-file signed":   refusal,
		"gh pr create -t x --body-file=./signed": refusal,
	} {
		if v, err := g.Check(bashCall(command, "", dir)); err != nil || v.Reason != want {
			t.Errorf("%s: %q %v", command, v.Reason, err)
		}
	}
}

// A project under the scratch folder is still a project.
func TestScratchDoesNotOpenTheProject(t *testing.T) {
	root := "/private/tmp/claude-1/w"
	g := newGuard(t, exampleRules(t), root)
	for file, denied := range map[string]bool{root + "/PLAN.md": true, "/private/tmp/claude-1/x": false, root + "/.worktrees/demo-api/x": false} {
		b, _ := json.Marshal(map[string]any{"tool_name": "Write", "agent_type": "backend-dev", "tool_input": map[string]any{"file_path": file}})
		if v, err := g.Check(b); err != nil || v.Denied() != denied {
			t.Errorf("%s: %+v %v", file, v, err)
		}
	}
}

func TestDoubleSlashIsTheSamePath(t *testing.T) {
	g := newGuard(t, exampleRules(t), "/w")
	v, err := g.Check(bashCall("git -C //w/demo-api reset --hard", "", "/w"))
	if err != nil || !v.Denied() {
		t.Errorf("%+v %v", v, err)
	}
}

func options(open func() (*Guard, error)) Options {
	return Options{Open: open, Rules: "/w/.claude/guard.json", Timeout: 5 * time.Second, Now: time.Now}
}

// refusedAs asserts a refusal that names its cause and the way out.
func refusedAs(t *testing.T, v Verdict, cause string) {
	t.Helper()
	s := v.Sentence()
	for _, want := range []string{"BLOCKED by guard: ", cause, "ultron guard check --rules '/w/.claude/guard.json'", "settings.json"} {
		if !v.Denied() || !strings.Contains(s, want) {
			t.Errorf("refusal lacks %q: %q", want, s)
		}
	}
}

func TestBrokenGuardRefuses(t *testing.T) {
	good := func() (*Guard, error) { return newGuard(t, exampleRules(t), "/w"), nil }
	ls := string(bashCall("ls", "", "/w"))
	if v := Run(strings.NewReader(ls), options(good)); v.Denied() {
		t.Fatalf("the harmless call is refused: %s", v.Sentence())
	}
	refusedAs(t, Run(strings.NewReader(ls), options(func() (*Guard, error) {
		_, err := Load("/nonexistent/guard.json")
		return nil, err
	})), "the rules cannot be used: stat /nonexistent/guard.json")
	refusedAs(t, Run(strings.NewReader(ls), options(func() (*Guard, error) { panic("boom") })), "the guard crashed (boom)")
	refusedAs(t, Run(strings.NewReader(ls), options(func() (*Guard, error) { return &Guard{}, nil })), "the guard crashed")
	refusedAs(t, Run(io.MultiReader(strings.NewReader(ls), errReader{}), options(good)), "the hook payload cannot be read: cut")
	refusedAs(t, Run(io.LimitReader(spaces{}, MaxPayload+10), options(good)), "it is over 33554432 bytes")

	r, w := io.Pipe() // a payload that never ends
	defer w.Close()
	o := options(good)
	o.Timeout = 50 * time.Millisecond
	refusedAs(t, Run(r, o), "no answer in 50ms")

	for name, payload := range map[string]string{
		"empty":            ``,
		"not json":         `{"tool_name"`,
		"text after":       ls + `x`,
		"null":             `null`,
		"empty object":     `{}`,
		"no tool":          `{"tool_input":{"command":"ls"}}`,
		"no input":         `{"tool_name":"Bash"}`,
		"input a string":   `{"tool_name":"Bash","tool_input":"ls"}`,
		"no command":       `{"tool_name":"Bash","tool_input":{"Command":"ls"}}`,
		"command a list":   `{"tool_name":"Bash","tool_input":{"command":["ls"]}}`,
		"agent a number":   `{"tool_name":"Bash","agent_type":5,"tool_input":{"command":"ls"}}`,
		"agent id a list":  `{"tool_name":"Bash","agent_id":[],"tool_input":{"command":"ls"}}`,
		"no file":          `{"tool_name":"Write","tool_input":{"content":"x"}}`,
		"mcp agent an int": `{"tool_name":"mcp__a__b","agent_type":5}`,
	} {
		t.Run(name, func(t *testing.T) {
			refusedAs(t, Run(strings.NewReader(payload), options(good)), "the hook payload cannot be read")
		})
	}
	for name, payload := range map[string]string{
		"a tool no rule covers": `{"tool_name":"Read","tool_input":{"file_path":"/x"}}`,
		"an empty command":      `{"tool_name":"Bash","tool_input":{"command":""}}`,
	} {
		if v := Run(strings.NewReader(payload), options(good)); v.Denied() {
			t.Errorf("%s: %s", name, v.Sentence())
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("cut") }

type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// A rules file that lost or misspells something is refused, never read as
// fewer rules.
func TestRulesAreStrict(t *testing.T) {
	src := string(exampleRules(t))
	if _, err := Parse([]byte(src)); err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(src), &top); err != nil {
		t.Fatal(err)
	}
	for k := range top {
		less := map[string]json.RawMessage{}
		for k2, v := range top {
			if k2 != k {
				less[k2] = v
			}
		}
		b, _ := json.Marshal(less)
		if _, err := Parse(b); err == nil || !strings.Contains(err.Error(), `"`+k+`" is missing`) {
			t.Errorf("without %s: %v", k, err)
		}
	}
	for section, keys := range required {
		for _, k := range keys {
			var in map[string]json.RawMessage
			if err := json.Unmarshal(top[section], &in); err != nil {
				t.Fatal(err)
			}
			delete(in, k)
			less := maps.Clone(top)
			less[section], _ = json.Marshal(in)
			b, _ := json.Marshal(less)
			if _, err := Parse(b); err == nil {
				t.Errorf("without %s.%s the rules load", section, k)
			}
		}
		less := maps.Clone(top)
		less[section] = json.RawMessage(`{}`)
		b, _ := json.Marshal(less)
		if _, err := Parse(b); err == nil {
			t.Errorf("an empty %s loads", section)
		}
	}
	for section := range required {
		other := strings.ToUpper(section[:1]) + section[1:]
		renamed := maps.Clone(top)
		delete(renamed, section)
		renamed[other] = top[section]
		b, _ := json.Marshal(renamed)
		if _, err := Parse(b); err == nil || !strings.Contains(err.Error(), "under that very name") {
			t.Errorf("%s: %v", other, err)
		}
	}
	for _, c := range []struct{ name, old, new, want string }{
		{"the servers in another case", `"mcp": {`, `"MCP": {`, `key "mcp" is missing under that very name`},
		{"a server that keeps no read for the main session", `"main_only": ["list-variables"],`, ``, `key "main_only" is missing in mcp server "railway"`},
		{"cut", `"version": 1,`, `"version": 1`, "invalid character"},
		{"version", `"version": 1`, `"version": 2`, "version 2 is not 1"},
		{"unknown key", `"wrappers":`, `"wraper": [], "wrappers":`, `unknown field "wraper"`},
		{"unknown rule key", `"not_run":`, `"notrun": ["x"], "not_run":`, `unknown field "notrun"`},
		{"repeated key", `"wrappers":`, `"wrappers": [], "wrappers":`, `"wrappers" is there twice`},
		{"repeated in another case", `"wrappers":`, `"Wrappers": [], "wrappers":`, `"wrappers" is there twice`},
		{"repeated deep", `"remote": "origin"`, `"remote": "origin", "remote": "x"`, `"remote" is there twice`},
		{"bad pattern", `"^reset-demo$"`, `"^(reset-demo$"`, "missing closing"},
		{"empty pattern", `"^reset-demo$"`, `""`, "empty pattern"},
		{"unknown who", `"who": "read_only", "run": ["find"]`, `"who": "readonly", "run": ["find"]`, `who "readonly"`},
		{"unknown checkout", `"checkout": ["demo-api"]`, `"checkout": ["demo-apu"]`, `checkout "demo-apu"`},
		{"no program", `"run": ["make"], "arg": "^reset-demo$"`, `"arg": "^reset-demo$"`, "needs run, not_run or path"},
		{"no reason", `"reason": "sourcing an env file is not allowed."`, `"reason": ""`, "no reason"},
		{"absolute folder", `"worktrees": ".worktrees"`, `"worktrees": "/w"`, `folder "/w"`},
		{"folder outside", `"worktrees": ".worktrees"`, `"worktrees": "../w"`, `folder "../w"`},
		{"root as folder", `"worktrees": ".worktrees"`, `"worktrees": "."`, `folder "."`},
		{"open scratch", `"scratch": ["/private/tmp/claude-"`, `"scratch": ["/"`, `scratch "/"`},
		{"a secret file rule cut short", `"word": "(?i)(^|/)`, `"wrd": "(?i)(^|/)`, `unknown field "wrd"`},
		{"no search reason", `"search_reason": "a recursive`, `"search_reason": "", "reason": "a recursive`, `"reason" is there twice`},
		{"a wrapper by its path", `"name": "ultron-env"`, `"name": "bin/ultron-env"`, "bare program name"},
		{"a closed folder that is relative", `"~/.claude"`, `".claude"`, `shell_closed ".claude"`},
		{"a rule by a path", `"run": ["make"], "arg": "^reset-demo$"`, `"run": ["/usr/bin/make"], "arg": "^reset-demo$"`, `no rule ever sees "/usr/bin/make"`},
		{"a rule on cd", `"run": ["make"], "arg": "^reset-demo$"`, `"run": ["cd"], "arg": "^reset-demo$"`, `no rule ever sees "cd"`},
		{"a rule on eval", `"run": ["make"], "arg": "^reset-demo$"`, `"run": ["eval"], "arg": "^reset-demo$"`, `no rule ever sees "eval"`},
		{"a rule on a wrapper", `"run": ["make"], "arg": "^reset-demo$"`, `"run": ["ultron-env"], "arg": "^reset-demo$"`, `no rule ever sees "ultron-env"`},
		{"a git rule on push", `"run": ["stash"]`, `"run": ["push"]`, `no rule ever sees "push"`},
		{"an unclean checkout", `"~/code/ultron"`, `"~/code/../ultron"`, `folder "~/code/../ultron"`},
		{"no tools", `"shell_tools": ["Bash"]`, `"shell_tools": []`, "at least one tool"},
	} {
		if strings.Count(src, c.old) < 1 {
			t.Fatalf("%s: the example has no %q", c.name, c.old)
		}
		if _, err := Parse([]byte(strings.Replace(src, c.old, c.new, 1))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := Parse([]byte(src + "{}")); err == nil || !strings.Contains(err.Error(), "text after") {
		t.Errorf("two values: %v", err)
	}
	if _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a folder: %v", err)
	}
	if _, err := New(&Rules{}, "code"); err == nil {
		t.Error("a relative project folder is taken")
	}
}

// A checkout outside the project is as protected as one inside.
func TestCheckoutOutsideTheProject(t *testing.T) {
	g := newGuard(t, exampleRules(t), "/w")
	for command, denied := range map[string]bool{
		"git -C ~/code/ultron reset --hard":              true,
		"cd ~/code/ultron && git clean -fd":              true,
		"git -C ~/code/ultron merge --ff-only item/a":    false,
		"git -C ~/code/other reset --hard":               false,
		"cd ~/code/ultron && git worktree add ../x main": false,
	} {
		if v, err := g.Check(bashCall(command, "", "/w")); err != nil || v.Denied() != denied {
			t.Errorf("%s: %q %v", command, v.Reason, err)
		}
	}
}

// A log line names the program and no other word of the command.
func TestProgram(t *testing.T) {
	for command, want := range map[string]string{
		"PGPASSWORD=short psql -U x":           "psql",
		"mysql --password x":                   "mysql",
		"/usr/bin/curl -u a:b https://x":       "curl",
		"for i in a; do sudo -u x git y; done": "for",
		"timeout 5s env A=b git status":        "git",
		"2>/dev/null ls":                       "ls",
		"$SECRET x":                            "?",
		"'my secret' x":                        "?",
		"A=b":                                  "?",
		"":                                     "?",
		"cat <<EOF":                            "?",
	} {
		if got := Program(command); got != want {
			t.Errorf("%s: %q, want %q", command, got, want)
		}
	}
}

// guard check compares the rules with the folder: roles with agent files,
// checkouts with folders.
func TestCheckProject(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	g := newGuard(t, exampleRules(t), root)
	agents := filepath.Join(root, ".claude", "agents")
	for _, d := range append([]string{agents}, *g.Checkouts...) {
		if err := os.MkdirAll(g.resolve(d, root), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.CheckProject(); err != nil {
		t.Fatalf("a project without agent files: %v", err)
	}
	put := func(file, name string) {
		if err := os.WriteFile(filepath.Join(agents, file), []byte("---\nname: "+name+"\n---\nname: other\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for role := range *g.Roles {
		put(role+".md", role)
	}
	if err := g.CheckProject(); err != nil {
		t.Fatal(err)
	}
	put("code-reviewer.md", "code-reviewr")
	err := g.CheckProject()
	for _, want := range []string{`agent "code-reviewr" (code-reviewer.md) has no role`, `role "code-reviewer" has no agent file`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v lacks %q", err, want)
		}
	}
	put("code-reviewer.md", "code-reviewer")
	if err := os.Remove(g.top("demo-api")); err != nil {
		t.Fatal(err)
	}
	if err := g.CheckProject(); err == nil || err.Error() != `checkout "demo-api" is not a folder` {
		t.Errorf("a checkout that is gone: %v", err)
	}
}

func TestSnapshotBeforeTheWrite(t *testing.T) {
	root := t.TempDir()
	doc := filepath.Join(root, "PLAN.md")
	if err := os.WriteFile(doc, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	payload := func(file string) io.Reader {
		b, _ := json.Marshal(map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": file}})
		return strings.NewReader(string(b))
	}
	o := options(func() (*Guard, error) { return newGuard(t, exampleRules(t), root), nil })
	o.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	dry := o
	dry.DryRun = true
	hist := filepath.Join(root, ".doc-history")
	if v := Run(payload(doc), dry); v.Denied() {
		t.Fatal(v.Sentence())
	}
	if _, err := os.Stat(hist); err == nil {
		t.Fatal("a dry run copied the doc")
	}
	if v := Run(payload(filepath.Join(root, "NEW.md")), o); v.Denied() {
		t.Fatal(v.Sentence())
	}
	if v := Run(payload(doc), o); v.Denied() {
		t.Fatal(v.Sentence())
	}
	kept, err := filepath.Glob(filepath.Join(hist, "*"))
	if err != nil || len(kept) != 1 || filepath.Base(kept[0]) != "PLAN.md.20260102T030405Z" {
		t.Fatalf("%v %v", kept, err)
	}
	if b, _ := os.ReadFile(kept[0]); string(b) != "old" {
		t.Errorf("kept %q", b)
	}
	// A doc that cannot be copied is not written.
	if err := os.RemoveAll(hist); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hist, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refusedAs(t, Run(payload(doc), o), "the doc could not be copied before the write")
}

func BenchmarkCases(b *testing.B) {
	cases, root := loadCases(b)
	raw := exampleRules(b)
	for i := 0; b.Loop(); i++ {
		r, err := Parse(raw)
		if err != nil {
			b.Fatal(err)
		}
		g, _ := New(r, root)
		if _, err := g.Check(cases[i%len(cases)].Payload); err != nil {
			b.Fatal(err)
		}
	}
}

// The slow inputs: a long message, and a big binary searched for its module.
func BenchmarkSlowInputs(b *testing.B) {
	_, root := loadCases(b)
	big := filepath.Join(b.TempDir(), "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("path\tgithub.com/DanielSilva33/ultron/cmd/other\n", 25<<20/47)), 0o600); err != nil {
		b.Fatal(err)
	}
	g := newGuard(b, exampleRules(b), root)
	for name, command := range map[string]string{
		"message_20KB":  "git commit -m '" + strings.Repeat("word ", 4<<10) + "'",
		"message_200KB": "git commit -m '" + strings.Repeat("word ", 40<<10) + "'",
		"heredoc_200KB": "cat > x <<'EOF'\n" + strings.Repeat("some words of a file\n", 10<<10) + "EOF",
		"binary_25MB":   big + " item show A",
	} {
		payload := bashCall(command, "backend-dev", "/w")
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if v, err := g.Check(payload); err != nil || v.Denied() {
					b.Fatal(v, err)
				}
			}
		})
	}
}
