package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
	"github.com/DanielSilva33/ultron/internal/edge/guardcmp"
)

// callsFile writes calls as Claude Code does, one line per block; the last
// line is there twice, as after a resume in one file.
func callsFile(t *testing.T, file, cwd string, at time.Time, tools ...[2]string) {
	t.Helper()
	var b strings.Builder
	line := ""
	for i, c := range tools {
		l, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": at, "cwd": cwd, "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "id": file + string(rune('a'+i)), "name": c[0], "input": map[string]string{"command": c[1]}}}}})
		line = string(l) + "\n"
		b.WriteString(line)
	}
	b.WriteString(line + `{"type":"user","message":{"content":"a text that says \"tool_use\""}}` + "\n")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCompare(t *testing.T) {
	root, home, now := guardRoot(t), t.TempDir(), time.Now()
	t.Setenv("HOME", home)
	mine := filepath.Join(home, ".claude", "projects", notInFolderName.ReplaceAllString(root, "-"))
	callsFile(t, mine+"/s.jsonl", root, now, [2]string{"Bash", "ls"}, [2]string{"Bash", "ls"}, [2]string{"Bash", "vercel deploy"},
		[2]string{"Read", ""}, [2]string{"mcp__vercel__update_project", ""}, [2]string{"Bash", "date"})
	callsFile(t, mine+"-sub/s/subagents/agent-1.jsonl", root, now, [2]string{"Bash", "docker compose up"})
	if err := os.WriteFile(mine+"-sub/s/subagents/agent-1.meta.json", []byte(`{"agentType":"backend-dev"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	callsFile(t, mine+"/old.jsonl", root, now.AddDate(0, 0, -9), [2]string{"Bash", "vercel old"})
	callsFile(t, filepath.Dir(mine)+"/-another-project/s.jsonl", root, now, [2]string{"Bash", "vercel another"})

	other := filepath.Join(home, "other")
	against := func(script string) []string {
		if err := os.WriteFile(other, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		return []string{"--", "/bin/sh", other}
	}
	const refuses = "echo 'BLOCKED by x: no' >&2; exit 2\n"
	same := `in=$(cat); case $in in *vercel*|*compose*) ` + refuses + ";; esac"
	check := func(name string, wantCode int, args []string, want ...string) {
		t.Helper()
		code, out, errOut := runGuard("", append([]string{"compare"}, args...)...)
		if code != wantCode {
			t.Errorf("%s: exit %d, want %d: %q", name, code, wantCode, errOut)
		}
		for _, w := range want {
			if !strings.Contains(out+errOut, w) {
				t.Errorf("%s: lacks %q:\n%s%s", name, w, out, errOut)
			}
		}
	}
	check("alone", 0, nil, "5 calls, 4 of them different", "let through        3", "only this one      2 (1 in 2)", "the {cmd} CLI acts on production",
		"main · s.jsonl:3 · vercel deploy", "backend-dev · agent-1.jsonl:1 · docker compose up")
	check("the same", 0, against(same), "both let through   3", "both refuse        2", "only the other     0", "only this one      0\n")
	check("the other refuses more", 1, against(`in=$(cat); case $in in *vercel*|*compose*|*'"ls"'*) `+refuses+";; esac"),
		"only the other     2", "ONLY THE OTHER refuses: 2 calls, 1 different", "main · s.jsonl:1 · ls", "the other guard refuses calls")
	more := against(`in=$(cat); case $in in *vercel*|*compose*|*'"ls"'*|*date*) ` + refuses + ";; esac")
	_, out, _ := runGuard("", append([]string{"compare"}, more...)...)
	sums := regexp.MustCompile(`s\.jsonl:(\d) · .* · ([0-9a-f]{64})\n`).FindAllStringSubmatch(out, -1)
	if len(sums) != 2 {
		t.Fatalf("the calls only the other refuses have no sums: %s", out)
	}
	known := filepath.Join(home, "known")
	knows := func(text string) []string {
		if err := os.WriteFile(known, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return append([]string{"--known", known}, more...)
	}
	check("one of two known", 1, knows("# looked at\n\n"+sums[0][2]+"  it reads ls as a verb\n"), "known faults of it", "it reads ls as a verb", "the other guard refuses calls")
	check("both known", 0, knows(sums[0][2]+" a fault\n"+sums[1][2]+" a fault\n"), "only the other     0", "known faults of it 3\n  3: a fault\n")
	check("known without a reason", 2, knows(sums[0][2]+"\n"), "line 1 is no sha256 and a reason")
	check("no such list", 2, append([]string{"--known", known + "-not"}, more...), "--known: ")
	check("the other gets the role and the folder", 1, against(`in=$(cat); [ "$CLAUDE_PROJECT_DIR" = '`+root+`' ] && case $in in *'"agent_type":"backend-dev"'*|*vercel*|*date*) `+refuses+";; esac"),
		"only the other     1", "both refuse        2")
	check("the other is broken", 2, against("exit 1"), "no answer          5", "the other guard: exit status 1", "5 calls got no answer")
	check("a word without --", 2, []string{"/bin/sh"}, "goes after --")
	check("what was not asked", 0, against(same), "NOT ASKED: 0 file writes", "1 MCP calls (--tool mcp)", "calls older than 7 days", "any guard but the one named after --")
	check("no call", 2, []string{"--transcripts", t.TempDir()}, "no call was found")
	check("MCP calls", 0, []string{"--tool", "mcp"}, "1 calls", "main · s.jsonl:5 · mcp__vercel__update_project")
	check("more days", 0, []string{"--days", "30"}, "6 calls", "only this one      3")
	check("writes", 2, []string{"--tool", "write"}, "cannot be asked twice")
	check("no examples", 0, []string{"--show", "0"}, "ONLY THIS ONE refuses")
	if _, out, _ := runGuard("", "compare", "--show", "0"); strings.Contains(out, "vercel deploy") {
		t.Errorf("examples: %s", out)
	}
}

// A call that was not judged, by either guard, is no proof that the other can go.
func TestGuardCompareNamesWhatItSkipped(t *testing.T) {
	root := guardRoot(t)
	run := func(dir string) (int, string) {
		code, out, errOut := runGuard("", "compare", "--transcripts", dir)
		return code, out + errOut
	}
	line := func(content string) string {
		at, _ := time.Now().MarshalText()
		return `{"timestamp":"` + string(at) + `","cwd":"` + root + `","message":{"content":` + content + `}}` + "\n"
	}
	good := line(`[{"type":"tool_use","id":"g","name":"Bash","input":{"command":"ls"}}]`)
	for name, c := range map[string]struct {
		make func(dir string) error
		code int
		want string
	}{
		"nothing":     {func(string) error { return nil }, 0, "no answer          0"},
		"a torn line": {func(d string) error { return os.WriteFile(d+"/b.jsonl", []byte(`{"tool_use"`+"\n"), 0o644) }, 2, "b.jsonl:1: not in the form"},
		"another form": {func(d string) error {
			return os.WriteFile(d+"/b.jsonl", []byte(good+line(`{"type":"tool_use"}`)), 0o644)
		}, 2, "b.jsonl:2: not in the form"},
		"a file nobody may read": {func(d string) error { return os.WriteFile(d+"/b.jsonl", nil, 0) }, 2, "b.jsonl: cannot be read"},
		"a linked folder":        {func(d string) error { return os.Symlink(t.TempDir(), d+"/sub") }, 2, "sub: a link is not followed"},
		"a dead link":            {func(d string) error { return os.Symlink("nowhere", d+"/b.jsonl") }, 2, "b.jsonl: a link is not followed"},
		"a pipe":                 {func(d string) error { return syscall.Mkfifo(d+"/b.jsonl", 0o600) }, 2, "b.jsonl: not a file"},
		"an agent of no role": {func(d string) error { return os.WriteFile(d+"/agent-7.jsonl", []byte(good), 0o644) }, 0,
			"asked as unknown-subagent, because the transcript names no role (a reviewer is judged too mildly): 1\n  - agent-7.jsonl:1"},
		"a command that is no text": {func(d string) error {
			return os.WriteFile(d+"/b.jsonl", []byte(line(`[{"type":"tool_use","id":"h","name":"Bash","input":{"command":7}}]`)), 0o644)
		}, 2, "this guard: the hook payload cannot be read"},
		"an MCP command that is no text": {func(d string) error {
			return os.WriteFile(d+"/b.jsonl", []byte(line(`[{"type":"tool_use","id":"h","name":"mcp__x__y","input":{"command":7}}]`)), 0o644)
		}, 0, "1 MCP calls"},
	} {
		dir := t.TempDir()
		if err := errors.Join(os.WriteFile(dir+"/a.jsonl", []byte(good), 0o644), c.make(dir)); err != nil {
			t.Fatal(err)
		}
		if code, out := run(dir); code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, lacks %q:\n%s", name, code, c.want, out)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link+"/a.jsonl", []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := run(link); code != 0 || !strings.Contains(out, "1 calls") {
		t.Errorf("a project folder behind a link: %d\n%s", code, out)
	}
}

// This guard's own crash or timeout must not count as a refusal: it would
// hide a call that only the other one refuses.
func TestGuardCompareCountsItsOwnFaults(t *testing.T) {
	calls := []guardcmp.Call{{Tool: "Bash", Command: "ls", N: 1}}
	refuses := func([]byte) guardcmp.Answer { return guardcmp.Answer{Refused: true, Reason: "no"} }
	for name, open := range map[string]func() (*guard.Guard, error){
		"sleeps":  func() (*guard.Guard, error) { time.Sleep(time.Second); return nil, nil },
		"crashes": func() (*guard.Guard, error) { panic("no") },
	} {
		o := guard.Options{Open: open, Timeout: 20 * time.Millisecond, Now: time.Now}
		r := guardcmp.Compare(calls, thisGuard(o), refuses, guard.NewNames(nil), 1, 1, nil)
		if r.NoAnswer != 1 || r.BothRefuse != 0 || !strings.HasPrefix(r.NoAnswerWhy, "this guard: ") || r.Err() == nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// The output is pasted into notes: an example keeps no password.
func TestGuardCompareMasksItsExamples(t *testing.T) {
	root, dir := guardRoot(t), t.TempDir()
	key := "gh" + "p_" + strings.Repeat("a1B2", 9)
	var calls [][2]string
	for _, c := range []string{
		"PGPASSWORD=swordfish vercel deploy", "vercel deploy --token swordfish", "vercel x -u alice:swordfish", "vercel x https://alice:" + "swordfish" + "@example.com",
		"vercel x -H 'Authorization: swordfish'", "vercel x -H 'Authorization: Bearer swordfish'", "vercel x " + key, "mysql -uroot -pswordfish db", "sshpass -p swordfish ssh x", "sshpass -p 'a swordfish' ssh x", "docker login -p swordfish x", "zip -P swordfish a b",
		"redis-cli -a swordfish get x", "htpasswd -b f alice swordfish", "vercel --password 'a b swordfish'", "vercel --password a@swordfish", `PASS="a swordfish" vercel x`, "curl -H 'Cookie: a=b; c=swordfish' x",
		"openssl enc -k swordfish", "curl --user alice:swordfish x", `vercel --token "a\\"swordfish"`, "vercel x " + strings.Repeat("y ", 70) + key, "vercel x \\\n  --password \\\n  'swordfish'", "vercel " + strings.Repeat("long ", 100), "mkdir -p kept && vercel x",
	} {
		calls = append(calls, [2]string{"Bash", c})
	}
	for i := range calls { // every one of them is refused, to be an example
		calls[i][1] += " ; vercel x"
	}
	callsFile(t, dir+"/s.jsonl", root, time.Now(), calls...)
	_, out, _ := runGuard("", "compare", "--transcripts", dir, "--show", "40")
	if n := strings.Count(out, "main · "); n != len(calls) {
		t.Fatalf("%d examples:\n%s", n, out)
	}
	if strings.Contains(out, "swordfish") || strings.Contains(out, key[:8]) {
		t.Errorf("not masked\n%s", out)
	}
	if !strings.Contains(out, "mkdir -p kept") {
		t.Error("the folder of a mkdir -p is masked")
	}
	for l := range strings.Lines(out) {
		if len(l) > 260 {
			t.Errorf("a long line: %s", l)
		}
	}
}
