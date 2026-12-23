package install

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// twoVersions installs a, then b.
func twoVersions(t *testing.T) (in Installer, r repo, a, b string) {
	r = newRepo(t)
	in = installer(r, t.TempDir())
	a = r.commit("")
	in.must(t)
	b = r.commit("")
	in.must(t)
	return in, r, a, b
}

func TestRollback(t *testing.T) {
	in, _, a, b := twoVersions(t)
	// The build being left is broken beyond starting.
	if err := errors.Join(os.Chmod(in.Binary(b), 0o755), os.WriteFile(in.Binary(b), []byte("garbage"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := in.Rollback(t.Context(), Back{Expect: a}); !errors.Is(err, ErrMoved) {
		t.Fatalf("expected another version: %v", err)
	}
	wantLinks(t, in.Layout, b, a)
	from, to, err := in.Rollback(t.Context(), Back{Expect: b})
	if err != nil || from != b || to != a || runs(t, in.Bin) != a {
		t.Fatalf("from %q to %q: %v", from, to, err)
	}
	wantLinks(t, in.Layout, a, b)
	if _, _, err := in.Rollback(t.Context(), Back{}); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("rollback onto a broken version: %v", err)
	}
	wantLinks(t, in.Layout, a, b)
}

func TestRollbackWithoutPrevious(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	if _, _, err := in.Rollback(t.Context(), Back{}); err == nil {
		t.Fatal("rollback with nothing installed")
	}
	a := r.commit("")
	in.must(t)
	if _, _, err := in.Rollback(t.Context(), Back{}); err == nil || !strings.Contains(err.Error(), "no previous version") {
		t.Fatalf("err %v", err)
	}
	wantLinks(t, in.Layout, a, "")
	// A second home has a command of another name, and it may not be on the PATH.
	if _, _, err := in.Rollback(t.Context(), Back{}); err == nil || !strings.Contains(err.Error(), "`"+in.Bin+" versions`") {
		t.Errorf("no way on by the command's own path: %v", err)
	}
}

// A file copied over the link is what runs, so rollback leaves that file
// for the version it replaced.
func TestRollbackFromAHandCopy(t *testing.T) {
	in, _, _, b := twoVersions(t)
	if err := errors.Join(os.Remove(in.Bin), os.WriteFile(in.Bin, []byte("#!/bin/sh\necho by-hand\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := in.Rollback(t.Context(), Back{}); err != nil {
		t.Fatal(err)
	}
	if got := runs(t, in.Bin); got != b {
		t.Fatalf("the command runs %q, want %q", got, b)
	}
}

// An install that is still building does not hold a rollback up.
func TestRollbackDuringAnInstall(t *testing.T) {
	in, r, a, b := twoVersions(t)
	c := r.commit("")
	in.BeforeSwap = func(ctx context.Context, _ string) error {
		_, _, err := in.Rollback(ctx, Back{Expect: b})
		return err
	}
	in.must(t)
	wantLinks(t, in.Layout, c, a)
}

func TestRollbackCutAtEveryStep(t *testing.T) {
	want := []string{"current", "previous"}
	for at := 1; at <= len(want); at++ {
		in, r, a, _ := twoVersions(t)
		steps, killed := cutRun(t, r, filepath.Dir(in.Root), "rollback", at)
		if !killed || !slices.Equal(steps, want[:at]) {
			t.Fatalf("steps %v killed %v, want %v", steps, killed, want[:at])
		}
		if got := runs(t, in.Bin); got != a {
			t.Fatalf("cut after %s: the command says %q, want %q", want[at-1], got, a)
		}
	}
}

// The manual's undo of a first install, with the paths of a scratch home.
func TestReadmeUndoOfTheFirstInstall(t *testing.T) {
	b, err := os.ReadFile("../../docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "cp -p ~/.local/share/ultron/previous/ultron") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("docs/install.md has no undo line")
	}
	home := t.TempDir()
	r := newRepo(t)
	in := installer(r, t.TempDir())
	in.Layout = DefaultLayout(home, "ultron")
	if err := errors.Join(os.MkdirAll(filepath.Dir(in.Bin), 0o755), os.WriteFile(in.Bin, []byte("#!/bin/sh\necho by-hand\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	r.commit("")
	in.must(t)
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if st, err := os.Lstat(in.Bin); err != nil || !st.Mode().IsRegular() || runs(t, in.Bin) != "by-hand" {
		t.Fatalf("the plain file is not back: %v %v", st, err)
	}
}

// ULT-C3 L6: the version a watch took back is not a silent way back.
func TestRollbackToARedVersion(t *testing.T) {
	w := newWatch(t, "", "")
	if err := w.goBack(t.Context(), "too slow"); !strings.Contains(err.Error(), "is current again") {
		t.Fatal(err)
	}
	if err := w.intact(w.sha); err != nil { // the mark leaves the rest of the manifest alone
		t.Fatal(err)
	}
	if _, _, err := w.Rollback(t.Context(), Back{}); !errors.Is(err, ErrRed) || !strings.Contains(err.Error(), "too slow") {
		t.Fatalf("a rollback onto the red version: %v", err)
	}
	wantLinks(t, w.Layout, w.old, w.sha)
	if _, _, err := w.Rollback(t.Context(), Back{ToRed: true}); err != nil {
		t.Fatal(err)
	}
	wantLinks(t, w.Layout, w.sha, w.old)
	// The version left by hand was not found red.
	if _, _, err := w.Rollback(t.Context(), Back{}); err != nil {
		t.Fatal(err)
	}
	// A watch leaves a red version for whatever previous is.
	if _, _, err := w.Rollback(t.Context(), Back{Expect: w.old, Red: "slow too"}); err != nil {
		t.Fatal(err)
	}
	wantLinks(t, w.Layout, w.sha, w.old)
}

func TestInstallAgainClearsTheRedMark(t *testing.T) {
	in, _, a, b := twoVersions(t)
	if _, _, err := in.Rollback(t.Context(), Back{Expect: b, Red: "too slow"}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	in.Out = &out
	in.must(t)
	wantLinks(t, in.Layout, b, a)
	if m, err := in.manifest(b); err != nil || m.Red != "" || !strings.Contains(out.String(), "took it back before: too slow") {
		t.Fatalf("mark %q, %v\n%s", m.Red, err, out.String())
	}
}

// Two homes with the same names have one command and one versions folder.
func TestTheFirstHomeOwnsTheLayout(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	first, second, third := Brain{}.home(), filepath.Join(user, "second"), filepath.Join(user, "third")
	for _, h := range []string{first, second, third} {
		if err := os.MkdirAll(h, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	l := DefaultLayout(user, "ultron")
	if err := errors.Join(l.OwnedBy(first), l.OwnedBy(second)); err != nil {
		t.Fatalf("nothing is installed yet: %v", err)
	}
	// What was installed before a home signed it is the default home's.
	if err := errors.Join(os.MkdirAll(filepath.Dir(l.Bin), 0o755), os.WriteFile(l.Bin, nil, 0o755)); err != nil {
		t.Fatal(err)
	}
	if err := l.Claim(second); err == nil || !strings.Contains(err.Error(), "belongs to the default Ultron home") {
		t.Fatalf("a second home took the command: %v", err)
	}
	if _, err := os.Stat(l.Root); err == nil {
		t.Fatal("a refused claim wrote the versions folder")
	}
	for range 2 {
		if err := l.Claim(first); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.OwnedBy(second); err == nil || !strings.Contains(err.Error(), "belongs to the Ultron home "+first) || !strings.Contains(err.Error(), l.ownerPath()) {
		t.Fatalf("signed by the first: %v", err)
	}
	// Names of its own, installed before the file: whoever has them signs.
	trial := DefaultLayout(user, "ultron-trial")
	if err := errors.Join(os.WriteFile(trial.Bin, nil, 0o755), trial.Claim(second)); err != nil {
		t.Fatal(err)
	}
	if err := trial.Claim(third); err == nil || !strings.Contains(err.Error(), "belongs to the Ultron home "+second) {
		t.Fatalf("a copied block: %v", err)
	}
	// The same folder under another name is the same home.
	if err := os.Symlink(second, filepath.Join(user, "link")); err != nil {
		t.Fatal(err)
	}
	if err := trial.OwnedBy(filepath.Join(user, "link")); err != nil {
		t.Fatal(err)
	}
}

// An owner that is gone blocks its names for good unless the way out is said.
func TestAnOwnerThatIsGone(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	gone, home := filepath.Join(user, "gone"), filepath.Join(user, "second")
	if err := errors.Join(os.Mkdir(gone, 0o700), os.Mkdir(home, 0o700)); err != nil {
		t.Fatal(err)
	}
	l := DefaultLayout(user, "ultron-trial")
	if err := l.Claim(gone); err != nil {
		t.Fatal(err)
	}
	way := "write " + home + " in " + l.ownerPath()
	if err := l.OwnedBy(home); err == nil || strings.Contains(err.Error(), way) || l.OwnerGone() {
		t.Fatalf("an owner that is there: %v", err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := l.OwnedBy(home); err == nil || !strings.Contains(err.Error(), "is not there") || !strings.Contains(err.Error(), way) || !l.OwnerGone() {
		t.Fatalf("an owner that is gone: %v", err)
	}
	if DefaultLayout(user, "ultron-new").OwnerGone() {
		t.Error("names nobody signed have no owner to be gone")
	}
}
