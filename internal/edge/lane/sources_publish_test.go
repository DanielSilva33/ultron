package lane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// TestLinksPackagesAndASend takes one item through all that waits for
// something: links with no network, a lock file he is asked about before its
// gate, a link nobody opened in that same head, a held path, and a send.
func TestLinksPackagesAndASend(t *testing.T) {
	t.Parallel()
	r, b, out, play, w := contentLooper(t, "DEMO-1")
	commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
	bare := public(t, r.Repo)
	was := at(t, bare)
	fence := r.Fence
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			return []string{"/bin/mkdir", "-p", "node_modules"}
		}
		return fence(role, dir, npmCI, argv...)
	}
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		b.heads[id].Project = "demo-app"
		m, err := Lander{Repo: r.Repo, Brain: lander{b}, Projects: []string{"demo-app"}, Now: time.Now, Seen: seen, Dir: r.Dir}.Land(ctx, id, sha, by)
		if err != nil {
			return err
		}
		if err := Owe(ctx, r.Repo, r.Dir, id, or(sha, b.heads[id].ApprovedSHA), m, r.Now()); err != nil {
			return err
		}
		return b.land(ctx, id, sha, by, seen)
	}
	r.Publish = &Publisher{Project: r.Project, Repo: r.Repo, Dir: r.Dir, Address: bare, protocol: "file", Now: r.Now}
	write(t, play, "lock", locked(leftPad))
	write(t, play, "do-0", `mkdir -p src/content; echo 'a = "`+linkA+`"; b = "https://stray.dev/x"' >src/content/a.ts; cp "$PLAY/lock" package-lock.json; git add -A; git commit -qm "Add a source"`)
	write(t, play, "do-1", `echo 'a = "`+linkA+`"' >src/content/a.ts; git add -A; git commit -qm "Keep the one that opens"`)
	status := func(want ...string) {
		t.Helper()
		ls, err := Status(r.Project, r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range want {
			if !strings.Contains(strings.Join(ls, "\n"), s) {
				t.Errorf("the status has no %q:\n%s", s, strings.Join(ls, "\n"))
			}
		}
	}
	asks := func(n int, what string) {
		t.Helper()
		loop(t, r, func() bool {
			return b.state("DEMO-1") == "blocked" && strings.Count(out.String(), "DEMO-1 asks you: ") == n
		})
		if s := b.said(); strings.Count(s, " needs_input ") != n || !strings.Contains(s[strings.LastIndex(s, " needs_input "):], what) {
			t.Fatalf("want question %d, %q, the board saw\n%s", n, what, s)
		}
	}

	w.down, w.offline = true, true
	for range 2 {
		if err := r.Once(context.Background()); !errors.Is(err, errOffline) {
			t.Fatalf("got %v", err)
		}
	}
	status("its links wait for a network since")
	w.down, w.offline = false, false

	asks(1, "install @"+blobID([]byte(locked(leftPad))))
	if s := b.said(); strings.Contains(s, "green") || strings.Contains(s, "red ") {
		t.Errorf("a gate ran before he said yes:\n%s", s)
	}
	status("asked you at", "2 links kept")
	b.unblock("DEMO-1", "yes")

	asks(2, "hold @")
	if s := b.said(); strings.Count(s, "green") != 1 {
		t.Errorf("want one gate, of the head with no stray link:\n%s", s)
	}
	if got := steps(t, r); got != "research:done links:unavailable links:unavailable links writer:done writer:done reviewer:done" {
		t.Errorf("the steps were %s", got)
	}
	if s := played(t, play, "DEMO-1-writer-1"); !strings.Contains(s, `nobody opened a link it adds, it is neither in the checked list nor in main: "https://stray.dev/x"`) {
		t.Errorf("the second brief:\n%s", s)
	}
	if ks := strings.Fields(kinds(t, r.Publish)); slices.Contains(ks, EntryOwed) || at(t, bare) != was {
		t.Errorf("something was owed or sent before it landed: %s", ks)
	}
	head := b.heads["DEMO-1"].SHA
	b.unblock("DEMO-1", "yes")

	loop(t, r, func() bool { return strings.Contains(out.String(), "DEMO-1 is published") })
	ks := kinds(t, r.Publish)
	if strings.Count(ks, EntryOwed) != 1 || strings.Count(ks, EntrySent) != 1 || at(t, bare) != head || arrived(t, bare) != 1 {
		t.Errorf("the journal is %s, the address has %.12s, want %.12s", ks, at(t, bare), head)
	}
	if got := sh(t, bare, "show", "main:src/content/a.ts"); !strings.Contains(got, linkA) || strings.Contains(got, "stray") {
		t.Errorf("what was sent holds %q", got)
	}
	status("landed", "2 links kept")
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; it.NotStarts != 0 || it.NotRuns != 0 || it.Sources.Offlines != 0 || sessions(t, r, dlane.RoleResearch) != 1 {
		t.Errorf("counters are left over: %+v", it)
	}
}
