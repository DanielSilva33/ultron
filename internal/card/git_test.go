package card

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
)

// hermetic keeps the host's git config out of the tests. The card's git
// drops every GIT_*, so it reads the global config from HOME.
func hermetic(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "Alice")
		t.Setenv("GIT_"+k+"_EMAIL", "alice@example.com")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimRight(string(out), "\n")
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// localOf is a Local whose one root holds dir as a project folder.
func localOf(dir string) Local {
	return Local{Host: "mac-1", Roots: []string{filepath.Dir(dir)}, Policy: edge.FixturePolicy()}
}

// realTemp is a temp dir by its real path: the card reads a work tree by
// the real path resolveDir returns (macOS TempDir is a symlink).
func realTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// ScratchRepo is a repo on main with one commit, then a branch item/x with
// two more, a modified tracked file, a staged one, an untracked one and an
// ignored one.
func ScratchRepo(t *testing.T) string {
	t.Helper()
	hermetic(t)
	dir := realTemp(t)
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, ".gitignore", "*.log\n")
	write(t, dir, "a.go", "package a\n")
	write(t, dir, "b.go", "package b\n")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "Seed the repo")
	run(t, dir, "switch", "-q", "-c", "item/x")
	write(t, dir, "a.go", "package a\n\nfunc A() {}\n")
	run(t, dir, "commit", "-q", "-am", "Add A")
	write(t, dir, "b.go", "package b\n\nfunc B() {}\n")
	run(t, dir, "commit", "-q", "-am", "Add B")
	write(t, dir, "a.go", "package a\n\nfunc A() int { return 1 }\n")
	write(t, dir, "c.go", "package c\n")
	run(t, dir, "add", "c.go")
	write(t, dir, "new.go", "package n\n")
	write(t, dir, "debug.log", "ignored\n")
	return dir
}

func TestReadGitListsLogAndStatus(t *testing.T) {
	dir := ScratchRepo(t)
	g := ReadGit(context.Background(), dir, localOf(dir))
	base := run(t, dir, "rev-parse", "--short", "main")
	if g.Err != "" || g.Branch != "main" || g.Base != base || g.Head != run(t, dir, "rev-parse", "--short", "HEAD") {
		t.Fatalf("git %+v (base %s)", g, base)
	}
	var log []string
	for _, c := range g.Commits {
		log = append(log, c.SHA+" "+c.Subject)
	}
	if want := run(t, dir, "log", "--format=%h %s", "main..HEAD"); strings.Join(log, "\n") != want || len(log) != 2 {
		t.Errorf("commits %q, want %q", log, want)
	}
	if want := run(t, dir, "status", "--porcelain"); strings.Join(g.Dirty, "\n") != want || len(g.Dirty) != 3 {
		t.Errorf("dirty %q, want %q", g.Dirty, want)
	}
}

func TestDefaultBranch(t *testing.T) {
	dir := ScratchRepo(t)
	if b := DefaultBranch(context.Background(), dir); b != "main" {
		t.Errorf("local main: %q", b)
	}
	// origin/HEAD wins over a local main; the local branch of its name is
	// preferred over the remote-tracking one.
	run(t, dir, "branch", "-q", "trunk", "main")
	run(t, dir, "update-ref", "refs/remotes/origin/trunk", "main")
	run(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if b := DefaultBranch(context.Background(), dir); b != "trunk" {
		t.Errorf("origin/HEAD with local trunk: %q", b)
	}
	run(t, dir, "branch", "-q", "-D", "trunk")
	if b := DefaultBranch(context.Background(), dir); b != "origin/trunk" {
		t.Errorf("origin/HEAD without local trunk: %q", b)
	}
	run(t, dir, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	run(t, dir, "branch", "-q", "master", "main")
	if b := DefaultBranch(context.Background(), dir); b != "main" {
		t.Errorf("main and master: %q", b)
	}
	run(t, dir, "branch", "-q", "-D", "master")
	run(t, dir, "branch", "-q", "-m", "main", "master")
	if b := DefaultBranch(context.Background(), dir); b != "master" {
		t.Errorf("master: %q", b)
	}
	run(t, dir, "branch", "-q", "-m", "master", "dev")
	if b := DefaultBranch(context.Background(), dir); b != "" {
		t.Errorf("none: %q", b)
	}
	if g := ReadGit(context.Background(), dir, localOf(dir)); g.Base != "" || len(g.Commits) != 0 || g.Head == "" {
		t.Errorf("no default branch: %+v", g)
	}
}

func TestReadGitMissingOrNotARepo(t *testing.T) {
	hermetic(t)
	if g := ReadGit(context.Background(), filepath.Join(t.TempDir(), "gone"), Local{}); g.Err != "cwd gone" {
		t.Errorf("gone: %+v", g)
	}
	if g := ReadGit(context.Background(), t.TempDir(), Local{}); g.Err != "not a git repository" {
		t.Errorf("plain dir: %+v", g)
	}
}

func TestSnapshotLeavesIndexAndTreeAlone(t *testing.T) {
	dir := ScratchRepo(t)
	indexPath := filepath.Join(dir, ".git", "index")
	status := run(t, dir, "status", "--porcelain")
	index, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	head := run(t, dir, "rev-parse", "HEAD")
	sha, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir))
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(indexPath)
	if !bytes.Equal(index, after) {
		t.Error("the real index changed")
	}
	if s := run(t, dir, "status", "--porcelain"); s != status {
		t.Errorf("status changed:\n%s\nwant\n%s", s, status)
	}
	if h := run(t, dir, "rev-parse", "HEAD"); h != head {
		t.Errorf("HEAD moved to %s", h)
	}
	if got := run(t, dir, "rev-parse", "--short", "refs/wip/agent-1"); got != sha {
		t.Errorf("ref %s, returned %s", got, sha)
	}
	if p := run(t, dir, "rev-parse", "refs/wip/agent-1^"); p != head {
		t.Errorf("parent %s, want HEAD %s", p, head)
	}
	files := run(t, dir, "ls-tree", "-r", "--name-only", "refs/wip/agent-1")
	if files != ".gitignore\na.go\nb.go\nc.go\nnew.go" {
		t.Errorf("snapshot files:\n%s", files)
	}
	if body := run(t, dir, "show", "refs/wip/agent-1:a.go"); !strings.Contains(body, "return 1") {
		t.Errorf("snapshot a.go is not the worktree's: %s", body)
	}

	// Idempotent: no change, same commit; a change, a new one on the same parent.
	// A second apart, so a rebuilt commit cannot match by timestamp.
	time.Sleep(1100 * time.Millisecond)
	if again, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err != nil || again != sha {
		t.Errorf("unchanged tree: %s %v, want %s", again, err, sha)
	}
	write(t, dir, "new.go", "package n\n\nvar N = 1\n")
	if next, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err != nil || next == sha {
		t.Errorf("changed tree kept %s (%v)", next, err)
	}
	if s := run(t, dir, "--no-optional-locks", "status", "--porcelain"); s != status {
		t.Errorf("status changed after second snapshot:\n%s", s)
	}
}

func TestSnapshotBeforeFirstCommit(t *testing.T) {
	hermetic(t)
	dir := realTemp(t)
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.go", "package a\n")
	if _, err := Snapshot(context.Background(), dir, "r1", localOf(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "index")); !os.IsNotExist(err) {
		t.Errorf("a real index appeared: %v", err)
	}
	if files := run(t, dir, "ls-tree", "-r", "--name-only", "refs/wip/r1"); files != "a.go" {
		t.Errorf("files %q", files)
	}
}

// A refs/wip/<run> an agent made a symref to main is refused: writing
// through it would move main onto the snapshot.
func TestSnapshotRefusesASymbolicWIPRef(t *testing.T) {
	dir := ScratchRepo(t)
	main := run(t, dir, "rev-parse", "refs/heads/main")
	run(t, dir, "symbolic-ref", "refs/wip/agent-1", "refs/heads/main")
	if _, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err == nil || !strings.Contains(err.Error(), "symbolic ref") {
		t.Errorf("snapshot: %v", err)
	}
	if got := run(t, dir, "rev-parse", "refs/heads/main"); got != main {
		t.Errorf("main moved to %s", got)
	}
	if got := run(t, dir, "symbolic-ref", "refs/wip/agent-1"); got != "refs/heads/main" {
		t.Errorf("symref now %q", got)
	}
}

func TestWIPRefRejectsUnsafeIDs(t *testing.T) {
	for _, id := range []string{"", "a/b", "a..b", ".x", "x.lock", "x.", "a b", "a:b", "a[1]", "@{u}", strings.Repeat("x", 129)} {
		if _, err := WIPRef(id); err == nil {
			t.Errorf("%q accepted", id)
		}
	}
	if r, err := WIPRef("a1b2-c3_d4.e"); err != nil || r != "refs/wip/a1b2-c3_d4.e" {
		t.Errorf("%s %v", r, err)
	}
}

// An ancestor of the resolved top swapped for a symlink after resolveDir
// sends git into another repository: ReadGit and Snapshot refuse, and the
// other repository gets no ref.
func TestReadGitAndSnapshotRefuseAMovedTree(t *testing.T) {
	hermetic(t)
	base := realTemp(t)
	dir := filepath.Join(base, "a", "wt")
	evil := filepath.Join(base, "evil")
	local := Local{Roots: []string{base}, Policy: edge.FixturePolicy()}
	for _, d := range []string{dir, filepath.Join(evil, "wt")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		run(t, d, "init", "-q", "-b", "main")
		write(t, d, "a.go", "package a\n")
	}
	// Anchor: before the swap the snapshot lands in dir.
	if _, err := Snapshot(context.Background(), dir, "agent-0", local); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(base, "a"), filepath.Join(base, "a.old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evil, filepath.Join(base, "a")); err != nil {
		t.Fatal(err)
	}
	if g := ReadGit(context.Background(), dir, local); g.Err != errMoved.Error() {
		t.Errorf("read: %+v", g)
	}
	if _, err := Snapshot(context.Background(), dir, "agent-1", local); err != errMoved {
		t.Errorf("snapshot: %v", err)
	}
	if out := run(t, filepath.Join(evil, "wt"), "for-each-ref", "refs/wip"); out != "" {
		t.Errorf("snapshot landed in the swapped-in repo: %s", out)
	}
}

// No inherited GIT_* reaches the card's git (a git hook exports GIT_DIR and
// friends; GIT_CONFIG_*, GIT_NAMESPACE and GIT_ALTERNATE_OBJECT_DIRECTORIES
// redirect it too): it sees only the ceiling, the snapshot's own index and
// identity.
func TestGitStripsRepoEnv(t *testing.T) {
	dir := realTemp(t)
	envLog := filepath.Join(t.TempDir(), "env")
	stubGit(t, `env | grep '^GIT_\|^ULTRON_CANARY' >> '`+envLog+`'
case "$*" in *show-toplevel*) pwd -P; echo "$PWD/.git"; echo "$PWD/.git";; *symbolic-ref*) exit 1;; *) echo 0123abc;; esac`)
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	evil := t.TempDir()
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_EXEC_PATH", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_KEY_0", "GIT_AUTHOR_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, filepath.Join(evil, k))
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("ULTRON_CANARY", "1")
	_ = ReadGit(context.Background(), dir, localOf(dir))
	_, _ = Snapshot(context.Background(), dir, "agent-1", localOf(dir))
	b, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	// Anchor: the stub saw the environment, the temp index included.
	if !strings.Contains(string(b), "ULTRON_CANARY=1") || !strings.Contains(string(b), "GIT_INDEX_FILE=") {
		t.Fatalf("anchor: env %q", b)
	}
	ours := map[string]bool{"GIT_CEILING_DIRECTORIES": true, "GIT_NO_LAZY_FETCH": true, "GIT_ALLOW_PROTOCOL": true, "GIT_INDEX_FILE": true, "GIT_AUTHOR_NAME": true,
		"GIT_AUTHOR_EMAIL": true, "GIT_COMMITTER_NAME": true, "GIT_COMMITTER_EMAIL": true}
	for _, l := range lines(strings.TrimRight(string(b), "\n")) {
		k, v, _ := strings.Cut(l, "=")
		if strings.HasPrefix(k, "GIT_") && !ours[k] || strings.Contains(v, evil) ||
			k == "GIT_INDEX_FILE" && !strings.Contains(v, "ultron-wip-") {
			t.Errorf("git saw %s", l)
		}
	}
}

// git comes from PATH as an absolute path or not at all: a relative PATH
// entry (resolved against an agent's cwd) is refused, and the card says so
// before git runs.
func TestLookGitRefusesRelative(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, path := range []string{"bin", ".", ""} {
		t.Setenv("PATH", path)
		if p, err := lookGit(); err == nil || p != "" {
			t.Errorf("PATH %q: %q %v", path, p, err)
		}
	}
	// execerrdot=0 makes LookPath answer a relative path with no error.
	t.Setenv("GODEBUG", "execerrdot=0")
	t.Setenv("PATH", "bin")
	if p, err := lookGit(); err == nil || p != "" {
		t.Errorf("execerrdot=0: %q %v", p, err)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin"))
	if p, err := lookGit(); err != nil || p != filepath.Join(dir, "bin", "git") {
		t.Errorf("absolute PATH: %q %v", p, err)
	}

	oldBin, oldPath := gitBin, gitPath
	t.Cleanup(func() { gitBin, gitPath = oldBin, oldPath })
	gitBin, gitPath = "", lookGit
	t.Setenv("PATH", "bin")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, edge.FixtureProject, "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	if _, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp("wt"), nil), Options{Local: local}); !strings.Contains(refusal, "no absolute git on PATH") {
		t.Errorf("refusal %q", refusal)
	}
	if _, err := git(context.Background(), dir, nil, "--version"); err == nil {
		t.Error("git ran from a relative PATH entry")
	}
}
