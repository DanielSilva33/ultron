package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
)

// TestTheReviewersDiffRunsInTheFence: what turns a file into text for the
// reviewer is a program of its checkout, and the wall is around it too.
func TestTheReviewersDiffRunsInTheFence(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	main := gitIn(t, w.repo, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, w.repo, "checkout", "-q", "-b", "work")
	fenceWrite(t, filepath.Join(w.repo, "hidden.ts"), "say\x00nul\n")
	fenceWrite(t, filepath.Join(w.repo, "a.gif"), "GIF89a\x01\x00\x01\x00\x80\x00\x00\xff\xff\xff\x00\x00\x00!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")
	fenceWrite(t, filepath.Join(w.repo, ".gitattributes"), "*.ts -diff\n")
	gitIn(t, w.repo, "add", "-A")
	gitIn(t, w.repo, "commit", "-q", "-m", "Work")
	head := gitIn(t, w.repo, "rev-parse", "HEAD")
	gitIn(t, w.repo, "update-ref", lane.Ref("DEMO-1"), head)
	if err := os.Remove(w.clone); err != nil {
		t.Fatal(err)
	}
	r := lane.Repo{Path: w.repo, Main: main, Name: "Alice", Email: "alice@example.com"}
	if _, _, err := r.Checkout(t.Context(), "DEMO-1", head, "", w.clone); err != nil {
		t.Fatal(err)
	}
	code, out, errs := w.run(w.args("run", "reviewer", "/usr/bin/git", "diff", main+"...HEAD"))
	if code != 0 || !strings.Contains(out, "\n+say<U+0000>nul\n") || !strings.Contains(out, "\n+<not text> GIF picture, 43 bytes, git object ") {
		t.Errorf("exit %d: %q\n%s", code, out, errs)
	}
}
