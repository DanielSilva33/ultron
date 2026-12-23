package lane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAdvanceWaitsForAnyLocalEdit: git itself refuses only an edit to a file
// the head changes too. One it would step over, staged or not, stops main as
// well: what was gated is not what the checkout would hold.
func TestAdvanceWaitsForAnyLocalEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, head, tip := landing(t, "a.txt", "two\n")
	m, err := l.Repo.Merge(ctx, item, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, staged := range []bool{false, true} {
		write(t, l.Repo.Path, "scripts/check.sh", "his edit\n")
		if staged {
			sh(t, l.Repo.Path, "add", "scripts/check.sh")
		}
		if err := l.Repo.Advance(ctx, m); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "local edits") {
			t.Errorf("staged %v: %v", staged, err)
		}
		if at := sh(t, l.Repo.Path, "rev-parse", "main"); at != tip {
			t.Fatalf("staged %v: main went to %.12s over his edit", staged, at)
		}
		if b, _ := os.ReadFile(filepath.Join(l.Repo.Path, "scripts/check.sh")); string(b) != "his edit\n" {
			t.Errorf("staged %v: his edit reads %q", staged, b)
		}
	}
	sh(t, l.Repo.Path, "reset", "-q", "--hard")
	if err := l.Repo.Advance(ctx, m); err != nil { // the anchor: only the edit was in the way
		t.Fatal(err)
	}
	mainAt(t, l.Repo, m.SHA)
}
