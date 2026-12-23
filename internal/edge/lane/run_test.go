package lane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// memBoard is a brain with one item: ready, claimed, or asked about.
type memBoard struct{ it api.ItemDetail }

func (b *memBoard) Items(context.Context, string) ([]api.Item, error) {
	return []api.Item{b.it.Item}, nil
}
func (b *memBoard) Item(context.Context, string) (api.ItemDetail, error) { return b.it, nil }
func (b *memBoard) Head(context.Context, string) (api.GateHead, error)   { return api.GateHead{}, nil }
func (b *memBoard) Claim(_ context.Context, _ string, _ int64, holder string) error {
	b.it.State, b.it.UpdatedAt = "running", time.Now()
	b.it.Events = append(b.it.Events, api.ItemEvent{Op: "claim", By: "agent", Data: map[string]any{"holder": holder}})
	return nil
}
func (b *memBoard) Refuse(context.Context, string, string, string) error { return nil }
func (b *memBoard) Block(_ context.Context, _ string, _ int64, kind, reason string) error {
	b.it.State = "blocked " + kind
	return nil
}

// TestRunnerPreparesAndStops covers what the end-to-end test does not: the
// install before the session, the lock, the breaker and the sweep's order.
func TestRunnerPreparesAndStops(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("the sweep's lsof is macOS's")
	}
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "config", "user.name", "Alice"}, {"-C", repo, "config", "user.email", "alice@example.com"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "add", "-A"}, {"-C", repo, "commit", "-qm", "Start"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	rp, err := Open(context.Background(), repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	b := &memBoard{it: api.ItemDetail{Item: api.Item{ID: "DEMO-1", State: "ready", MaxAttempts: 2, LaneUntil: &until}}}
	var out strings.Builder
	var calls []string
	install := "/usr/bin/false"
	r := Runner{Project: "demo-app", Dir: filepath.Join(base, "lane", "demo-app"), Repo: rp, Board: b, Out: &out, Now: time.Now, Model: "opus",
		Plan: func(now time.Time) Plan {
			return Plan{Cap: 3, Hold5h: 95, Hold7d: 55, Meter: dlane.Meter{FiveHour: 10, SevenDay: 10, At: now}}
		}, Wall: 10 * time.Second, Idle: 5 * time.Second, Grace: 300 * time.Millisecond,
		Env: []string{"PATH=/usr/bin:/bin"},
		Fence: func(role, _ string, npmCI bool, argv ...string) []string {
			if npmCI {
				calls = append(calls, "npm "+role)
				return []string{install}
			}
			calls = append(calls, argv[0]+" "+role)
			if i := slices.Index(argv, "--disallowed-tools"); i < 0 || argv[i+1] != "Agent" {
				t.Errorf("claude may start agents: %q", argv)
			}
			return []string{"/bin/sh", "-c", "echo gone >&2; exit 9"}
		}}
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "no session starts without node_modules") {
		t.Errorf("a failed install: got %v", err)
	}
	install = "/usr/bin/true"
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "goes on at the next run") {
		t.Fatalf("one crash: %v %s", err, out.String())
	}
	// Two crashes before any event: the lane stops itself, and stays so.
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "stopped itself: two sessions in a row died") {
		t.Errorf("two dead crashes: got %v", err)
	}
	if want := []string{"npm gate", "npm gate", "claude writer", "npm gate", "claude writer"}; !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	out.Reset()
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "stopped: two sessions in a row died") {
		t.Errorf("after the stop: %v %s", err, out.String())
	}
	// An operator's answer after the last exit gives the breaker back.
	b.it.Events = append(b.it.Events, api.ItemEvent{Op: "unblock", By: "operator", At: time.Now().Add(time.Second), Data: map[string]any{"answer": "go"}})
	if v, err := r.snapshot(context.Background()); err != nil || !v.snap.Items[0].Mine || v.snap.Items[0].Attempts != 0 || v.snap.Items[0].Last != dlane.Exit("") {
		t.Errorf("after his unblock: %+v (%v)", v.snap.Items, err)
	}
	f, err := os.OpenFile(r.Dir+".lock", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the lock outlived its executor: %v", err)
	}
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "another executor runs demo-app") {
		t.Errorf("a second executor: got %v", err)
	}
}

// TestTheSessionsCommandLine: the fakes read a few flags only, so each one is
// pinned here, with the tools of both roles as claude gets them.
func TestTheSessionsCommandLine(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	got, plain := map[string][]string{}, r.Fence
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if argv[0] == "claude" {
			got[role] = argv
		}
		return plain(role, dir, npmCI, argv...)
	}
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	for role, c := range map[string]struct{ tools, schema string }{
		dlane.RoleWriter:   {"Read,Edit,Write,Glob,Grep,Bash", ResultSchema},
		dlane.RoleReviewer: {"Read,Glob,Grep,Bash", VerdictSchema},
	} {
		argv := got[role]
		i := slices.Index(argv, "--session-id")
		if i < 0 || i+1 == len(argv) {
			t.Fatalf("%s: no session id in %q", role, argv)
		}
		want := []string{"claude", "-p", "--model", "opus", "--restricted", "--tools", c.tools, "--disallowed-tools", "Agent",
			"--strict-mcp-config", "--disable-slash-commands", "--permission-mode", "default", "--allowed-tools", c.tools, "--permission-prompts", "none",
			"--session-id", argv[i+1], "--json-schema", c.schema, "--output-format", "stream-json", "--verbose",
			"--settings", `{"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}`}
		if !slices.Equal(argv, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", role, argv, want)
		}
	}
	if exists(filepath.Join(play, "DEMO-1-writer-1")) {
		t.Error("a second writer ran")
	}
}
