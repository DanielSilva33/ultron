package lane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// quickGit puts git's own folder first on PATH: macOS's /usr/bin/git looks
// that one up and starts it, at every call, which doubles what a call costs.
// The lane under test finds its git on PATH too: this package never runs the
// /usr/bin/git an executor starts.
func quickGit() error {
	if os.Getenv("LANE_HUNG_GIT") != "" {
		return nil // the child of TestGitCallHasAnEnd: its git answers nothing
	}
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return err
	}
	bin := filepath.Join(strings.TrimSpace(string(out)), "../../bin")
	if _, err := os.Stat(filepath.Join(bin, "git")); err != nil {
		return nil // laid out another way: the git PATH has is fine
	}
	return os.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

// first is the project every test starts from: made once, in the throwaway
// home, and copied. A copy costs one git, the project itself a dozen.
var first struct {
	once sync.Once
	repo Repo
	tip  string // "" when it could not be made
}

// firstAt is when that project was made, whoever makes it.
const firstAt = "2026-01-02T03:04:05Z"

func made(t *testing.T) (Repo, string) {
	t.Helper()
	first.once.Do(func() {
		dir := filepath.Join(os.Getenv("HOME"), "first", "demo-app")
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		sh(t, filepath.Dir(dir), "init", "-q", "-b", "main", dir)
		write(t, dir, "package.json", `{"name":"demo","scripts":{"test":"vitest"},"dependencies":{"react":"19"}}`)
		write(t, dir, "scripts/check.sh", "npm test\n")
		write(t, dir, "a.txt", "one\n")
		sh(t, dir, "add", "-A")
		cmd := exec.Command("git", "commit", "-qm", "Start")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GIT_AUTHOR_DATE="+firstAt, "GIT_COMMITTER_DATE="+firstAt)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		tip := sh(t, dir, "rev-parse", "HEAD")
		r, err := Open(context.Background(), dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		if r.Name != "Alice" || r.Email != "alice@example.com" {
			t.Fatalf("owner %q %q", r.Name, r.Email)
		}
		first.repo, first.tip = r, tip
	})
	if first.tip == "" {
		t.Fatal("the first project was not made: see the test that began it")
	}
	return first.repo, first.tip
}

// copied is that project at dst, as Open reads it there.
func copied(t *testing.T, dst string) (Repo, string) {
	t.Helper()
	r, tip := made(t)
	if err := os.CopyFS(dst, os.DirFS(r.Path)); err != nil {
		t.Fatal(err)
	}
	sh(t, dst, "update-index", "-q", "--refresh") // the index knows each file by its inode and times
	real, err := filepath.EvalSymlinks(dst)
	if err != nil {
		t.Fatal(err)
	}
	r.Path = real
	return r, tip
}

// TestACopyIsTheProject: what a test starts from is what a new project would
// be, and no copy writes to another.
func TestACopyIsTheProject(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	if got, err := Open(context.Background(), r.Path, "main"); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("Open reads %+v, %v, want %+v", got, err, r)
	}
	mainAt(t, r, tip)
	if out := sh(t, r.Path, "fsck", "--strict"); out != "" {
		t.Errorf("git finds %s", out)
	}
	if at := sh(t, r.Path, "show", "-s", "--format=%aI %cI", tip); at != firstAt+" "+firstAt {
		t.Errorf("the project is of %s, want %s: it took the day, or the environment of the test that made it", at, firstAt)
	}
	if raw := sh(t, r.Path, "diff-files"); raw != "" {
		t.Errorf("the index does not know its files: %s", raw)
	}
	commit(t, r.Path, "a.txt", "two\n", "Change it")
	other, at := project(t)
	mainAt(t, other, at)
	if at != tip {
		t.Errorf("the next copy starts at %s, want %s", at, tip)
	}
}
