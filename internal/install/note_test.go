package install

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCutBrainInstallNote(t *testing.T) {
	l := Layout{Root: t.TempDir()}
	var sick error
	healthz := func(context.Context) (string, error) { return "x", sick }
	said := func() string {
		t.Helper()
		var out strings.Builder
		if err := l.CutBrainInstall(t.Context(), healthz, "ultron", &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	leave := func(at time.Time) {
		t.Helper()
		if err := l.leaveNote(note{SHA: "abc", Back: "old", At: at, Repair: [][]string{{"tag", "a:previous", "a:dev"}, {"compose", "-f", "/a b/it's"}}}); err != nil {
			t.Fatal(err)
		}
	}
	there := func() bool { _, err := os.Stat(l.notePath()); return err == nil }

	sick = errors.New("connection refused")
	if s := said(); s != "" {
		t.Fatalf("without a note: %q", s)
	}
	leave(time.Now())
	if s := said(); !strings.Contains(s, "the brain install of abc was cut") || !strings.Contains(s, "connection refused") ||
		!strings.HasSuffix(s, "\n  docker tag a:previous a:dev && ULTRON_HARVEST=off docker compose -f '/a b/it'\\''s' && ultron brain up\n") || !there() {
		t.Fatalf("%q", s)
	}

	// A note damaged by hand still says how to go back.
	if err := l.leaveNote(note{SHA: "abc", Back: "old", At: time.Now(), Repair: [][]string{{}, {"tag", "a:previous", "a:dev"}}}); err != nil {
		t.Fatal(err)
	}
	if s := said(); !strings.HasSuffix(s, "\n  docker tag a:previous a:dev && ultron brain up\n") {
		t.Fatalf("an empty entry: %q", s)
	}
	leave(time.Now())

	release, err := l.lock("install.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s := said(); s != "" {
		t.Fatalf("while the install runs: %q", s)
	}
	release()

	sick = nil // the old brain may still answer while the cut `up` goes on
	if s := said(); s != "" || !there() {
		t.Fatalf("%q, note there %v", s, there())
	}
	leave(time.Now().Add(-2 * goBackWait))
	if s := said(); s != "" || there() {
		t.Fatalf("%q, a settled note is still there", s)
	}
}

// Cut after `up` ended well: the next install finds its image running.
func TestInstallAgainDropsTheNote(t *testing.T) {
	_, _, b, sha := newBrain(t)
	b.must(t, sha)
	if err := b.leaveNote(note{SHA: sha, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	b.must(t, sha)
	if _, err := os.Stat(b.notePath()); err == nil {
		t.Fatal("the note is still there")
	}
}
