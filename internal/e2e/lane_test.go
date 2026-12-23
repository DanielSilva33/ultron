package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// The whole way with the real binary, brain and git: no ok, his ok, a held
// change to the gate, his yes, main moved and the item done.
func TestLaneApproveAndLand(t *testing.T) {
	b := newLoopBrain(t)
	dir := t.TempDir()
	home, code, bin := filepath.Join(dir, "home"), filepath.Join(dir, "code"), filepath.Join(dir, "lanebin")
	repo := filepath.Join(code, "demo-app")
	for _, d := range []string{home, repo} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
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
	script := func(text, msg string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(repo, "scripts"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "scripts/check.sh"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-qm", msg)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Alice")
	git("config", "user.email", "alice@example.com")
	tip := script("npm test\n", "Start")
	git("checkout", "-q", "-b", "item/DEMO-1")
	head := script("npm run check\n", "Rename the check")
	git("checkout", "-q", "main")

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
	cfg, _ := json.Marshal(map[string]any{"version": 1, "roots": []string{code}, "host": map[string]string{"name": "mac-1", "kind": "mac"},
		"default_tier": "telemetry", "gate": map[string]any{"checks": map[string]any{}, "repos": map[string]any{"demo-app": map[string]string{"path": repo}}}})
	if err := os.WriteFile(config.ConfigPath(home), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	b.seed("DEMO-1", "review", "run-w", head)

	run := func(ok bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + b.url}
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok || !strings.Contains(string(out), want) {
			t.Fatalf("ultron %v: %v\n%s\nwant %q", args, err, out, want)
		}
	}
	at := func(want, state string) {
		t.Helper()
		if got := git("rev-parse", "main"); got != want {
			t.Errorf("main is at %.12s, want %.12s", got, want)
		}
		if got, _ := b.state("DEMO-1"); got != state {
			t.Errorf("the item is in %s, want %s", got, state)
		}
	}
	land := []string{"lane", "land", "DEMO-1", "--sha", head, "--by", "run-r"}
	run(false, "no live ok", land...)
	run(false, "lane_until", "lane", "approve", "DEMO-1", "--for", "1000h")
	run(true, "DEMO-1 review  ok until ", "lane", "approve", "DEMO-1", "--for", "2h")
	run(true, "no ok", "lane", "revoke", "DEMO-1")
	run(false, "no live ok", land...)
	run(false, "not found", "lane", "approve", "DEMO-1", "DEMO-9") // the first keeps its ok
	run(false, "not on the lane's list", land...)                  // no lane.json: no project
	laneFile := fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q, "ports": {"first": %d, "count": 10}}}}`, filepath.Join(dir, "lane"), repo, 40000+os.Getpid()%900*10)
	if err := os.WriteFile(config.LanePath(home), []byte(laneFile), 0o600); err != nil {
		t.Fatal(err)
	}
	run(false, "held: scripts/check.sh +1/-1", land...)
	at(tip, "blocked")
	run(true, "ok until", "item", "ls", "--project", "demo-app")
	run(true, "DEMO-1 review", "item", "unblock", "DEMO-1", "--answer", "yes")
	at(tip, "review")

	// Main moved: the approved head waits, and the rebased one lands from
	// landing with a question, a gate and an approval of its own.
	if err := os.WriteFile(filepath.Join(repo, "mine.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "Mine")
	tip = git("rev-parse", "main")
	run(false, "gave no result (exit 3)", land...)
	at(tip, "landing")
	git("rebase", "-q", "main", "item/DEMO-1")
	head = git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	land[4] = head
	run(false, "the item asks: hold @"+head, land...)
	run(true, "DEMO-1 landing", "item", "unblock", "DEMO-1", "--answer", "yes")
	run(false, "the gated head is", land...)
	at(tip, "landing")
	if code := b.post(domain.ClassEdge, api.ItemsPath+"/DEMO-1/gate", loopGate(head, "check", "green"), nil); code != http.StatusOK {
		t.Fatalf("gate the rebased head: %d", code)
	}
	run(true, "", "halt", "--reason", "x")
	run(false, "halted: main stays", land...)
	at(tip, "landing")
	if err := os.Remove(filepath.Join(home, "halt")); err != nil {
		t.Fatal(err)
	}
	// It is approved and waits for nothing but the move: he refuses it by hand.
	run(true, "your own word, which ends every approval", "item", "review", "DEMO-1", "--sha", head, "--verdict", "changes", "--why", "not on a Friday")
	run(false, "operator asked for changes (line ", land...)
	run(false, "has no approved head", "item", "land", "DEMO-1")
	at(tip, "landing")
	run(true, "your own word, which opens the way", "item", "review", "DEMO-1", "--sha", head, "--verdict", "approve")
	run(true, "main moved", land...)
	at(head, "done")

	// An agent's token in the operator's place gives no ok.
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassOperator), []byte(b.tokens[domain.ClassAgent]+"\n")); err != nil {
		t.Fatal(err)
	}
	run(false, "needs the operator token", "lane", "approve", "DEMO-1")
}
