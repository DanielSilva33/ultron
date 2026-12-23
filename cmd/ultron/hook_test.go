package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// buildUltron compiles the real binary: fail-open is a property of the
// process (exit code, stdio), which an in-process test cannot observe.
func buildUltron(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ultron")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

type hookRun struct {
	exit           int
	stdout, stderr string
}

func runHookBin(t *testing.T, bin string, env []string, stdin []byte) hookRun {
	t.Helper()
	cmd := exec.Command(bin, "hook")
	cmd.Env = env
	cmd.Dir = t.TempDir()
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Start()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("hook did not exit")
	}
	r := hookRun{stdout: out.String(), stderr: errb.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		r.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

func baseEnv(extra ...string) []string {
	return append([]string{"PATH=" + os.Getenv("PATH")}, extra...)
}

// With no HOME and no ULTRON_HOME the hook writes nothing anywhere, not
// even under the shared temp dir, and still exits 0 silently.
func TestHookBinaryNoHomeWritesNothing(t *testing.T) {
	bin := buildUltron(t)
	tmp := t.TempDir()
	_, payloads := edge.Fixtures()
	r := runHookBin(t, bin, baseEnv("HOME=", "TMPDIR="+tmp), payloads[0])
	if r.exit != 0 || r.stdout != "" || r.stderr != "" {
		t.Errorf("exit=%d stdout=%q stderr=%q", r.exit, r.stdout, r.stderr)
	}
	entries, _ := os.ReadDir(tmp)
	for _, e := range entries {
		t.Errorf("wrote %s under TMPDIR", e.Name())
	}
	// Control: with a home the same payload lands in the spool.
	home := t.TempDir()
	runHookBin(t, bin, baseEnv("HOME="+home, "ULTRON_HOME="+filepath.Join(home, "u"), "TMPDIR="+tmp), payloads[0])
	if m, _ := filepath.Glob(filepath.Join(home, "u", "spool", "*.jsonl")); len(m) != 1 {
		t.Errorf("control: spool files %v", m)
	}
}

// Claude Code must never see the hook: bad, empty or oversized stdin and an
// unwritable spool all exit 0 with nothing on stdout or stderr.
func TestHookBinaryFailOpen(t *testing.T) {
	bin := buildUltron(t)
	home := t.TempDir()
	env := baseEnv("HOME="+home, "ULTRON_HOME="+filepath.Join(home, "u"))
	big := append([]byte(`{"hook_event_name":"Stop","x":"`), bytes.Repeat([]byte("a"), 40<<20)...)
	big = append(big, `"}`...)
	cases := []struct {
		name  string
		env   []string
		stdin []byte
	}{
		{"brace", env, []byte("{")},
		{"empty", env, nil},
		{"40 MB", env, big},
		{"unwritable spool", baseEnv("HOME="+home, "ULTRON_HOME=/dev/null/u"), []byte(`{"hook_event_name":"Stop"}`)},
	}
	for _, tc := range cases {
		r := runHookBin(t, bin, tc.env, tc.stdin)
		if r.exit != 0 || r.stdout != "" || r.stderr != "" {
			t.Errorf("%s: exit=%d stdout=%q stderr=%.200q", tc.name, r.exit, r.stdout, r.stderr)
		}
	}
	// The bad payloads were recorded as hook errors, so the hook really ran.
	m, _ := filepath.Glob(filepath.Join(home, "u", "spool", "*.jsonl"))
	if len(m) != 1 {
		t.Fatalf("spool files %v", m)
	}
	if b, _ := os.ReadFile(m[0]); bytes.Count(b, []byte(`"event":"hook_error"`)) != 3 {
		t.Errorf("want 3 hook_error lines:\n%.2000s", b)
	}
}

// The real binary applies config.json: the configured default for a new
// folder, overrides, .ultron-ignore, and a hand edit newer than the cache.
func TestHookBinaryAppliesUserConfig(t *testing.T) {
	bin := buildUltron(t)
	home, root := t.TempDir(), filepath.Join(t.TempDir(), "www")
	for _, d := range []string{"demo-new", "secret-lab", "quiet"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	u := config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierStandard, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	env := baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home)
	spoolFile := func() string {
		m, _ := filepath.Glob(filepath.Join(home, "spool", "*.jsonl"))
		if len(m) == 0 {
			return ""
		}
		b, _ := os.ReadFile(m[0])
		return string(b)
	}
	last := func() map[string]any {
		lines := strings.Split(strings.TrimSpace(spoolFile()), "\n")
		var m map[string]any
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &m)
		return m
	}
	start := func(cwd string) {
		p, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": cwd})
		runHookBin(t, bin, env, p)
	}

	start(filepath.Join(root, "demo-new"))
	if m := last(); m["project"] != "demo-new" || m["tier"] != "standard" || m["host"] != "mac-1" {
		t.Fatalf("new folder: %v", m)
	}
	start("/somewhere/else")
	if m := last(); m["project"] != "_other" || m["tier"] != "telemetry" {
		t.Errorf("outside roots: %v", m)
	}
	before := spoolFile()
	start(filepath.Join(root, "secret-lab"))
	start(filepath.Join(root, "quiet"))
	if spoolFile() != before {
		t.Errorf("off or ignored folder wrote: %s", strings.TrimPrefix(spoolFile(), before))
	}

	// Hand edit, newer than the cache: the next run obeys it.
	edit := []byte(`{"version":1,"roots":["` + root + `"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"off"}`)
	if err := os.WriteFile(config.ConfigPath(home), edit, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(config.ConfigPath(home), future, future); err != nil {
		t.Fatal(err)
	}
	start(filepath.Join(root, "demo-new"))
	if spoolFile() != before {
		t.Errorf("hand edit to off ignored: %s", strings.TrimPrefix(spoolFile(), before))
	}

	// A broken config captures nothing but leaves a hook_error.
	if err := os.WriteFile(config.ConfigPath(home), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(config.ConfigPath(home), future.Add(time.Minute), future.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	start(filepath.Join(root, "demo-new"))
	if m := last(); m["event"] != "hook_error" || m["err"] != "config" || m["project"] != nil {
		t.Errorf("broken config: %v", m)
	}
}

// A config.json moved in with an OLDER mtime than the cache (mv, cp -p, a
// restore) still wins: the cache binds to the config's content, not its age.
func TestHookBinaryOlderConfigBeatsCache(t *testing.T) {
	bin := buildUltron(t)
	home, root := t.TempDir(), filepath.Join(t.TempDir(), "www")
	if err := os.MkdirAll(filepath.Join(root, "demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	u := config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: domain.TierStandard}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	draft := filepath.Join(home, "draft.json")
	off := []byte(`{"version":1,"roots":["` + root + `"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","tiers":{"demo":"off"}}`)
	if err := os.WriteFile(draft, off, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(draft, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(draft, config.ConfigPath(home)); err != nil {
		t.Fatal(err)
	}
	p, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": filepath.Join(root, "demo")})
	runHookBin(t, bin, baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home), p)
	if m, _ := filepath.Glob(filepath.Join(home, "spool", "*.jsonl")); len(m) != 0 {
		b, _ := os.ReadFile(m[0])
		t.Fatalf("stale cache won over an older-mtime config: %s", b)
	}
	if config.HookCacheFresh(home) {
		t.Error("doctor would call this cache fresh")
	}
}

// A broken config still records which host failed.
func TestHookBinaryConfigErrorNamesHost(t *testing.T) {
	bin := buildUltron(t)
	home := t.TempDir()
	if err := os.WriteFile(config.ConfigPath(home), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	runHookBin(t, bin, baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home), []byte(`{"hook_event_name":"Stop"}`))
	m, _ := filepath.Glob(filepath.Join(home, "spool", "*.jsonl"))
	if len(m) != 1 {
		t.Fatalf("spool files: %v", m)
	}
	b, _ := os.ReadFile(m[0])
	var ev map[string]any
	if err := json.Unmarshal(b, &ev); err != nil || ev["err"] != "config" || ev["host"] == nil || ev["host"] == "" {
		t.Errorf("config error line: %s", b)
	}
}

// A write the disk refuses stays silent for Claude Code and is told by the doctor.
func TestHookBinaryLeavesALostMark(t *testing.T) {
	bin, home := buildUltron(t), t.TempDir()
	u := filepath.Join(home, "u")
	env := baseEnv("HOME="+home, "ULTRON_HOME="+u)
	if err := os.MkdirAll(u, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(config.SpoolDir(u), 0o500); err != nil {
		t.Fatal(err)
	}
	r := runHookBin(t, bin, env, []byte(`{"hook_event_name":"Stop"}`))
	if r.exit != 0 || r.stdout != "" || r.stderr != "" {
		t.Errorf("exit=%d stdout=%q stderr=%q", r.exit, r.stdout, r.stderr)
	}
	if m, _ := filepath.Glob(filepath.Join(config.SpoolDir(u), "*")); len(m) != 0 {
		t.Skip("this user writes where nobody may")
	}
	if !config.Exists(config.HookLostPath(u)) {
		t.Error("the event is lost without a trace")
	}
}
