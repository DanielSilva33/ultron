package main

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/testutil/sessionid"
)

// docs/memory.md shows --run with a run's id, and a main run's id is its
// session's: a UUID, which the brain refuses as a token when it comes whole.
func TestMemoryTakesTheRunOfAMainSession(t *testing.T) {
	ctx := context.Background()
	b := newMemoryBrain(t)
	verb := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := memoryRun(ctx, b.home, append(args, "--brain", b.url), nil, &out); err != nil {
			t.Fatalf("%s --run <session>: %v", args[0], err)
		}
		if id := regexp.MustCompile(`mem_[0-9A-Z]{26}`).FindString(out.String()); id != "" {
			return id
		}
		t.Fatalf("%s names no memory: %s", args[0], out.String())
		return ""
	}
	store := postgres.Memory{Pool: b.su}
	named := func(id, session string) {
		t.Helper()
		if m, ok, err := store.Get(ctx, id); err != nil || !ok || m.SourceRunID != session[:8] {
			t.Errorf("%s names the run %q, want %q (%v, %v)", id, m.SourceRunID, session[:8], ok, err)
		}
	}
	first, second, third, fourth := sessionid.New(), sessionid.New(), sessionid.New(), sessionid.New()
	id := verb("remember", "--kind", "lesson", "--scope", "project:demo-app", "--title", "Gate from the worktree",
		"--body", "Run the gate from the item worktree.", "--run", first)
	named(id, first)
	named(verb("propose", "--kind", "lesson", "--scope", "project:demo-app", "--title", "Commit before a control",
		"--body", "Commit the green step before a negative control.", "--run", second), second)
	verb("flag", id, "stale", "--project", "demo-app", "--run", third)
	if rs, err := store.Reviews(ctx, id); err != nil || len(rs) != 1 || rs[0].SourceRunID != third[:8] {
		t.Errorf("the flag = %+v, %v", rs, err)
	}
	next := verb("supersede", id, "--body", "Run the gate from the item worktree, never from main.", "--run", fourth)
	if next == id {
		t.Fatal("supersede printed the old id first")
	}
	named(next, fourth)

	err := memoryRun(ctx, b.home, []string{"remember", "--kind", "lesson", "--scope", "project:demo-app", "--title", "A row with a token",
		"--body", "The key is " + sessionid.New(), "--run", first, "--brain", b.url}, nil, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("a UUID in the body: %v", err)
	}
}
