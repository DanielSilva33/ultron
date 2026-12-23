package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
	"github.com/DanielSilva33/ultron/internal/service/reaper"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimRight(string(out), "\n")
}

// ULT-12 Verify (01 G0), minus the real agent: a subagent works in a
// scratch worktree (two commits, a modified, a staged and an untracked
// file), marks a checkpoint through the real hook, goes quiet and is killed
// by the reaper. Its card lists exactly `git log base..HEAD` and `git status
// --porcelain`, shows the mark, and leaves the dirty state in refs/wip/<run>.
func TestCardOfAKilledRunMatchesGit(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The card's git drops every GIT_*: it reads the global config from HOME.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", os.DevNull)
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "Alice")
		t.Setenv("GIT_"+k+"_EMAIL", "alice@example.com")
	}
	// --cwd must sit in the run's project folder under the roots.
	root := t.TempDir()
	dir := filepath.Join(root, edge.FixtureProject)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	put("a.go", "package a\n")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "Seed")
	gitIn(t, dir, "switch", "-q", "-c", "item/DEMO-7")
	put("a.go", "package a\n\nfunc A() {}\n")
	gitIn(t, dir, "commit", "-q", "-am", "Add A")
	put("b.go", "package b\n")
	gitIn(t, dir, "add", "b.go")
	gitIn(t, dir, "commit", "-q", "-m", "Add B")
	put("a.go", "package a\n\nfunc A() int { return 1 }\n")
	put("c.go", "package c\n")
	gitIn(t, dir, "add", "c.go")
	put("untracked.go", "package u\n")

	b, cancel := readBrainFor(t)
	defer cancel()
	quiet := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	spoolDir := t.TempDir()
	cwd := edge.FixtureRoot + "/" + edge.FixtureProject
	payloads := []map[string]any{
		{"hook_event_name": "SubagentStart", "agent_type": "backend-dev"},
		{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "toolu_1",
			"tool_input": map[string]any{"command": "ultron mark 'A and B committed | next: wire c.go' && go test ./..."}},
		{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "toolu_1",
			"tool_input": map[string]any{"command": "go test ./..."}, "error": "Exit code 1\nFAIL"},
		{"hook_event_name": "PostToolUse", "tool_name": "Edit", "tool_use_id": "toolu_2",
			"tool_input": map[string]any{"file_path": cwd + "/a.go"}, "tool_response": map[string]any{}},
	}
	for i, p := range payloads {
		p["session_id"], p["agent_id"], p["agent_type"], p["cwd"] = "sess-card", "agent-card", "backend-dev", cwd
		raw, _ := json.Marshal(p)
		now := quiet.Add(time.Duration(i) * time.Second)
		o := edge.Options{SpoolDir: spoolDir, Roots: []string{edge.FixtureRoot}, Policy: edge.FixturePolicy(), Host: "mac-1",
			Start: now, Now: func() time.Time { return now }}
		if wrote, err := edge.RunHook(bytes.NewReader(raw), o); !wrote || err != nil {
			t.Fatalf("payload %d: wrote=%v err=%v", i, wrote, err)
		}
	}
	raw, err := os.ReadFile(spool.Path(spoolDir, quiet))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != len(payloads)+1 {
		t.Fatalf("%d spool lines, want %d (one mark)", len(lines), len(payloads)+1)
	}
	res, err := b.edge.Send(context.Background(), api.IngestRequest{Host: "mac-1", HostKind: "mac",
		File: filepath.Base(spool.Path(spoolDir, quiet)), End: int64(len(raw)), Lines: lines})
	if err != nil || res.Accepted != len(lines) {
		t.Fatalf("ingest %+v %v", res, err)
	}
	r := reaper.Service{Store: postgres.Reaper{Pool: b.app}, Notify: b.feed, Log: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now: func() time.Time { return quiet.Add(11 * time.Minute) }}
	if pass, err := r.Pass(context.Background()); err != nil || !strings.Contains(strings.Join(pass.IDs, ","), "agent-card") {
		t.Fatalf("pass %+v %v", pass, err)
	}

	status := gitIn(t, dir, "status", "--porcelain")
	c := &brainclient.Client{BaseURL: b.srv.URL, Token: b.read}
	out, err := card.Build(context.Background(), c, "agent-card", card.Options{Cwd: dir, Now: quiet.Add(12 * time.Minute),
		Local: card.Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > card.MaxBytes {
		t.Errorf("card is %d bytes", len(out))
	}
	var commits []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "  ") {
			commits = append(commits, strings.TrimPrefix(l, "  "))
		}
	}
	if want := gitIn(t, dir, "log", "--format=%h %s", "main..HEAD"); strings.Join(commits, "\n") != want {
		t.Errorf("card commits %q, want git log main..HEAD %q\n%s", commits, want, out)
	}
	dirty := "dirty (3): " + strings.Join(strings.Split(status, "\n"), " · ") + "\n"
	for _, want := range []string{"- backend-dev · ", " killed ", "run agent-card · project demo-app",
		"base " + gitIn(t, dir, "rev-parse", "--short", "main") + " (main) → head " + gitIn(t, dir, "rev-parse", "--short", "HEAD") + " · 2 commits",
		dirty, "wip: refs/wip/agent-card ", `last mark: "A and B committed | next: wire c.go"`, "last events: Bash exit 1 · Edit\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("card lacks %q:\n%s", want, out)
		}
	}
	if s := gitIn(t, dir, "status", "--porcelain"); s != status {
		t.Errorf("card changed git status:\n%s", s)
	}
	if files := gitIn(t, dir, "ls-tree", "-r", "--name-only", "refs/wip/agent-card"); files != "a.go\nb.go\nc.go\nuntracked.go" {
		t.Errorf("wip snapshot files:\n%s", files)
	}
}

// Without --cwd the card finds a subagent's worktree from the run's cwd the
// hook recorded under a real root; a telemetry-tier run records none and
// gets "cwd unknown". Real hook, ingest, projector and read path.
func TestCardResolvesTheRunCwdWithoutFlag(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The card's git drops every GIT_*: it reads the global config from HOME.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", os.DevNull)
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "Alice")
		t.Setenv("GIT_"+k+"_EMAIL", "alice@example.com")
	}
	root := t.TempDir()
	proj := filepath.Join(root, edge.FixtureProject)
	wt := filepath.Join(proj, ".worktrees", "demo", "DEMO-7")
	other := filepath.Join(root, "other-app")
	for _, d := range []string{filepath.Join(wt, "internal"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, wt, "init", "-q", "-b", "main")
	gitIn(t, wt, "commit", "-q", "--allow-empty", "-m", "Seed")
	gitIn(t, wt, "switch", "-q", "-c", "item/DEMO-7")
	gitIn(t, wt, "commit", "-q", "--allow-empty", "-m", "Add the handler")

	b, cancel := readBrainFor(t)
	defer cancel()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	spoolDir := t.TempDir()
	local := card.Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	for i, p := range []map[string]any{
		{"hook_event_name": "SubagentStart", "agent_id": "agent-wt", "cwd": wt},
		{"hook_event_name": "SubagentStart", "agent_id": "agent-tel", "cwd": other},
		// Starts at the project root (no cwd) and writes into the worktree.
		{"hook_event_name": "SubagentStart", "agent_id": "agent-abs", "cwd": proj},
		{"hook_event_name": "PostToolUse", "agent_id": "agent-abs", "cwd": proj, "tool_name": "Edit", "tool_use_id": "tu-abs",
			"tool_input": map[string]any{"file_path": filepath.Join(wt, "internal", "h.go")}},
		// The main agent sits in the worktree; a subagent whose only write is
		// outside the project must not borrow that.
		{"hook_event_name": "UserPromptSubmit", "cwd": wt},
		{"hook_event_name": "SubagentStart", "agent_id": "agent-out", "cwd": proj},
		{"hook_event_name": "PostToolUse", "agent_id": "agent-out", "cwd": proj, "tool_name": "Write", "tool_use_id": "tu-out",
			"tool_input": map[string]any{"file_path": filepath.Join(t.TempDir(), "notes.md")}},
		// Its only file activity is a Bash command run from the worktree.
		{"hook_event_name": "SubagentStart", "agent_id": "agent-bash", "cwd": proj},
		{"hook_event_name": "PostToolUse", "agent_id": "agent-bash", "cwd": proj, "tool_name": "Bash", "tool_use_id": "tu-bash",
			"tool_input": map[string]any{"command": "cd " + wt + " && python3 gen.py"}, "tool_response": map[string]any{"stdout": ""}},
	} {
		p["session_id"] = "sess-wt"
		if p["agent_id"] != nil {
			p["agent_type"] = "backend-dev"
		}
		raw, _ := json.Marshal(p)
		now := at.Add(time.Duration(i) * time.Second)
		o := edge.Options{SpoolDir: spoolDir, Roots: local.Roots, Policy: local.Policy, Host: "mac-1",
			Start: now, Now: func() time.Time { return now }}
		if wrote, err := edge.RunHook(bytes.NewReader(raw), o); !wrote || err != nil {
			t.Fatalf("payload %d: wrote=%v err=%v", i, wrote, err)
		}
	}
	raw, err := os.ReadFile(spool.Path(spoolDir, at))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	res, err := b.edge.Send(context.Background(), api.IngestRequest{Host: "mac-1", HostKind: "mac",
		File: filepath.Base(spool.Path(spoolDir, at)), End: int64(len(raw)), Lines: lines})
	if err != nil || res.Accepted != len(lines) {
		t.Fatalf("ingest %+v %v", res, err)
	}
	c := &brainclient.Client{BaseURL: b.srv.URL, Token: b.read}
	if d, err := c.GetRun(context.Background(), "agent-tel"); err != nil || d.RunCwd != nil {
		t.Errorf("telemetry run_cwd %v %v", d.RunCwd, err)
	}
	opts := card.Options{NoSnapshot: true, Now: at.Add(time.Minute), Local: local}
	out, err := card.Build(context.Background(), c, "agent-wt", opts)
	if err != nil {
		t.Fatal(err)
	}
	head := gitIn(t, wt, "rev-parse", "--short", "HEAD")
	if !strings.Contains(out, " → head "+head+" · 1 commits\n  "+head+" Add the handler\n") {
		t.Errorf("card did not read the worktree:\n%s", out)
	}
	// A nested write folder: the top lookup climbs to the worktree.
	if d, err := c.GetRun(context.Background(), "agent-abs"); err != nil || d.RunCwd != nil || d.WriteTarget == nil {
		t.Errorf("agent-abs run_cwd %v write_target %v %v", d.RunCwd, d.WriteTarget, err)
	}
	if out, err := card.Build(context.Background(), c, "agent-abs", opts); err != nil || !strings.Contains(out, " → head "+head+" · 1 commits\n") {
		t.Errorf("write-placed card (%v):\n%s", err, out)
	}
	if out, _ := card.Build(context.Background(), c, "agent-tel", opts); !strings.Contains(out, "git: cwd unknown (pass --cwd)\n") {
		t.Errorf("telemetry card:\n%s", out)
	}
	if d, err := c.GetRun(context.Background(), "agent-out"); err != nil || d.Cwd == nil || *d.Cwd == "" {
		t.Errorf("agent-out session cwd %v %v", d.Cwd, err)
	}
	if out, _ := card.Build(context.Background(), c, "agent-out", opts); !strings.Contains(out, "git: cwd unknown (pass --cwd)\n") {
		t.Errorf("subagent placed by the session cwd:\n%s", out)
	}
	if d, err := c.GetRun(context.Background(), "agent-bash"); err != nil || d.RunCwd != nil || d.WriteTarget != nil || d.BashCwd == nil {
		t.Errorf("agent-bash run_cwd %v write_target %v bash_cwd %v %v", d.RunCwd, d.WriteTarget, d.BashCwd, err)
	}
	if out, err := card.Build(context.Background(), c, "agent-bash", opts); err != nil || !strings.Contains(out, " → head "+head+" · 1 commits\n") {
		t.Errorf("bash-placed card (%v):\n%s", err, out)
	}
	opts.Local.Host = "mac-2"
	if out, _ := card.Build(context.Background(), c, "agent-wt", opts); !strings.Contains(out, "git: run is on host mac-1, not this one (mac-2)\n") {
		t.Errorf("foreign host card:\n%s", out)
	}
}
