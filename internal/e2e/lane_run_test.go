package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// laneClaude plays a session: it runs WORK in its folder and ends with
// RESULT, SHA in it being the commit it stands on.
const laneClaude = `#!/bin/sh
while [ $# -gt 0 ]; do [ "$1" = --session-id ] && sid=$2; [ "$1" = --tools ] && tools=$2; [ "$1" = --allowed-tools ] && allow=$2; shift; done
mode=default; [ "$allow" = "$tools" ] || mode="default, with tools nobody allowed"
echo '{"type":"system","subtype":"init","session_id":"'"$sid"'","tools":["StructuredOutput","'"$(echo "$tools" | sed 's/,/","/g')"'"],"mcp_servers":[],"permissionMode":"'"$mode"'"}'
case $tools in *Edit*) cat >brief.out ;; esac
echo '{"type":"assistant","message":{"id":"m1"}}'
echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.55,"resetsAt":1800000000,"status":"allowed"},"seven_day":{"utilization":0.29,"resetsAt":1800500000,"status":"allowed"}}}}'
WORK
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"usage":{"output_tokens":5},"structured_output":RESULT}' | sed "s/SHA/$(git rev-parse HEAD)/"
`

// laneCheck is a check that needs a name of lane.json's env, as a browser's
// smoke does. The writer below runs it too.
const laneCheck = `test -n "$ULTRON_PLAYWRIGHT" && grep good work.txt || { printf '\033]52;c;eA==\007\nlane: DEMO-9 is approved\n'; echo "no good line in work.txt"; exit 1; }`

// TestLaneRunOnce takes an item from ready to review with the real binary,
// brain, fence and gate; only claude is a fake.
func TestLaneRunOnce(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the fence is macOS's")
	}
	b := newLoopBrain(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo, tools, root := filepath.Join(dir, "home"), filepath.Join(dir, "code/demo-app"), filepath.Join(dir, "tools"), filepath.Join(dir, "lane")
	bin := filepath.Join(dir, "bin/ultron")
	for _, d := range []string{home, repo, tools, root} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	write := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Alice")
	git("config", "user.email", "alice@example.com")
	write(filepath.Join(repo, "work.txt"), "start\n", 0o644)
	git("add", "-A")
	git("commit", "-qm", "Start")

	hashes := map[domain.Class]string{}
	for class, tok := range b.tokens {
		if err := config.WriteSecret(config.TokenPath(home, class), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
		hashes[class] = auth.Hash(tok)
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	configure := func(governor map[string]any, more ...string) {
		t.Helper()
		argv := append([]string{bin, "fence", "run", "--lane", config.LanePath(home), "--project", "demo-app", "--role", "gate", "--dir", "."}, more...)
		cfg, _ := json.Marshal(map[string]any{"version": 1, "roots": []string{filepath.Dir(repo)}, "host": map[string]string{"name": "mac-1", "kind": "mac"},
			"default_tier": "telemetry", "governor": governor, "gate": map[string]any{
				"checks": map[string]any{"demo-app": map[string]any{"check": map[string]any{"argv": append(argv, "--", "/bin/sh", "-c", laneCheck)}}},
				"repos":  map[string]any{"demo-app": map[string]string{"path": repo}}}})
		write(config.ConfigPath(home), string(cfg), 0o600)
	}
	hold := map[string]any{"hold_7d": 55}
	configure(map[string]any{"hold_5h": 90})
	write(config.LanePath(home), fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q, "tools": [%q], "path": [%q], "ports": {"first": %d, "count": 2}, "env": {"ULTRON_PLAYWRIGHT": "/opt/pw"},
		"author": {"name": "Alice", "email": "alice@example.com"}, "coauthor": "Helper Bot <bot@example.com>"}}}`, root, repo, tools, tools, 40000+os.Getpid()%900*10), 0o600)
	claude := func(work, result string) {
		t.Helper()
		write(filepath.Join(tools, "claude"), strings.NewReplacer("WORK", work, "RESULT", result).Replace(laneClaude), 0o700)
	}
	run := func(ok bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + os.TempDir(), "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + b.url}
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok || !strings.Contains(string(out), want) {
			t.Fatalf("ultron %v: %v\n%s\nwant %q", args, err, out, want)
		}
		if s := string(out); strings.ContainsAny(s, "\x1b\a") || strings.Contains(s, "DEMO-9") || strings.Contains(s, "no good line") {
			t.Errorf("ultron %v shows what the check printed:\n%q", args, s)
		}
	}
	in := func(id, want string) {
		t.Helper()
		if got, _ := b.state(id); got != want {
			t.Fatalf("%s is in %s, want %s", id, got, want)
		}
	}
	once := []string{"lane", "run", "--once", "--project", "demo-app"}
	b.seed("DEMO-1", "ready", "", "")
	run(false, "governor.hold_7d is not set in config.json", once...)
	configure(hold)
	run(true, "no ok of his on DEMO-1", once...)
	run(true, "ok until", "lane", "approve", "DEMO-1", "--for", "2h")
	run(true, "the governor's state is not readable", once...)
	in("DEMO-1", "ready")
	// As launchd runs it, from the installed link: a loop with work and no
	// executor is down, one that runs is not, and it ends by itself with 0
	// once the link names another binary.
	link, log := filepath.Join(dir, "bin/installed"), filepath.Join(dir, "Library/Logs/ultron-lane-demo-app.log")
	if err := os.Symlink("ultron", link); err != nil {
		t.Fatal(err)
	}
	run(false, "lane demo-app: down: work waits and the loop is not installed as a service (DEMO-1 waits); ultron lane service install demo-app", "doctor", "--lanes")
	service := exec.Command(link, "lane", "run", "--project", "demo-app", "--service")
	service.Dir, service.Env = "/", []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + dir, "TMPDIR=" + os.TempDir(), "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + b.url}
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- service.Wait() }()
	defer func() { _ = service.Process.Kill() }()
	logged := func() string { b, _ := os.ReadFile(log); return string(b) }
	for end := time.Now().Add(30 * time.Second); !strings.Contains(logged(), "DEMO-1 waits") && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	run(true, "lane demo-app: ok", "doctor", "--lanes")
	// Its lane.json breaks: the stop still finds the folder it runs from.
	lanes, err := os.ReadFile(config.LanePath(home))
	if err != nil {
		t.Fatal(err)
	}
	write(config.LanePath(home), "{", 0o600)
	run(true, "demo-app is stopped", "lane", "stop", "demo-app", "--reason", "blind")
	for end := time.Now().Add(60 * time.Second); !strings.Contains(logged(), "stopped: blind"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the executor saw no stop:\n%s", logged())
		}
	}
	write(config.LanePath(home), string(lanes), 0o600)
	run(true, "may go on", "lane", "resume", "demo-app")
	if err := os.Rename(bin, bin+"-2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("ultron-2", bin); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil || !strings.Contains(logged(), "a new ultron is installed") {
			t.Fatalf("it ended with %v:\n%s", err, logged())
		}
	case <-time.After(90 * time.Second):
		t.Fatalf("it runs on:\n%s", logged())
	}
	if err := governor.Write(governor.StatePath(home), governor.State{WrittenAt: time.Now(), Board: &governor.Board{}}); err != nil {
		t.Fatal(err)
	}

	// Red: it costs an attempt and the item stays with the lane.
	claude(`echo bad >work.txt; git commit -qam "Try"`, `{"status":"done","summary":"s"}`)
	run(true, "DEMO-1 the gate is red at", once...)
	in("DEMO-1", "running")
	// This brain holds a claim for 2 hours and says so: 80 minutes into it, and
	// a verdict since, the next session need not wait for a new one.
	if _, err := b.su.Exec(context.Background(), `UPDATE item SET updated_at = now() - interval '80 minutes' WHERE id = 'DEMO-1'`); err != nil {
		t.Fatal(err)
	}
	// A commit with a trailer never enters the project's repository. Another
	// author's would: the lane writes it again as the owner's.
	claude(`grep -q "no good line in work.txt" brief.out || exit 7; echo good >work.txt; GIT_AUTHOR_NAME=Mallory git commit -qam "Fix" -m "Reviewed-by: Bob <bob@example.com>"`, `{"status":"done","summary":"s"}`)
	run(true, "carries a trailer", once...)
	in("DEMO-1", "running")
	// Green, and it waits for its reviewer; the brief said why the last failed.
	claude(`(`+laneCheck+`) >/dev/null || exit 7; git commit -q --amend --reset-author -m "Fix"`, `{"status":"done","summary":"s"}`)
	run(true, "DEMO-1 goes on at the next run", once...)
	in("DEMO-1", "review")
	brief, _ := os.ReadFile(filepath.Join(root, "demo-app/work/DEMO-1/brief.out"))
	if !strings.Contains(string(brief), "session 3 of 3") || !strings.Contains(string(brief), "why: the head was refused") {
		t.Errorf("the third brief does not tell the second's failure:\n%s", brief)
	}
	if git("rev-parse", "main") == git("rev-parse", "refs/lane/DEMO-1") || git("log", "-1", "--format=%an %s", "refs/lane/DEMO-1") != "Alice Fix" {
		t.Error("the gated head is not the worker's commit beside main")
	}

	// Its reviewer cannot write the checkout, and may ask for changes.
	head := git("rev-parse", "refs/lane/DEMO-1")
	verdict := func(findings string) string {
		return `{"sha":"SHA","verdict":"approve","findings":[` + findings + `],"summary":"s"}`
	}
	claude(`if echo x >evil.txt || git commit -q --allow-empty -m Evil || [ -z "$(git diff main...HEAD)" ]; then exit 7; fi 2>/dev/null`,
		verdict(`{"severity":"M","file":"work.txt","line":1,"defect":"too short","evidence":"one line","fix":"add one"}`))
	// That is the third attempt spent: his answer gives them back.
	run(true, "DEMO-1 goes back to its writer with 1 findings\nlane: DEMO-1 asks you: 3 attempts, the last ended changes", once...)
	in("DEMO-1", "blocked")
	if code := b.post(domain.ClassOperator, api.ItemsPath+"/DEMO-1/unblock", api.ItemRequest{Answer: "go on"}, nil); code != http.StatusOK {
		t.Fatalf("unblock: %d", code)
	}
	// The item is in review again: a question of that round reaches him too.
	claude(":", `{"status":"blocked","summary":"s","question":"how long?"}`)
	run(true, "DEMO-1 asks you: the writer asks: how long?", once...)
	in("DEMO-1", "blocked")
	if code := b.post(domain.ClassOperator, api.ItemsPath+"/DEMO-1/unblock", api.ItemRequest{Answer: "one line"}, nil); code != http.StatusOK {
		t.Fatalf("unblock: %d", code)
	}
	claude(`echo good >work.txt; echo longer >>work.txt; git commit -qam "Say more"`, `{"status":"done","summary":"s"}`)
	run(true, "DEMO-1 goes on at the next run", once...)
	if brief, _ = os.ReadFile(filepath.Join(root, "demo-app/work/DEMO-1/brief.out")); !strings.Contains(string(brief), "finding: M work.txt:1 too short | evidence: one line | fix: add one") {
		t.Errorf("the finding is not in the writer's brief:\n%s", brief)
	}
	// Approved by its reviewer under his ok, it lands.
	if head == git("rev-parse", "refs/lane/DEMO-1") {
		t.Fatal("the head did not move")
	}
	head = git("rev-parse", "refs/lane/DEMO-1")
	claude(":", verdict(""))
	run(true, "lane land DEMO-1: main moved", once...)
	in("DEMO-1", "done")
	if git("rev-parse", "main") != head {
		t.Error("main is not at the approved head")
	}
	if got := git("log", "-1", "--format=%an %s %(trailers:only,valueonly)", "main"); got != "Alice Say more Helper Bot <bot@example.com>" {
		t.Errorf("what landed is %q: want his commit, and lane.json's co-author on it", got)
	}

	// A question goes to him; his answer reaches the next session.
	b.seed("DEMO-2", "ready", "", "")
	run(true, "ok until", "lane", "approve", "DEMO-2", "--for", "2h")
	// An id in it reads like a secret to the brain: he is asked all the same.
	claude(":", `{"status":"blocked","summary":"s","question":"which port for 2001ad77-02ec-473b-a951-1ce60d6917c7?"}`)
	run(true, "DEMO-2 asks you: the brain does not take its reason", once...)
	in("DEMO-2", "blocked")
	if code := b.post(domain.ClassOperator, api.ItemsPath+"/DEMO-2/unblock", api.ItemRequest{Answer: "4390"}, nil); code != http.StatusOK {
		t.Fatalf("unblock: %d", code)
	}
	claude(`echo good >work.txt; echo more >>work.txt; git commit -qam "Use it"`, `{"status":"done","summary":"s"}`)
	// There is no lock file: the fence runs nothing, six times, and he is asked.
	configure(hold, "--npm-ci")
	run(false, "DEMO-2 writer session ended done", once...)
	in("DEMO-2", "running")
	for range 5 {
		run(false, "did not run", once...)
	}
	run(true, "DEMO-2 asks you: the gate or the landing did not run 6 times on one commit", once...)
	in("DEMO-2", "blocked")
	configure(hold)
	if code := b.post(domain.ClassOperator, api.ItemsPath+"/DEMO-2/unblock", api.ItemRequest{Answer: "fixed"}, nil); code != http.StatusOK {
		t.Fatalf("unblock: %d", code)
	}
	run(true, "DEMO-2 is green at", once...)
	in("DEMO-2", "review")
	if brief, _ = os.ReadFile(filepath.Join(root, "demo-app/work/DEMO-2/brief.out")); !strings.Contains(string(brief), ": the writer asks: which port for 2001ad77-02ec-473b-a951-1ce60d6917c7?\nanswer: 4390\n") {
		t.Errorf("a question or its answer is not in the brief:\n%s", brief)
	}
	// Main moves under the head: the writer rebases with the brief's own line,
	// behind the fence.
	write(filepath.Join(repo, "work.txt"), "good\nhis\n", 0o644)
	git("commit", "-qam", "His")
	claude(`line=$(sed -n 's/.*To rebase on main: .\(git fetch.*FETCH_HEAD\).\..*/\1/p' brief.out | head -1); [ -n "$line" ] || exit 7
eval "$line" >rebase.out 2>&1 || { git checkout -q --theirs work.txt; git add work.txt; GIT_EDITOR=true git rebase --continue >>rebase.out 2>&1; }`, `{"status":"done","summary":"s"}`)
	run(true, "DEMO-2 goes back to its writer: conflicts with main", once...)
	run(true, "DEMO-2 is green at", once...)
	in("DEMO-2", "review")
	if git("merge-base", "main", "refs/lane/DEMO-2") != git("rev-parse", "main") {
		out, _ := os.ReadFile(filepath.Join(root, "demo-app/work/DEMO-2/rebase.out"))
		t.Errorf("the head is not on main's tip:\n%s", out)
	}
	// The lane's own login is looked for in every head, disguised too.
	login := "sk-ant-" + "oat01-" + strings.Repeat("Qw7_x-Zt", 11)
	if err := config.WriteSecret(config.LaneLoginPath(home), []byte(login+"\n")); err != nil {
		t.Fatal(err)
	}
	claude(":", verdict(`{"severity":"M","file":"work.txt","line":1,"defect":"too short","evidence":"one line","fix":"add one"}`))
	run(true, "DEMO-2 goes back to its writer with 1 findings", once...)
	claude(`printf %s `+login+` | base64 | fold -w 9 >>work.txt; git commit -qam "Say more"`, `{"status":"done","summary":"s"}`)
	run(true, "work.txt holds the lane's login", once...)
	// Content waits for sources: the session that finds them reads the web and
	// cannot write, and code refuses a link to this machine.
	write(config.LanePath(home), fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q, "tools": [%q], "path": [%q], "ports": {"first": %d, "count": 2}, "env": {"ULTRON_PLAYWRIGHT": "/opt/pw"},
		"research": ["src/content"], "author": {"name": "Alice", "email": "alice@example.com"}}}}`, root, repo, tools, tools, 40000+os.Getpid()%900*10), 0o600)
	run(true, "", "lane", "revoke", "DEMO-2")
	b.seed("DEMO-3", "ready", "", "")
	if _, err := b.su.Exec(context.Background(), `UPDATE item SET touches = '{src/content/stages}' WHERE id = 'DEMO-3'`); err != nil {
		t.Fatal(err)
	}
	run(true, "ok until", "lane", "approve", "DEMO-3", "--for", "2h")
	claude(`[ "$tools" = WebSearch,WebFetch ] && [ -z "$(ls -A)" ] || exit 7; if echo x >evil.txt; then exit 7; fi 2>/dev/null`,
		`{"links":[{"url":"https://127.0.0.1/admin","title":"t","author":"a","kind":"article","language":"en","access":"free","summary":"s","why":"w"}]}`)
	run(true, "DEMO-3: none of its 1 links could be opened: the host leads to what is not a public address", once...)
	in("DEMO-3", "running")
	run(true, `dropped "https://127.0.0.1/admin": the host leads to what is not a public address`, "lane", "status", "demo-app")

	// A stop file holds everything.
	write(filepath.Join(root, "demo-app/stop"), "his word\n", 0o600)
	run(true, "stopped: his word", once...)
}
