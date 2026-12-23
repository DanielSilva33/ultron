package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// writeTokens writes distinct agent and operator tokens, so a test that sees
// the agent one proves the default picked it over a readable operator file.
func writeTokens(t *testing.T, home string) {
	t.Helper()
	hashes := map[domain.Class]string{}
	for c, tok := range map[domain.Class]string{domain.ClassAgent: "ult_agent_test", domain.ClassOperator: "ult_operator_test"} {
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
		hashes[c] = auth.Hash(tok)
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
}

// lockOperator makes the operator file unreadable for the rest of the test.
func lockOperator(t *testing.T, home string) {
	t.Helper()
	p := config.TokenPath(home, domain.ClassOperator)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
}

// The doctor checks that read the brain send the agent token, and still
// run with the operator file unreadable.
func TestDoctorReadsWithAgentToken(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, bearerOf(r))
		_ = json.NewEncoder(w).Encode([]api.AgentRun{})
	}))
	defer srv.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "demo-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := strings.Join(attrfix.Demo("s1", "/Users/alice/code/demo-app"), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, locked := range []bool{false, true} {
		if locked {
			lockOperator(t, home)
		}
		auths = nil
		var out bytes.Buffer
		// Both fail on the empty brain answer, after the authenticated read.
		perr := parityCheck(context.Background(), home, root, srv.URL, "s1", &out)
		aerr := attributionCheck(context.Background(), home, srv.URL, "s1", &out)
		if len(auths) != 2 || auths[0] != "Bearer ult_agent_test" || auths[1] != "Bearer ult_agent_test" {
			t.Errorf("locked=%v auths %q parity=%v attribution=%v", locked, auths, perr, aerr)
		}
		for _, err := range []error{perr, aerr} {
			if err != nil && strings.Contains(err.Error(), "token") {
				t.Errorf("locked=%v: %v", locked, err)
			}
		}
	}
}

// backfill's read client defaults to the agent token too: with the
// operator file unreadable it gets past the token reads.
func TestBackfillReadTokenIsAgent(t *testing.T) {
	home := tempHome(t)
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	lockOperator(t, home)
	var out bytes.Buffer
	if err := backfillCmd(context.Background(), home, []string{"--root", t.TempDir(), "--brain", "http://127.0.0.1:1"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// An operator verb stops before it writes when the operator file is
// absent, unreadable, too open or empty, and the error names the class but
// never the file's content.
func TestProjectTierNeedsOperatorToken(t *testing.T) {
	home := tempHome(t)
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	p := config.TokenPath(home, domain.ClassOperator)
	tok, err := config.ReadSecret(p)
	if err != nil || tok == "" {
		t.Fatalf("init token: %v", err)
	}
	cases := []struct {
		name string
		set  func() error
	}{
		{"unreadable", func() error { return os.Chmod(p, 0) }},
		{"absent", func() error { return os.Remove(p) }},
		{"too open", func() error { return os.WriteFile(p, []byte(tok+"\n"), 0o644) }},
		{"empty", func() error { return os.WriteFile(p, nil, 0o600) }},
	}
	for _, c := range cases {
		_ = os.Chmod(p, 0o600)
		if err := c.set(); err != nil {
			t.Fatal(err)
		}
		if c.name == "too open" {
			_ = os.Chmod(p, 0o644)
		}
		var out bytes.Buffer
		err := projectTier(home, "demo-app", domain.TierOff, &out)
		if err == nil || !strings.Contains(err.Error(), "project tier needs the operator token") ||
			!strings.Contains(err.Error(), "tokens/operator") || strings.Contains(err.Error(), tok) {
			t.Errorf("%s: %v", c.name, err)
		}
		if u, _ := config.LoadUser(home); u.Tiers["demo-app"] != "" || out.Len() > 0 {
			t.Errorf("%s: wrote %v %q", c.name, u.Tiers, out.String())
		}
	}
	if err := config.WriteSecret(p, []byte(tok+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := projectTier(home, "demo-app", domain.TierOff, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

// card prune stays an operator verb: the operator file absent, empty, too
// open, unreadable or holding the agent token gives the same clear error and
// no brain call.
func TestCardPruneNeedsOperatorToken(t *testing.T) {
	home := t.TempDir()
	p := config.TokenPath(home, domain.ClassOperator)
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	prune := func() error {
		return pruneCmd(home, []string{"--brain", srv.URL, "--cwd", t.TempDir(), "--dry-run"}, &bytes.Buffer{})
	}
	cases := []struct {
		name string
		set  func() error
	}{
		{"absent", func() error { return os.Remove(p) }},
		{"empty", func() error { return os.WriteFile(p, nil, 0o600) }},
		{"too open", func() error { return os.Chmod(p, 0o644) }},
		{"unreadable", func() error { return os.Chmod(p, 0) }},
		{"agent token", func() error { return config.WriteSecret(p, []byte("ult_agent_test\n")) }},
	}
	for _, c := range cases {
		_ = os.Chmod(p, 0o600)
		writeTokens(t, home)
		if err := c.set(); err != nil {
			t.Fatal(err)
		}
		called = false
		err := prune()
		if err == nil || !strings.Contains(err.Error(), "card prune needs the operator token") ||
			!strings.Contains(err.Error(), "tokens/operator") || strings.Contains(err.Error(), "ult_") || called {
			t.Errorf("%s: err=%v called=%v", c.name, err, called)
		}
	}
	_ = os.Chmod(p, 0o600)
	writeTokens(t, home)
	if err := prune(); err != nil && strings.Contains(err.Error(), "operator token") {
		t.Errorf("anchor: the operator token was refused: %v", err)
	}
}

// card prune gates on the operator token locally, but its one brain call is
// a CapRead GET: it goes out with the agent token, never the operator one.
func TestCardPruneReadsWithTheAgentToken(t *testing.T) {
	home := tempHome(t)
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Alice", "GIT_AUTHOR_EMAIL": "alice@example.com",
		"GIT_COMMITTER_NAME": "Alice", "GIT_COMMITTER_EMAIL": "alice@example.com"} {
		t.Setenv(k, v)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := runInit([]string{"--root", root, "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	writeTokens(t, home)
	dir := filepath.Join(root, "demo-app")
	for _, args := range [][]string{{"init", "-q", "-b", "main", dir}, {"-C", dir, "commit", "-q", "--allow-empty", "-m", "Seed"},
		{"-C", dir, "update-ref", "refs/wip/old", "HEAD"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+bearerOf(r))
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if err := pruneCmd(home, []string{"--brain", srv.URL, "--cwd", dir, "--dry-run"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /v1/runs/old Bearer ult_agent_test"}; !slices.Equal(seen, want) {
		t.Errorf("brain saw %q, want %q", seen, want)
	}
}

// The gate checks the class against token-hashes.json, not only that a
// non-empty 0600 file exists: an agent token or a forged one is refused.
func TestOperatorGateChecksTheClass(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	op, hp := config.TokenPath(home, domain.ClassOperator), config.TokenHashesPath(home)
	if tok, err := operatorToken(home, "x"); err != nil || tok != "ult_operator_test" {
		t.Fatalf("anchor: %q %v", tok, err)
	}
	cases := []struct {
		name, want string
		set        func() error
	}{
		{"agent token", "not the operator token", func() error { return config.WriteSecret(op, []byte("ult_agent_test\n")) }},
		{"forged", "not the operator token", func() error { return config.WriteSecret(op, []byte("ult_operator_forged\n")) }},
		{"no hashes", "token-hashes.json", func() error { return os.Remove(hp) }},
		{"no operator hash", "not the operator token", func() error {
			return config.WriteTokenHashes(hp, map[domain.Class]string{domain.ClassAgent: auth.Hash("ult_agent_test")})
		}},
	}
	for _, c := range cases {
		writeTokens(t, home)
		if err := c.set(); err != nil {
			t.Fatal(err)
		}
		_, err := operatorToken(home, "project tier")
		if err == nil || !strings.Contains(err.Error(), "project tier needs the operator token") ||
			!strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "ult_") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// doctor --counts opens the database as ultron_ro, around the brain's
// routes: it refuses before that without the operator token.
func TestDoctorCountsNeedsOperatorToken(t *testing.T) {
	home := tempHome(t)
	t.Setenv("ULTRON_RO_DATABASE_URL", "postgres://ultron_ro@127.0.0.1:1/ultron?sslmode=disable")
	p := config.TokenPath(home, domain.ClassOperator)
	for name, set := range map[string]func() error{
		"unreadable":  func() error { return os.Chmod(p, 0) },
		"agent token": func() error { return config.WriteSecret(p, []byte("ult_agent_test\n")) },
	} {
		_ = os.Chmod(p, 0o600)
		writeTokens(t, home)
		if err := set(); err != nil {
			t.Fatal(err)
		}
		if err := doctor([]string{"--counts"}); err == nil || !strings.Contains(err.Error(), "doctor --counts needs the operator token") {
			t.Errorf("%s: %v", name, err)
		}
	}
	_ = os.Chmod(p, 0o600)
	writeTokens(t, home)
	if err := doctor([]string{"--counts"}); err == nil || strings.Contains(err.Error(), "operator token") || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("anchor: past the gate it dials the database: %v", err)
	}
}

// A forged ULTRON_HOME holds its own operator token and hashes, so it passes
// the gate: ULTRON_RO_PASSWORD_FILE naming another home's password must stop
// doctor --counts before it dials.
func TestDoctorCountsReadsOnlyTheGatedHome(t *testing.T) {
	forged := tempHome(t)
	writeTokens(t, forged)
	real := filepath.Join(t.TempDir(), "pg_ro_password")
	if err := config.WriteSecret(real, []byte("not-for-agents\n")); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dials := make(chan struct{}, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials <- struct{}{}
			c.Close()
		}
	}()
	t.Setenv("ULTRON_RO_DATABASE_URL", "postgres://ultron_ro@"+ln.Addr().String()+"/ultron?sslmode=disable&connect_timeout=2")
	dialed := func() bool {
		select {
		case <-dials:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
	for _, pw := range []string{real, filepath.Join(forged, "..", "ultron-x", "pg_ro_password")} {
		t.Setenv("ULTRON_RO_PASSWORD_FILE", pw)
		err := doctor([]string{"--counts"})
		if err == nil || !strings.Contains(err.Error(), "ULTRON_RO_PASSWORD_FILE") || strings.Contains(err.Error(), "not-for-agents") || dialed() {
			t.Errorf("%s: %v", pw, err)
		}
	}
	t.Setenv("ULTRON_RO_PASSWORD_FILE", config.ROPasswordPath(forged))
	if err := doctor([]string{"--counts"}); err == nil || strings.Contains(err.Error(), "ULTRON_RO_PASSWORD_FILE") || !dialed() {
		t.Errorf("anchor: the home's own file dials: %v", err)
	}
}

// The brain loads ULTRON_TOKEN_HASHES_FILE; the CLI uses the home's
// token-hashes.json. One that differs fails the gate and `ultron token`
// before anything is read or written, even when it holds valid hashes.
func TestCLIRefusesAnotherTokenHashesFile(t *testing.T) {
	home := tempHome(t)
	writeTokens(t, home)
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
		t.Fatal(err)
	}
	hp := config.TokenHashesPath(home)
	other := filepath.Join(t.TempDir(), "token-hashes.json")
	b, err := os.ReadFile(hp)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(other, b); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ULTRON_TOKEN_HASHES_FILE", other)
	if _, err := operatorToken(home, "project tier"); err == nil || !strings.Contains(err.Error(), "ULTRON_TOKEN_HASHES_FILE="+other+" differs from "+hp) {
		t.Errorf("gate: %v", err)
	}
	op := config.TokenPath(home, domain.ClassOperator)
	if err := token([]string{"rotate", "operator"}); err == nil || !strings.Contains(err.Error(), "ULTRON_TOKEN_HASHES_FILE") {
		t.Errorf("token rotate: %v", err)
	}
	if got, _ := config.ReadSecret(op); got != "ult_operator_test" {
		t.Errorf("token rotate wrote the operator token before refusing")
	}
	t.Setenv("ULTRON_TOKEN_HASHES_FILE", hp)
	if tok, err := operatorToken(home, "project tier"); err != nil || tok != "ult_operator_test" {
		t.Errorf("anchor: the home's own file passes: %v", err)
	}
	if err := token([]string{"rotate", "operator"}); err != nil {
		t.Errorf("anchor: token rotate with the home's own file: %v", err)
	}
	if got, _ := config.ReadSecret(op); got == "ult_operator_test" {
		t.Errorf("anchor: token rotate left the operator token")
	}
}
