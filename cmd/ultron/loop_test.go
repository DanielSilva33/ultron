package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// loopBrain starts the built brain on a migrated scratch database, with one
// token per class written under home, and returns its address. env adds to the
// brain's own.
func loopBrain(t *testing.T, bin, home string, env ...string) string {
	t.Helper()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(context.Background(), su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	// The row an ingested session of the project leaves: a signal report
	// is refused without it.
	if _, err := su.Exec(context.Background(), `INSERT INTO project (slug) VALUES ('demo-app')`); err != nil {
		t.Fatal(err)
	}
	hashes := map[domain.Class]string{}
	for _, c := range []domain.Class{domain.ClassEdge, domain.ClassAgent, domain.ClassOperator} {
		tok, err := auth.Generate(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
		hashes[c] = auth.Hash(tok)
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	pw := os.Getenv("ULTRON_TEST_DATABASE_PASSWORD_FILE")
	if pw == "" {
		pw = filepath.Join(home, "absent")
	}
	as := func(role string) string {
		u, _ := neturl.Parse(db.URL)
		q := u.Query()
		q.Set("role", role)
		u.RawQuery = q.Encode()
		return u.String()
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(bin, "serve")
	cmd.Env = append(baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home, "ULTRON_LISTEN="+addr,
		"ULTRON_DATABASE_URL="+as("ultron_app"), "ULTRON_DATABASE_PASSWORD_FILE="+pw,
		"ULTRON_RO_DATABASE_URL="+as("ultron_ro"), "ULTRON_RO_PASSWORD_FILE="+pw,
		"ULTRON_TOKEN_HASHES_FILE="+config.TokenHashesPath(home)), env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		select {
		case err := <-exited:
			t.Fatalf("serve exited before /healthz answered: %v\n%s", err, out.String())
		default:
		}
		if resp, err := client.Get("http://" + addr + "/healthz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return addr
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/healthz never answered 200\n%s", out.String())
		}
	}
}

// ULT-A1: the first loop, whole, through the built binary, a
// real brain on real Postgres and a real repository. A failing doctor check
// files one proposed item; the operator approves it; an agent claims it; a
// red gate cannot reach review; a green one does; a verdict on the gated
// head takes it to landing; the merge, proven with git, takes it to done.
// The same signal seen again files nothing.
func TestFirstLoopEndToEnd(t *testing.T) {
	bin := buildUltron(t)
	root := t.TempDir()
	home, bad, code, gitHome := filepath.Join(root, "home"), filepath.Join(root, "bad"), filepath.Join(root, "code"), filepath.Join(root, "githome")
	repo := filepath.Join(code, "demo-app")
	for _, d := range []string{home, bad, repo, gitHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gate, _ := json.Marshal(map[string]any{"lock": filepath.Join(root, "gate.lock"), "lock_wait": "5s",
		"checks": map[string]any{"demo-app": map[string]any{"check": map[string]any{"argv": []string{"/bin/sh", "-c", "test -f ok.txt"}}}},
		"repos":  map[string]any{"demo-app": map[string]any{"path": repo}}})
	cfg := strings.TrimSuffix(strings.Replace(goodConfig, "/Users/alice/code", code, 1), "}") + `,"gate":` + string(gate) + "}"
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := loopBrain(t, bin, home)
	// The home whose config check fails: a truncated file, the same agent token.
	if err := os.WriteFile(config.ConfigPath(bad), []byte(`{"version":1`), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, err := config.ReadSecret(config.TokenPath(home, domain.ClassAgent))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(bad, domain.ClassAgent), []byte(tok+"\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", gitHome)
	t.Setenv("XDG_CONFIG_HOME", gitHome)

	// ultron runs the binary in the repository and checks its exit code.
	ultronIn := func(h string, exit int, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = repo
		cmd.Env = baseEnv("HOME="+gitHome, "XDG_CONFIG_HOME="+gitHome, "ULTRON_HOME="+h, "ULTRON_BRAIN_URL=http://"+addr)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		got := 0
		if errors.As(err, &ee) {
			got = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("ultron %v: %v", args, err)
		}
		if got != exit {
			t.Fatalf("ultron %v: exit %d, want %d\n%s", args, got, exit, out)
		}
		return string(out)
	}
	ultron := func(exit int, args ...string) string { t.Helper(); return ultronIn(home, exit, args...) }
	items := func() (its []api.Item) {
		t.Helper()
		if err := json.Unmarshal([]byte(ultron(0, "item", "ls", "--project", "demo-app", "--json")), &its); err != nil {
			t.Fatal(err)
		}
		return its
	}
	show := func(id string) (d api.ItemDetail) {
		t.Helper()
		if err := json.Unmarshal([]byte(ultron(0, "item", "show", id, "--json")), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	state := func(id, want string) {
		t.Helper()
		if d := show(id); d.State != want {
			t.Fatalf("%s is in %s, want %s", id, d.State, want)
		}
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if out := ultron(1, args...); !strings.Contains(out, want) {
			t.Fatalf("ultron %v: %q, want a refusal holding %q", args, out, want)
		}
	}

	// 1. The failing check files one proposed item; seen again, none.
	if len(items()) != 0 {
		t.Fatal("the project starts with items")
	}
	for i, want := range []string{"seen 1 time(s)", "seen 2 time(s)"} {
		if out := ultronIn(bad, 1, "doctor", "--config", "--signal", "demo-app"); !strings.Contains(out, "signal: doctor/config "+want) {
			t.Fatalf("doctor run %d: %q, want %q", i+1, out, want)
		}
		if its := items(); len(its) != 1 || its[0].State != "proposed" {
			t.Fatalf("after doctor run %d: %d item(s) %+v, want one proposed", i+1, len(its), its)
		}
	}
	id := items()[0].ID

	// 2. The operator approves it and completes the spec; an agent claims it.
	ultron(0, "item", "approve", id)
	ultron(0, "item", "set", id, "--goal", "the config check passes", "--accept", "doctor --config exits 0", "--class", "small", "--check", "check")
	state(id, "ready")
	ultron(0, "item", "claim", id, "--holder", "run-1")
	state(id, "running")

	// 3. The work: a branch whose first head fails the check.
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	gitIn(t, repo, "checkout", "-q", "-b", "item")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "a head that fails")
	red := gitIn(t, repo, "rev-parse", "HEAD")
	if out := ultron(gateExitRed, "gate", id); !strings.Contains(out, "@"+red+": red") {
		t.Fatalf("the red gate printed %q", out)
	}
	state(id, "running")
	refused("a verdict does not apply to an item in running", "item", "review", id, "--sha", red, "--verdict", "approve")
	refused(id+" has no approved head: "+red[:12]+" is red, the item in running", "item", "land", id)
	state(id, "running")

	// 4. A green head reaches review, and a verdict is about that head only.
	if err := os.WriteFile(filepath.Join(repo, "ok.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "ok.txt")
	gitIn(t, repo, "commit", "-q", "-m", "the fix")
	green := gitIn(t, repo, "rev-parse", "HEAD")
	if out := ultron(gateExitGreen, "gate", id); !strings.Contains(out, "@"+green+": green, item moved to review") {
		t.Fatalf("the green gate printed %q", out)
	}
	state(id, "review")
	refused("the verdict is for "+red[:12]+", the gated head is "+green[:12], "item", "review", id, "--sha", red, "--verdict", "approve")

	// 5. A head nobody approved does not land, and neither does an approved
	// one main does not hold; the verdict, the merge, then the proof does.
	gitIn(t, repo, "checkout", "-q", "main")
	refused(id+" has no approved head", "item", "land", id)
	state(id, "review")
	if out := ultron(0, "item", "review", id, "--sha", green, "--verdict", "approve"); !strings.Contains(out, "approve, item moved to landing") {
		t.Fatalf("the verdict printed %q", out)
	}
	state(id, "landing")
	refused("not landed: main", "item", "land", id)
	gitIn(t, repo, "merge", "-q", "--no-ff", "-m", "merge the item", "item")
	merge := gitIn(t, repo, "rev-parse", "HEAD")
	if out := ultron(0, "item", "land", id); !strings.Contains(out, "local main holds "+green[:12]+" at "+merge[:12]+", item moved to done") {
		t.Fatalf("the landing printed %q", out)
	}
	d := show(id)
	if d.State != "done" || d.LandedSHA == nil || *d.LandedSHA != merge {
		t.Fatalf("the item: %s, landed %v; want done at %s", d.State, d.LandedSHA, merge)
	}
	if out := ultron(0, "item", "show", id); !strings.Contains(out, "watch by brain (gate), main read from the local repository") {
		t.Errorf("item show does not say where main was read:\n%s", out)
	}
	var ops []string
	for _, ev := range d.Events {
		ops = append(ops, ev.Op)
	}
	if want := []string{"claim", "review", "land", "watch", "done"}; len(ops) < len(want) || !slices.Equal(ops[len(ops)-len(want):], want) || ops[0] != "propose" {
		t.Errorf("the journal: %v; want propose first and %v last", ops, want)
	}
	// 6. The whole loop made one item, and landing it again changes nothing.
	if out := ultron(0, "item", "land", id); !strings.Contains(out, "already done, landed at "+merge[:12]) {
		t.Errorf("a second landing printed %q", out)
	}
	if its := items(); len(its) != 1 || its[0].ID != id {
		t.Errorf("the project holds %d item(s) %+v, want the one", len(its), its)
	}
}
