package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// publishGit stands before git: it takes the one GitHub address to a local
// repository, writes down what it was called with, and lets no other out.
const publishGit = `#!/bin/sh
case "$*" in
*https://github.com/alice/demo-app*)
  { echo "argv $*"; env | sed 's/^/env /'; } >>LOG
  for a; do shift; [ "$a" = https://github.com/alice/demo-app ] && a=BARE; set -- "$@" "$a"; done
  GIT_ALLOW_PROTOCOL=file exec REAL "$@" ;;
*https:*|*http:*|*ssh:*) echo "a test asked for the network: $*" >&2; exit 9 ;;
esac
exec REAL "$@"
`

// publishWorld is a home, a project and its public repository, for the real
// binary.
type publishWorld struct {
	b                             *loopBrain
	dir, home, repo, log, journal string
	write                         func(path, text string, mode os.FileMode)
	read                          func(path string) string
	git                           func(in string, args ...string) string
	lane                          func(more string)
	run                           func(ok bool, want string, args ...string)
	ready                         func(id, file string) (head string)
	land                          func(id string) (head string)
	has                           func(want string)
	bare                          string
}

func newPublishWorld(t *testing.T, build ...string) publishWorld {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the executor's sweep is macOS's")
	}
	b := newLoopBrain(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo, bare := filepath.Join(dir, "home"), filepath.Join(dir, "code/demo-app"), filepath.Join(dir, "public.git")
	bin, log, journal := filepath.Join(dir, "bin/ultron"), filepath.Join(dir, "git.log"), filepath.Join(dir, "lane/demo-app/journal.jsonl")
	write := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string { b, _ := os.ReadFile(path); return string(b) }
	if out, err := exec.Command("go", slices.Concat([]string{"build", "-o", bin}, build, []string{"github.com/DanielSilva33/ultron/cmd/ultron"})...).CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "shim/git"), strings.NewReplacer("LOG", log, "BARE", bare, "REAL", real).Replace(publishGit), 0o755)
	write(filepath.Join(dir, "shim/gh"), "#!/bin/sh\nexit 1\n", 0o755)
	write(filepath.Join(repo, "work.txt"), "start\n", 0o644)
	git := func(in string, args ...string) string {
		t.Helper()
		cmd := exec.Command(real, args...)
		cmd.Dir, cmd.Env = in, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "config", "user.name", "Alice")
	git(repo, "config", "user.email", "alice@example.com")
	git(repo, "add", "-A")
	git(repo, "commit", "-qm", "Start")
	git(dir, "init", "-q", "--bare", "-b", "main", bare)
	git(bare, "config", "receive.autogc", "false") // else it tidies up while the folder is removed
	git(bare, "config", "maintenance.auto", "false")
	git(repo, "push", "-q", bare, "main")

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
	cfg, _ := json.Marshal(map[string]any{"version": 1, "roots": []string{filepath.Dir(repo)}, "host": map[string]string{"name": "mac-1", "kind": "mac"},
		"default_tier": "telemetry", "governor": map[string]any{"hold_7d": 55}, "never_publish": []string{"other-org"},
		"gate": map[string]any{"checks": map[string]any{}, "repos": map[string]any{"demo-app": map[string]string{"path": repo}}}})
	write(config.ConfigPath(home), string(cfg), 0o600)
	lane := func(more string) {
		t.Helper()
		write(config.LanePath(home), fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q, "ports": {"first": %d, "count": 2}%s}}}`,
			filepath.Join(dir, "lane"), repo, 40000+os.Getpid()%900*10, more), 0o600)
	}
	run := func(ok bool, want string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = []string{"PATH=" + filepath.Join(dir, "shim") + ":" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + os.TempDir(), "ULTRON_HOME=" + home,
			"ULTRON_BRAIN_URL=" + b.url, "CALLERS_CANARY=1"}
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok || !strings.Contains(string(out), want) {
			t.Fatalf("ultron %v: %v\n%s\nwant %q", args, err, out, want)
		}
	}
	ready := func(id, file string) (head string) {
		t.Helper()
		git(repo, "checkout", "-q", "-b", "item/"+id)
		write(filepath.Join(repo, file), "x\n", 0o644)
		git(repo, "add", "-A")
		git(repo, "commit", "-qm", "Add "+id)
		head = git(repo, "rev-parse", "HEAD")
		git(repo, "update-ref", "refs/lane/"+id, head) // as the executor's take leaves it
		git(repo, "checkout", "-q", "main")
		b.seed(id, "review", "run-w", head)
		run(true, "ok until", "lane", "approve", id, "--for", "2h")
		return head
	}
	land := func(id string) (head string) {
		t.Helper()
		head = ready(id, id+".txt")
		run(true, "main moved", "lane", "land", id, "--sha", head, "--by", "run-r")
		return head
	}
	has := func(want string) {
		t.Helper()
		if got := git(bare, "rev-parse", "main"); got != want {
			t.Errorf("the address has %.12s, want %.12s", got, want)
		}
	}

	return publishWorld{b: b, dir: dir, home: home, repo: repo, bare: bare, log: log, journal: journal,
		write: write, read: read, git: git, lane: lane, run: run, ready: ready, land: land, has: has}
}

// TestLanePublish: with no address nothing leaves; with one, what lands is
// sent by hand or by the executor, by the real binary.
func TestLanePublish(t *testing.T) {
	w := newPublishWorld(t)
	b, home, repo, log, journal := w.b, w.home, w.repo, w.log, w.journal
	write, read, git, lane, run, ready, land, has := w.write, w.read, w.git, w.lane, w.run, w.ready, w.land, w.has
	start := git(repo, "rev-parse", "main")
	lane("")
	land("DEMO-1")
	run(false, "has no publish address in lane.json", "lane", "publish", "demo-app")
	run(true, "nothing to do", "lane", "run", "--once", "--project", "demo-app")
	has(start)
	if s := read(log); s != "" || strings.Contains(read(journal), `"owed"`) {
		t.Errorf("with no address:\n%s\n%s", s, read(journal))
	}

	lane(`, "publish": "https://github.com/alice/demo-app"`)
	run(true, "publish: nothing was ever published", "lane", "status")
	run(true, "nothing is owed", "lane", "publish", "demo-app")
	second := land("DEMO-2")
	run(true, "DEMO-2 landed and is not published ("+second[:12]+"), its first try comes", "lane", "status", "demo-app")
	run(true, "", "halt", "--reason", "x")
	run(false, "halted", "lane", "publish", "demo-app")
	has(start)
	if err := os.Remove(filepath.Join(home, "halt")); err != nil {
		t.Fatal(err)
	}
	run(true, "DEMO-2 is published", "lane", "publish", "demo-app")
	has(second)
	third := land("DEMO-3")
	run(true, "DEMO-3 is published", "lane", "run", "--once", "--project", "demo-app")
	has(third)
	run(true, third[:12]+" was published", "lane", "status")

	// A hit is listed with the word that lets it out, and only that word does.
	// It is in a commit of his own on main: one of an item does not land.
	write(filepath.Join(repo, "own.txt"), "10.1.2.3\n", 0o644)
	git(repo, "add", "-A")
	git(repo, "commit", "-qm", "Add my own")
	own := git(repo, "rev-parse", "HEAD")
	fourth := land("DEMO-4")
	word := own + ":private-address:own.txt"
	run(false, "found: commit "+own[:12]+": own.txt holds a private address  --accept "+word+"\n", "lane", "publish", "demo-app")
	run(false, "wants COMMIT:RULE:PLACE", "lane", "publish", "demo-app", "--accept", own[:12])
	run(false, "no hit in what is to be sent is ", "lane", "publish", "--accept", own+":hex:own.txt", "demo-app")
	has(third)
	run(true, "DEMO-4 is published", "lane", "publish", "demo-app", "--accept", word)
	has(fourth)
	if s := read(journal); !strings.Contains(s, `"kind":"accepted","head":"`+own+`","why":"private-address:own.txt","by":"`) {
		t.Errorf("his word is not in the journal:\n%s", s)
	}

	// One that asks him first owes nothing until he says yes.
	fifth := ready("DEMO-5", "docker/a")
	run(false, "held, the item asks: hold @", "lane", "land", "DEMO-5", "--sha", fifth, "--by", "run-r")
	run(true, "nothing is owed", "lane", "publish", "demo-app")
	run(true, "", "item", "unblock", "DEMO-5", "--answer", "yes")
	run(true, "main moved", "lane", "land", "DEMO-5", "--sha", fifth, "--by", "run-r")
	run(true, "DEMO-5 is published", "lane", "run", "--once", "--project", "demo-app")
	has(fifth)

	pushes := 0
	for _, l := range strings.Split(read(log), "\n") {
		if strings.HasPrefix(l, "argv ") && strings.Contains(l, " push ") {
			pushes++
			if !regexp.MustCompile(` push .*https://github\.com/alice/demo-app [0-9a-f]{40}:refs/heads/main$`).MatchString(l) || strings.Contains(l, "force") ||
				!strings.Contains(l, "gh' auth git-credential") || !strings.Contains(l, "http.followRedirects=false") {
				t.Errorf("sent with %s", l)
			}
		}
		if name, _, _ := strings.Cut(strings.TrimPrefix(l, "env "), "="); strings.HasPrefix(l, "env ") &&
			!strings.HasPrefix(name, "GIT_") && !strings.Contains(" PATH HOME LC_ALL PWD SHLVL _ OLDPWD ", " "+name+" ") {
			t.Errorf("git has %s of its caller", name)
		}
	}
	if pushes != 4 {
		t.Errorf("%d sends, want 4", pushes)
	}

	// His own sends name their process; the executor's do not.
	if n := strings.Count(read(journal), `"kind":"sending"`); n != 4 {
		t.Errorf("%d sends by hand are in the journal, want 4:\n%s", n, read(journal))
	}

	// A commit made by hand never went through the take: it does not land here.
	byHand := ready("DEMO-6", "DEMO-6.txt")
	git(repo, "update-ref", "-d", "refs/lane/DEMO-6")
	run(false, "is not the head the lane wrote for DEMO-6", "lane", "land", "DEMO-6", "--sha", byHand, "--by", "run-r")
	if got := git(repo, "rev-parse", "main"); got != fifth {
		t.Errorf("main moved to %.12s", got)
	}

	if err := config.WriteSecret(config.TokenPath(home, domain.ClassOperator), []byte(b.tokens[domain.ClassAgent]+"\n")); err != nil {
		t.Fatal(err)
	}
	run(false, "needs the operator token", "lane", "publish", "demo-app")
}
