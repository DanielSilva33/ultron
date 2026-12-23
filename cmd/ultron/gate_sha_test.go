package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The head of a lane sits in the project's repository and in no work tree:
// the gate takes it by its id, whatever the main work tree looks like.
func TestGateSHA(t *testing.T) {
	dir, head := gateRepo(t)
	gitIn(t, dir, "tag", "-a", "-m", "x", "v1", head)
	tag, tree := gitIn(t, dir, "rev-parse", "v1"), gitIn(t, dir, "rev-parse", head+"^{tree}")
	gitIn(t, dir, "checkout", "-q", "main")
	base := gitIn(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Green only in a checkout of head: main has no README.md.
	home, _ := gateHome(t, dir, []string{"/bin/sh", "-c", "test -f README.md && test ! -e dirty.txt"}, nil)
	stub := &gateStub{}
	stub.status.Project, stub.status.State, stub.status.Checks = "demo-app", "running", []string{"check"}
	srv := stub.serve(t)
	nowhere := t.TempDir() // no work tree to fall back on
	gate := func(args ...string) (int, string) {
		t.Helper()
		var out bytes.Buffer
		code, err := gateCmd(context.Background(), home, nowhere, append([]string{"DEMO-1", "--brain", srv.URL}, args...), &out, io.Discard)
		if err != nil {
			return code, err.Error()
		}
		return code, out.String()
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"not in the repository", []string{"--sha", strings.Repeat("a", 40)}, "--sha: " + dir + " holds no commit aaaa"},
		{"a tag's id", []string{"--sha", tag}, "holds no commit " + tag},
		{"a tree", []string{"--sha", tree}, "holds no commit " + tree},
		{"on main", []string{"--sha", base}, "already holds " + base[:12] + ": gate a head before it is merged"},
		{"short", []string{"--sha", head[:12]}, "is not a full commit id"},
		{"a branch", []string{"--sha", "item"}, "is not a full commit id"},
		{"empty", []string{"--sha", ""}, "is not a full commit id"},
		{"with a work tree", []string{"--sha", head, "--worktree", dir}, "neither --worktree nor --main"},
	} {
		if code, msg := gate(tc.args...); code != gateExitError || !strings.Contains(msg, tc.want) {
			t.Errorf("%s: exit %d, %q; want %q", tc.name, code, msg, tc.want)
		}
	}
	if len(stub.posts) != 0 {
		t.Fatalf("a refused sha was posted: %+v", stub.posts)
	}

	code, msg := gate("--sha", head)
	if code != gateExitGreen || !strings.HasPrefix(msg, "gate DEMO-1 check @"+head+": green") {
		t.Fatalf("exit %d, %q", code, msg)
	}
	if len(stub.posts) != 1 || stub.posts[0].SHA != head || stub.posts[0].Outcome != "green" {
		t.Fatalf("posts %+v", stub.posts)
	}
}
