package lane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const item = "DEMO-1"

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "lane-home-")
	if err != nil {
		panic(err)
	}
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_NOSYSTEM": "1"} {
		os.Setenv(k, v)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Alice\n\temail = alice@example.com\n[maintenance]\n\tauto = false\n"), 0o600); err != nil {
		panic(err)
	}
	if err := quickGit(); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// sh is plain git, as the operator or a worker runs it.
func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, dir, name, text, msg string) string {
	t.Helper()
	write(t, dir, name, text)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-qm", msg)
	return sh(t, dir, "rev-parse", "HEAD")
}

func project(t *testing.T) (Repo, string) {
	t.Helper()
	return copied(t, filepath.Join(t.TempDir(), "demo-app"))
}

func clone(t *testing.T, r Repo) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "work", item)
	if err := r.Clone(context.Background(), item, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

func bundle(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out.bundle")
	sh(t, dir, "bundle", "create", "-q", out, "item/"+item, "^main")
	return out
}

// fetched takes the clone's branch as the executor does and gives the head
// the lane wrote for it.
func fetched(t *testing.T, r Repo, dir string) string {
	t.Helper()
	got, err := r.Take(context.Background(), item, bundle(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	return got.Head
}

func mainAt(t *testing.T, r Repo, want string) {
	t.Helper()
	if got := sh(t, r.Path, "rev-parse", "main"); got != want {
		t.Errorf("main is at %.12s, want %.12s", got, want)
	}
	if st := sh(t, r.Path, "status", "--porcelain", "-uno"); st != "" {
		t.Errorf("the main checkout is dirty: %s", st)
	}
}

func TestCloneIsApart(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	dst := clone(t, r)
	if got := sh(t, dst, "rev-parse", "HEAD"); got != tip || sh(t, dst, "branch", "--show-current") != "item/"+item || sh(t, dst, "remote") != "" {
		t.Errorf("clone at %s on %s, remotes %q", got, sh(t, dst, "branch", "--show-current"), sh(t, dst, "remote"))
	}
	objects := 0
	err := filepath.WalkDir(filepath.Join(dst, ".git/objects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if objects++; fi.Sys().(*syscall.Stat_t).Nlink != 1 {
			t.Errorf("%s is a hard link", d.Name())
		}
		if d.Name() == "alternates" {
			t.Error("the clone borrows the project's objects")
		}
		return nil
	})
	if err != nil || objects == 0 {
		t.Errorf("%d objects, %v", objects, err)
	}
	if err := r.Clone(context.Background(), item, dst); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Errorf("a second clone over the first: %v", err)
	}
}

func TestOpenRefusesARemote(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	sh(t, r.Path, "remote", "add", "origin", "https://example.com/x.git")
	if _, err := Open(context.Background(), r.Path, "main"); err == nil || !strings.Contains(err.Error(), "has a remote") {
		t.Errorf("open: %v", err)
	}
}

// A worker owns its clone's config, hooks and attributes. Nothing it plants
// there runs when its head is fetched, merged and landed.
func TestHostileCloneConfigRunsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	dst := clone(t, r)
	write(t, dst, ".gitattributes", "* filter=evil diff=evil merge=evil\n")
	head := commit(t, dst, "b.txt", "two\n", "Add b")
	file := bundle(t, dst)
	canary := filepath.Join(t.TempDir(), "ran")
	evil := filepath.Join(t.TempDir(), "evil.sh")
	if err := os.WriteFile(evil, []byte("#!/bin/sh\ntouch '"+canary+"'\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"core.fsmonitor", evil}, {"core.pager", evil}, {"core.hooksPath", filepath.Dir(evil)}, {"core.sshCommand", evil},
		{"filter.evil.clean", evil}, {"filter.evil.smudge", evil}, {"diff.evil.command", evil}, {"diff.evil.textconv", evil}, {"merge.evil.driver", evil},
		{"uploadpack.packObjectsHook", evil}, {"gpg.program", evil}, {"log.showSignature", "true"}} {
		sh(t, dst, "config", kv[0], kv[1])
	}
	for _, h := range []string{"post-checkout", "post-merge", "reference-transaction", "pre-auto-gc", "fsmonitor-watchman"} {
		if err := os.Symlink(evil, filepath.Join(filepath.Dir(evil), h)); err != nil {
			t.Fatal(err)
		}
	}
	// The canaries work: the worker's own git runs them.
	exec.Command("git", "-C", dst, "status").Run()
	if _, err := os.Stat(canary); err != nil {
		t.Fatal("the hostile config runs nothing even in the clone: the test proves nothing")
	}
	os.Remove(canary)

	got, err := r.Fetch(ctx, item, file)
	if err != nil || got == head || sh(t, r.Path, "rev-parse", Ref(item)) != got {
		t.Fatalf("fetch: %s, %v", got, err)
	}
	mainAt(t, r, tip)
	m, err := r.Merge(ctx, item, got)
	if err != nil || !m.FF || m.SHA != got {
		t.Fatalf("merge: %+v, %v", m, err)
	}
	if err := r.Advance(ctx, m); err != nil {
		t.Fatal(err)
	}
	mainAt(t, r, got)
	if _, err := os.Stat(canary); err == nil {
		t.Error("code from the clone's config ran")
	}
	// The clone itself, or a link, in the bundle's place: git never enters it.
	for name, p := range map[string]string{"the clone": dst, "a link": filepath.Join(t.TempDir(), "l")} {
		if name == "a link" {
			if err := os.Symlink(file, p); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.Fetch(ctx, item, p); err == nil || !strings.Contains(err.Error(), map[string]string{"the clone": "is not a regular file", "a link": "symbolic links"}[name]) {
			t.Errorf("%s as a bundle: %v", name, err)
		}
	}
	if _, err := os.Stat(canary); err == nil {
		t.Error("git ran in the clone")
	}
}

func TestFetchRefusesARange(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	for name, c := range map[string]struct {
		do  func(dir string)
		msg string
	}{
		"no commit of its own": {func(string) {}, "brings 0 commits"},
		"a trailer":            {func(dir string) { commit(t, dir, "b", "b", "Add b\n\nReviewed-by: Bob <bob@example.com>") }, "carries a trailer"},
		"an attribution line":  {func(dir string) { commit(t, dir, "b", "b", "Add b\n\nGenerated with [Claude Code](x)\n\nmore text") }, "attribution line"},
		"a path that writes .git": {func(dir string) {
			commit(t, dir, "b", "[core]\n", "Add b")
			obj := sh(t, dir, "rev-parse", "HEAD:b")
			mk := func(line string) string {
				cmd := exec.Command("git", "-C", dir, "mktree")
				cmd.Stdin = strings.NewReader(line)
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out))
			}
			tree := mk("040000 tree " + mk("100644 blob "+obj+"\tconfig\n") + "\t.git\n")
			sh(t, dir, "update-ref", "refs/heads/item/"+item, sh(t, dir, "commit-tree", tree, "-p", "HEAD", "-m", "Plant"))
		}, "has a file name git does not take"},
	} {
		dst := clone(t, r)
		c.do(dst)
		file := filepath.Join(t.TempDir(), "out.bundle")
		sh(t, dst, "bundle", "create", "-q", file, "item/"+item)
		if _, err := r.Fetch(context.Background(), item, file); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v; want %q", name, err, c.msg)
		}
		if refs := sh(t, r.Path, "for-each-ref", "refs/lane"); refs != "" {
			t.Errorf("%s: a refused head is at %s", name, refs)
		}
	}
	mainAt(t, r, tip)
}

// fakeBrain keeps the verdicts and the question a landing posts.
type fakeBrain struct {
	it     api.ItemDetail
	head   api.GateHead
	posts  []string
	fail   error
	text   int64           // the line the task's text changed at: an approval read before it is ended
	claims int             // of a landing, asked
	no     error           // what the claim of a landing is answered with
	older  bool            // the brain is from before the claim
	seen   int64           // of the newest approval
	reads  int             // of the head
	read   func(reads int) // runs in each
}

func (b *fakeBrain) Item(context.Context, string) (api.ItemDetail, error) { return b.it, nil }
func (b *fakeBrain) Head(context.Context, string) (api.GateHead, error) {
	h := b.head
	if b.reads++; !b.older {
		h.Pos = max(h.Pos, 1)
	}
	if b.read != nil {
		b.read(b.reads)
	}
	return h, nil
}
func (b *fakeBrain) Landing(_ context.Context, _, sha string) error {
	b.claims++
	return b.no
}
func (b *fakeBrain) Approve(_ context.Context, _, sha, by string, seen int64) error {
	if b.seen = seen; seen < b.text {
		return &EndedError{Why: "the text changed after this review read it"}
	}
	b.posts = append(b.posts, "approve "+by)
	if b.fail == nil {
		b.head.State, b.head.ApprovedSHA = "landing", sha
	}
	return b.fail
}
func (b *fakeBrain) Changes(context.Context, string, string) error {
	b.posts = append(b.posts, "changes")
	return nil
}
func (b *fakeBrain) Ask(_ context.Context, _ string, _ int64, q string) error {
	b.posts = append(b.posts, "ask")
	if scanner.Suspicious(q) { // the item service's own rule
		return fmt.Errorf("ask: %w", &brainclient.StatusError{Status: http.StatusUnprocessableEntity})
	}
	b.it.Events = append(b.it.Events, api.ItemEvent{Op: "block", By: "agent", Data: map[string]any{"reason": q}})
	return nil
}
func (b *fakeBrain) answer(by, text string) {
	b.it.Events = append(b.it.Events, api.ItemEvent{Op: "unblock", By: by, Data: map[string]any{"answer": text}})
}

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// landing is a head fetched from a clone, with an item in review at it.
func landing(t *testing.T, name, text string) (Lander, *fakeBrain, string, string) {
	t.Helper()
	r, tip := project(t)
	dst := clone(t, r)
	head := commit(t, dst, name, text, "Change "+name)
	head = fetched(t, r, dst)
	until := now.Add(time.Hour)
	b := &fakeBrain{it: api.ItemDetail{Item: api.Item{ID: item, LaneUntil: &until}}, head: api.GateHead{Project: "demo-app", State: "review", SHA: head}}
	return Lander{Repo: r, Brain: b, Projects: []string{"demo-app"}, Now: func() time.Time { return now }}, b, head, tip
}

func TestLandFastForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, b, head, _ := landing(t, "b.txt", "two\n")
	if m, err := l.Land(ctx, item, head, "run-9"); err != nil || !m.FF {
		t.Fatalf("%+v, %v", m, err)
	}
	mainAt(t, l.Repo, head)
	if !slices.Equal(b.posts, []string{"approve run-9"}) {
		t.Errorf("posts %v", b.posts)
	}
	// A run that died before the proof: the second one finds main there.
	b.head = api.GateHead{Project: "demo-app", State: "landing", ApprovedSHA: head}
	if m, err := l.Land(ctx, item, "", ""); err != nil || !m.Done {
		t.Errorf("again: %+v, %v", m, err)
	}
}

func TestLandSaysThatMainMoved(t *testing.T) {
	for name, c := range map[string]struct {
		file, outcome string
		other, want   bool   // the gate's verdict is of another head
		landing       string // the head approved before, with the item in landing
	}{
		"a conflict":                              {file: "b.txt", want: true},
		"a red merge of a green head":             {file: "c.txt", outcome: "green", want: true},
		"a red merge of a head with no verdict":   {file: "c.txt"},
		"a red merge of a red head":               {file: "c.txt", outcome: "red"},
		"a red merge, and another head was green": {file: "c.txt", outcome: "green", other: true},
		"a red merge after another merge of it":   {file: "c.txt", outcome: "green", other: true, landing: "it", want: true},
		"the red merge itself is the gated head":  {file: "c.txt", outcome: "red", other: true, landing: "it", want: true},
		"another head was approved":               {file: "c.txt", outcome: "green", other: true, landing: "other"},
	} {
		l, b, head, tip := landing(t, "b.txt", "two\n")
		b.head.Outcome = c.outcome
		if c.other {
			b.head.SHA = tip
		}
		if c.landing != "" {
			b.head.State, b.head.ApprovedSHA = "landing", tip
			if c.landing == "it" {
				b.head.ApprovedSHA = head
			}
		}
		commit(t, l.Repo.Path, c.file, "other\n", "Mine")
		l.Gate = func(context.Context, string, string) (string, error) { return "a test failed", nil }
		_, err := l.Land(context.Background(), item, head, "run-9")
		if stop := (*StopError)(nil); !errors.As(err, &stop) || stop.Conflict != c.want {
			t.Errorf("%s: %v, want main's doing %v", name, err, c.want)
		}
	}
}

// Every way a landing ends short leaves main, and its files, where they were.
func TestLandFailuresLeaveMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	green := func(ok bool, err error) Gate {
		return func(context.Context, string, string) (string, error) {
			if ok || err != nil {
				return "", err
			}
			return "FAIL x", nil
		}
	}
	for name, c := range map[string]struct {
		set   func(l *Lander, b *fakeBrain) // moves main or breaks one step
		msg   string
		stop  bool
		posts []string
	}{
		"no ok":       {func(l *Lander, b *fakeBrain) { b.it.LaneUntil = nil }, "no live ok", false, nil},
		"an ended ok": {func(l *Lander, b *fakeBrain) { b.it.LaneUntil = &now }, "no live ok", false, nil},
		"no list":     {func(l *Lander, b *fakeBrain) { l.Projects = nil }, "not on the lane's list", false, nil},
		"not listed":  {func(l *Lander, b *fakeBrain) { l.Projects = []string{"demo", "demo-app-2"} }, "not on the lane's list", false, nil},
		"in running":  {func(l *Lander, b *fakeBrain) { b.head.State = "running" }, "no approved head", false, nil},
		"the brain refuses the approval": {func(l *Lander, b *fakeBrain) { b.fail = errors.New("forbidden") }, "forbidden", false,
			[]string{"approve run-9"}},
		"a conflict": {func(l *Lander, b *fakeBrain) { commit(t, l.Repo.Path, "b.txt", "other\n", "Mine") }, `conflicts with main in ["b.txt"]`, true, []string{"changes"}},
		"moved, no gate": {func(l *Lander, b *fakeBrain) { commit(t, l.Repo.Path, "c.txt", "c\n", "Mine") }, ErrNoGate.Error(), false,
			[]string{"approve run-9"}},
		"moved, red merge": {func(l *Lander, b *fakeBrain) {
			commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
			l.Gate = green(false, nil)
		}, "is red: FAIL x", true, []string{"approve run-9", "changes"}},
		"moved, the gate did not run": {func(l *Lander, b *fakeBrain) {
			commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
			l.Gate = green(true, errors.New("lock held"))
		}, "lock held", false, []string{"approve run-9"}},
		"a halt": {func(l *Lander, b *fakeBrain) { l.Halted = func() bool { return true } }, "halted: main stays", false, []string{"approve run-9"}},
		"a halt during the merge's gate": {func(l *Lander, b *fakeBrain) {
			commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
			halted := false
			l.Halted = func() bool { return halted }
			l.Gate = func(context.Context, string, string) (string, error) { halted = true; return "", nil }
		}, "halted: main stays", false, []string{"approve run-9"}},
		"another branch": {func(l *Lander, b *fakeBrain) { sh(t, l.Repo.Path, "checkout", "-q", "-b", "wip") }, "it is not on main", false,
			[]string{"approve run-9"}},
	} {
		l, b, head, _ := landing(t, "b.txt", "two\n")
		c.set(&l, b)
		before := sh(t, l.Repo.Path, "rev-parse", "main")
		_, err := l.Land(ctx, item, head, "run-9")
		var stop *StopError
		if err == nil || !strings.Contains(err.Error(), c.msg) || errors.As(err, &stop) != c.stop {
			t.Errorf("%s: %v; want %q", name, err, c.msg)
		}
		if !slices.Equal(b.posts, c.posts) {
			t.Errorf("%s: posts %v, want %v", name, b.posts, c.posts)
		}
		mainAt(t, l.Repo, before)
	}
}

// Main moved past an approved head. The rebased one is a new head: it lands
// from landing with an approval and a hold answer of its own.
func TestLandANewHeadFromLanding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, b, old, _ := landing(t, "scripts/check.sh", "true\n")
	if _, err := l.Land(ctx, item, old, "run-9"); err == nil {
		t.Fatal("a held head landed")
	}
	b.answer("operator", "yes")
	mine := commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
	if _, err := l.Land(ctx, item, old, "run-9"); !errors.Is(err, ErrNoGate) {
		t.Fatalf("main moved, no gate: %v", err)
	}
	dst := clone(t, l.Repo)
	head := commit(t, dst, "scripts/check.sh", "true\n", "Change the check again")
	head = fetched(t, l.Repo, dst)
	refused := func(sha, by, msg string) {
		t.Helper()
		if _, err := l.Land(ctx, item, sha, by); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("land %.12s by %q: %v; want %q", sha, by, err, msg)
		}
		mainAt(t, l.Repo, mine)
	}
	refused(head, "", "name the reviewed commit and its reviewer")
	refused(head, "run-9", "the item asks: hold @"+head)
	b.answer("operator", "yes")
	m, err := l.Land(ctx, item, head, "run-9")
	if err != nil || !m.FF || m.SHA != head {
		t.Fatalf("%+v, %v", m, err)
	}
	mainAt(t, l.Repo, head)
	if want := []string{"ask", "approve run-9", "ask", "approve run-9"}; !slices.Equal(b.posts, want) {
		t.Errorf("posts %v, want %v", b.posts, want)
	}
	// A red merge took the approval back: nothing is left to go on with.
	b.head.ApprovedSHA = ""
	if _, err := l.Land(ctx, item, "", ""); err == nil || !strings.Contains(err.Error(), "no approved head") {
		t.Errorf("no approved head: %v", err)
	}
}

// What he or a reviewer says while the merge gate runs still counts.
func TestLandReadsAgainBeforeMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		during func(b *fakeBrain)
		msg    string
	}{
		"a revoke":         {func(b *fakeBrain) { b.it.LaneUntil = nil }, "no live ok"},
		"the ok ended":     {func(b *fakeBrain) { b.it.LaneUntil = &now }, "no live ok"},
		"a drop":           {func(b *fakeBrain) { b.head.State = "dropped" }, "it is in dropped"},
		"a block":          {func(b *fakeBrain) { b.head.State = "blocked" }, "it is in blocked"},
		"a changes":        {func(b *fakeBrain) { b.head.ApprovedSHA = "" }, "no longer its approved head"},
		"another approval": {func(b *fakeBrain) { b.head.ApprovedSHA = strings.Repeat("a", 40) }, "no longer its approved head"},
	} {
		l, b, head, _ := landing(t, "b.txt", "two\n")
		mine := commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
		gated := 0
		l.Gate = func(context.Context, string, string) (string, error) {
			gated++
			c.during(b)
			return "", nil
		}
		if _, err := l.Land(ctx, item, head, "run-9"); err == nil || !strings.Contains(err.Error(), c.msg) || gated != 1 {
			t.Errorf("%s: %v after %d gates; want %q", name, err, gated, c.msg)
		}
		mainAt(t, l.Repo, mine)
	}
}

func TestLandMergesUnderAGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, head, _ := landing(t, "b.txt", "two\n")
	mine := commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
	var gated []string
	l.Gate = func(_ context.Context, _, sha string) (string, error) {
		gated = append(gated, sha)
		mainAt(t, l.Repo, mine)
		return "", nil
	}
	m, err := l.Repo.Merge(ctx, item, head)
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.Land(ctx, item, head, "run-9")
	if err != nil || got.FF || got.SHA != m.SHA || !slices.Equal(gated, []string{m.SHA}) {
		t.Fatalf("%+v, gated %v, %v", got, gated, err)
	}
	mainAt(t, l.Repo, m.SHA)
	if p := sh(t, l.Repo.Path, "show", "-s", "--format=%P %an", "main"); p != mine+" "+head+" Alice" {
		t.Errorf("merge commit: %s", p)
	}
	if b, err := os.ReadFile(filepath.Join(l.Repo.Path, "b.txt")); err != nil || string(b) != "two\n" {
		t.Errorf("b.txt in the checkout: %q, %v", b, err)
	}
}

func TestAdvanceIsACompareAndSwap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, head, tip := landing(t, "a.txt", "two\n")
	m, err := l.Repo.Merge(ctx, item, head)
	if err != nil {
		t.Fatal(err)
	}
	write(t, l.Repo.Path, "a.txt", "his edit\n")
	if err := l.Repo.Advance(ctx, m); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "local edits") {
		t.Errorf("dirty: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.Repo.Path, "a.txt")); string(b) != "his edit\n" || sh(t, l.Repo.Path, "rev-parse", "main") != tip {
		t.Errorf("his edit reads %q", b)
	}
	sh(t, l.Repo.Path, "checkout", "-q", "a.txt")
	moved := commit(t, l.Repo.Path, "c.txt", "c\n", "Mine")
	if err := l.Repo.Advance(ctx, m); !errors.Is(err, ErrMoved) {
		t.Errorf("moved: %v", err)
	}
	mainAt(t, l.Repo, moved)
}

// A file main ignores is still his: a head that brings the same path stops,
// and neither the file nor main changes.
func TestAdvanceKeepsAnIgnoredFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, head, tip := landing(t, "local/notes.txt", "theirs\n")
	write(t, l.Repo.Path, ".git/info/exclude", "local/\n")
	write(t, l.Repo.Path, "local/notes.txt", "his\n")
	if st := sh(t, l.Repo.Path, "status", "--porcelain"); st != "" {
		t.Fatalf("the file is not an ignored one: %s", st)
	}
	if _, err := l.Land(ctx, item, head, "run-9"); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "git merge") {
		t.Errorf("land: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(l.Repo.Path, "local/notes.txt")); err != nil || string(b) != "his\n" {
		t.Errorf("his file reads %q, %v", b, err)
	}
	mainAt(t, l.Repo, tip)
}

// A git that never answers is stopped, its open pipe included. The path of
// git is read once per process, so a child of its own meets the stub.
func TestGitCallHasAnEnd(t *testing.T) {
	t.Parallel()
	if os.Getenv("LANE_HUNG_GIT") == "" {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestGitCallHasAnEnd$", "-test.v")
		cmd.Env = append(os.Environ(), "LANE_HUNG_GIT=1", "PATH="+bin+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "2 calls stopped") {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}
	gitCall = 200 * time.Millisecond
	r, stopped := Repo{Path: t.TempDir(), Main: "main"}, 0
	for name, call := range map[string]func(context.Context) error{
		"run":         func(ctx context.Context) error { _, err := r.tip(ctx); return err },
		"ownerConfig": func(ctx context.Context) error { _, err := ownerConfig(ctx, r.Path, "user.name"); return err },
	} {
		start := time.Now()
		if err := call(context.Background()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 15*time.Second {
			t.Errorf("%s: %v after %s", name, err, time.Since(start))
			continue
		}
		stopped++
	}
	t.Logf("%d calls stopped", stopped)
}

// The disk may fold case where git does not, so this one asks no disk.
func TestHoldPatterns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{{"scripts/**", "scripts/a/b", true}, {"scripts/**", "Scripts/check.sh", true}, {"scripts/**", "scripts", true}, {"scripts/**", "scripts.md", false},
		{"scripts/**", "web/scripts/a", false}, {"**/Dockerfile", "a/dockerfile", true}, {"**/Dockerfile", "Dockerfile", true},
		{"**/Dockerfile", "Dockerfile/a", false}, {"compose.yaml", "a/compose.yaml", false},
		{"**/.claude/**", ".claude/settings.json", true}, {"**/.claude/**", "web/.Claude/a/b", true}, {"**/.claude/**", "web/my.claude/a", false},
		{"**/.env*", "web/.env.local", true}, {"**/[", "a", true}} {
		if got, _ := holds(c.pattern, c.path); got != c.want {
			t.Errorf("%s holds %s = %v", c.pattern, c.path, got)
		}
	}
	// Another name of the same file, to a disk that folds more than ASCII.
	for _, c := range []struct {
		pattern, path string
		held, alias   bool
	}{{"scripts/**", "\u017fcripts/check.sh", true, true}, {"**/.claude/**", "a/.claude/a\u00e7\u00e3o.md", true, false},
		{"**/.gitconfig", ".gitcon\ufb01g", true, true}, {"**/.npmrc", "a\u00e7\u00e3o.md", false, false}} {
		if held, alias := holds(c.pattern, c.path); held != c.held || alias != c.alias {
			t.Errorf("%s holds %q = %v, alias %v", c.pattern, c.path, held, alias)
		}
	}
}

func TestHoldRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pkg = `{"name":"demo","scripts":{"test":"%"},"dependencies":{"react":"19"^}}`
	for name, c := range map[string]struct{ path, text, want string }{
		"the gate script":     {"scripts/check.sh", "true\n", "scripts/check.sh +1/-1"},
		"a new dependency":    {"package.json", strings.NewReplacer("%", "vitest", "^", `,"left-pad":"1"`).Replace(pkg), "package.json dependencies +1/-1 new left-pad"},
		"a package script":    {"package.json", strings.NewReplacer("%", "true", "^", "").Replace(pkg), "package.json scripts +1/-1"},
		"a nested package":    {"web/package.json", `{"scripts":{"postinstall":"x"}}`, "web/package.json scripts +1/-0 new postinstall"},
		"not JSON any more":   {"package.json", "{", "package.json scripts"},
		"a caller's pattern":  {"src/theme.ts", "x\n", "src/theme.ts +1/-0"},
		"other package keys":  {"package.json", `{"name":"other","scripts":{"test":"vitest"},"dependencies":{"react":"19"}}`, ""},
		"a plain file":        {"src/scripts.ts", "x\n", ""},
		"an env by its word":  {"src/env.ts", "x\n", ""},
		"the manager":         {"package.json", strings.NewReplacer("%", "vitest", "^", "").Replace(`{"packageManager":"pnpm@9.0.0+sha512.ab",` + pkg[1:]), "package.json packageManager +1/-1"},
		"one file, two holds": {"web/.claude/.env", "x\n", ": web/.claude/.env +1/-0; Answer"},
	} {
		l, b, head, tip := landing(t, c.path, c.text)
		l.Hold = []string{"src/theme.ts"}
		_, err := l.Land(ctx, item, head, "run-9")
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) || !slices.Equal(b.posts, []string{"ask"}) {
			t.Errorf("%s: %v, posts %v; want %q", name, err, b.posts, c.want)
		}
		mainAt(t, l.Repo, tip)
	}
}

// What compose, git, an agent or an installer picks up by its name alone
// waits for his yes: none of these runs inside the fence later.
func TestDefaultHoldNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	names := []string{"compose.override.yaml", "compose.yml", "docker-compose.yml", "docker-compose.override.yml", "deploy/test-pg.compose.yaml",
		"Dockerfile.dev", "web/app.Dockerfile", ".env", "web/.env.local", ".claude/settings.json", "web/.claude/agents/a.md", ".mcp.json",
		"CLAUDE.md", "CLAUDE.local.md", "src/AGENTS.md", "package-lock.json", "npm-shrinkwrap.json", "web/pnpm-lock.yaml", "yarn.lock", "bun.lock",
		"bun.lockb", "go.sum", ".gitmodules", ".gitattributes", "web/.gitattributes", ".npmrc", "docs/SPEC.md", "scripts/new.sh",
		"binding.gyp", "vite.config.ts", "web/eslint.config.js", "node_modules/clsx/index.js", "src/node_modules/clsx/index.js",
		"docker/nginx.conf", ".dockerignore", ".vscode/tasks.json", "web/.cursor/rules/a.md", ".devcontainer/devcontainer.json"}
	names = append(names, hostFiles...)
	r, tip := project(t)
	dst := clone(t, r)
	for _, n := range names {
		write(t, dst, n, "x\n")
	}
	for _, n := range []string{"docs/other.md", "src/api/client.ts", "public/vercel.svg", "src/lib/actions.ts", "src/rc.ts", "docs/github/a.md"} {
		write(t, dst, n, "x\n") // none of these is run by its name
	}
	sh(t, dst, "add", "-Af")
	sh(t, dst, "commit", "-qm", "Add them")
	head := sh(t, dst, "rev-parse", "HEAD")
	head = fetched(t, r, dst)
	held, err := r.Held(ctx, Merge{Tip: tip, SHA: head}, DefaultHold)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range held {
		got = append(got, c.Path)
	}
	slices.Sort(got)
	slices.Sort(names)
	if !slices.Equal(got, names) {
		t.Errorf("held %q\nwant %q", got, names)
	}
}

// hostFiles make GitHub or Vercel run something of what they are sent.
var hostFiles = []string{".github/workflows/deploy.yml", ".github/actions/x/action.yml", ".github/dependabot.yml", "ci/x/action.yaml", "tools/action.yml",
	".devcontainer.json", "vercel.json", "vercel.toml", "vercel.ts", "vercel.mjs", "web/vercel.json", "now.json", ".vercel/output/config.json", ".vercelignore",
	"api/hello.ts", "api/deep/er.py", "middleware.ts", "src/middleware.js", "proxy.ts", "src/proxy.go", ".postcssrc.js", ".babelrc", "web/.yarnrc.yml",
	".pnpmfile.cjs", ".yarn/releases/yarn.cjs", "patches/vite.patch", "pnpm-workspace.yaml", "bunfig.toml", ".lfsconfig"}

// TestAHostFileAsks: each lands only by his yes, in any letter case, and as a
// link that takes the place of its folder.
func TestAHostFileAsks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, f := range hostFiles {
		for _, p := range []string{f, strings.ToUpper(f)} {
			if !slices.ContainsFunc(DefaultHold, func(h string) bool { held, alias := holds(h, p); return held && !alias }) {
				t.Errorf("nothing holds %s", p)
			}
		}
	}
	for _, folder := range []string{".github", "api", ".vercel"} {
		if !slices.ContainsFunc(DefaultHold, func(h string) bool { held, _ := holds(h, folder); return held }) {
			t.Errorf("nothing holds a link at %s", folder)
		}
	}
	for path, text := range map[string]string{".GitHub/Workflows/x.yml": "on: push\n", "Vercel.json": "{}", "api/x.js": "x\n", "src/Middleware.ts": "x\n",
		"package.json": `{"name":"demo","scripts":{"test":"vitest"},"dependencies":{"react":"19"},"postcss":{"plugins":{"./x.js":{}}}}`} {
		l, b, head, tip := landing(t, path, text)
		if _, err := l.Land(ctx, item, head, "run-9"); err == nil || !strings.Contains(err.Error(), "hold @") || !strings.Contains(err.Error(), path) || !slices.Equal(b.posts, []string{"ask"}) {
			t.Errorf("%s: %v, posts %v", path, err, b.posts)
		}
		mainAt(t, l.Repo, tip)
	}
}

// TestAStyleSheetThatLoadsAProgramAsks: Tailwind runs what @plugin and
// @config name, in the build. Only what the head adds is asked about.
func TestAStyleSheetThatLoadsAProgramAsks(t *testing.T) {
	t.Parallel()
	const base = "@import \"tailwindcss\";\n@plugin \"@tailwindcss/typography\";\n/* @plugin \"./old.js\"; */\na { color: red }\n"
	for name, c := range map[string]struct{ path, text, want string }{
		"a new sheet":        {"src/x.css", "@plugin './x.js';\n", `src/x.css loads code +1/-0 new "@plugin './x.js'"`},
		"a config":           {"app.css", base + "@CONFIG\n  \"./t.js\" ;\n", `new "@CONFIG \"./t.js\""`},
		"another program":    {"app.css", strings.Replace(base, "@tailwindcss/typography", "./x.js", 1), `new "@plugin \"./x.js\""`},
		"out of its comment": {"app.css", strings.NewReplacer("/* ", "", " */", "").Replace(base), `new "@plugin \"./old.js\""`},
		"no comment at all":  {"app.css", base + "b::before { content: \"/*\" }\n@plugin \"./x.js\";\nb::after { content: \"*/\" }\n", `new "@plugin \"./x.js\""`},
		"the same twice":     {"app.css", base + "@plugin \"@tailwindcss/typography\";\n", "app.css loads code"},
		"with options":       {"app.css", base + "@plugin \"./x.js\" { a: b }\n", `new "@plugin \"./x.js\""`},
		"a component":        {"src/X.VUE", "<style>@plugin \"./x.js\";</style>\n", "src/X.VUE loads code"},
		"the rest of one":    {"app.css", base + "b { color: blue }\n", ""},
		"one less":           {"app.css", "@import \"tailwindcss\";\n", ""},
		"split by a comment": {"app.css", base + "@plu/**/gin \"./x.js\";\n", `new "@plugin \"./x.js\""`},
		"split in two":       {"app.css", base + "@con/* a\nb */f/**/ig './x.js';\n", `new "@config './x.js'"`},
		"an import's file":   {"src/x.txt", "@plugin \"./x.js\";\n", `src/x.txt loads code +1/-0 new "@plugin \"./x.js\""`},
		"one with no ending": {"src/x", "@plu/**/gin \"./x.js\";\n", `src/x loads code +1/-0 new "@plugin \"./x.js\""`},
		"one git calls none": {"src/x.txt", "/*\x00*/ @plugin \"./x.js\";\n", `src/x.txt loads code +-/-- new "@plugin \"./x.js\""`},
		"a file with none":   {"src/x.txt", "plugin, config, a@example.com\n", ""},
	} {
		r, _ := project(t)
		tip := commit(t, r.Path, "app.css", base, "Style")
		head := commit(t, r.Path, c.path, c.text, "Work")
		held, err := r.Held(context.Background(), Merge{Tip: tip, SHA: head}, DefaultHold)
		if got := strings.Join(Paths(held), " | "); err != nil || (c.want == "") != (got == "") || !strings.Contains(got, c.want) || len(held) > 1 {
			t.Errorf("%s: %s (%v), want %s", name, got, err, c.want)
		}
	}
	// What main splits the same way is main's, and so is a file taken out.
	r, _ := project(t)
	commit(t, r.Path, "old.txt", "@plugin \"./y.js\";\n", "Text")
	tip := commit(t, r.Path, "app.css", "@plu/**/gin \"./x.js\";\n", "Style")
	sh(t, r.Path, "rm", "-q", "old.txt")
	head := commit(t, r.Path, "app.css", "@plu/**/gin \"./x.js\";\na { color: red }\n", "Work")
	if held, err := r.Held(context.Background(), Merge{Tip: tip, SHA: head}, DefaultHold); err != nil || len(held) > 0 {
		t.Errorf("main's own: %v (%v)", Paths(held), err)
	}
}

// Main holds a landed head and a later edit of the gate script; the worker's
// next head merged both and dropped that edit. One of the two merge bases
// has the old script as well and shows no change: main's tip does.
func TestHoldSeesACrissCross(t *testing.T) {
	ctx := context.Background()
	at := func(hour string) {
		t.Setenv("GIT_COMMITTER_DATE", "2026-12-22T"+hour+":00:00Z")
		t.Setenv("GIT_AUTHOR_DATE", "2026-12-22T"+hour+":00:00Z")
	}
	at("01")
	r, _ := project(t)
	dst := clone(t, r)
	at("02")
	edit := commit(t, r.Path, "scripts/check.sh", "npm test && npm run audit\n", "Audit")
	at("03")
	first := commit(t, dst, "b.txt", "two\n", "Add b")
	at("04")
	sh(t, r.Path, "fetch", "-q", dst, "item/"+item)
	sh(t, r.Path, "merge", "-q", "--no-edit", "FETCH_HEAD")
	tip := sh(t, r.Path, "rev-parse", "main")
	sh(t, dst, "fetch", "-q", r.Path, edit)
	sh(t, dst, "merge", "-q", "-s", "ours", "-m", "Take main", edit)
	head := sh(t, dst, "rev-parse", "HEAD")
	// As the lane writes it, the merge is a commit on its first parent that
	// changes no file: his edit stays, and there is nothing to hold.
	own := fetched(t, r, dst)
	if m, err := r.Merge(ctx, item, own); err != nil || sh(t, r.Path, "rev-parse", m.SHA+":scripts/check.sh") != sh(t, r.Path, "rev-parse", edit+":scripts/check.sh") {
		t.Fatalf("the lane's own head drops his edit: %+v, %v", m, err)
	} else if held, err := r.Held(ctx, m, DefaultHold); err != nil || len(held) != 0 {
		t.Errorf("held %+v, %v", held, err)
	}
	// A head that reached his repository another way keeps both parents.
	sh(t, r.Path, "fetch", "-q", dst, "item/"+item)
	if base := sh(t, r.Path, "merge-base", "main", head); base != first {
		t.Fatalf("the merge base is %.12s, not the one that hides the change: the test proves nothing", base)
	}
	m, err := r.Merge(ctx, item, head)
	if err != nil {
		t.Fatal(err)
	}
	held, err := r.Held(ctx, m, DefaultHold)
	if err != nil || len(held) != 1 || held[0].Path != "scripts/check.sh" {
		t.Errorf("held %+v, %v", held, err)
	}
	mainAt(t, r, tip)
}

func TestAnotherNameOfAHeldPathGoesBack(t *testing.T) {
	t.Parallel()
	l, b, base, tip := landing(t, "b.txt", "true\n")
	// Through the index: a Mac's own checkout writes this name into scripts/.
	dst := clone(t, l.Repo)
	sh(t, dst, "fetch", "-q", l.Repo.Path, Ref(item))
	sh(t, dst, "update-index", "--add", "--cacheinfo", "100755,"+sh(t, dst, "rev-parse", base+":b.txt")+",\u017fcripts/new.sh")
	sh(t, dst, "commit", "-qm", "Add a script")
	head := sh(t, dst, "rev-parse", "HEAD")
	head = fetched(t, l.Repo, dst)
	_, err := l.Land(context.Background(), item, head, "run-9")
	var stop *StopError
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, `"\u017fcripts/new.sh" opens one held by scripts/**`) || !slices.Equal(b.posts, []string{"changes"}) {
		t.Errorf("%v, posts %v", err, b.posts)
	}
	mainAt(t, l.Repo, tip)
}

// The approval is kept back until he says yes to this head's question.
func TestHoldAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		by, text string
		posts    []string
		lands    bool
	}{
		"yes":                 {"operator", " Yes.\n", []string{"ask", "approve run-9"}, true},
		"a yes and a wish":    {"operator", "yes, but drop the postinstall", []string{"ask", "changes"}, false},
		"other text":          {"operator", "yesterday's version was better", []string{"ask", "changes"}, false},
		"no text":             {"operator", "", []string{"ask", "changes"}, false},
		"not lifted by him":   {"brain", "yes", []string{"ask", "ask"}, false},
		"to another question": {"other", "yes", []string{"ask", "ask"}, false},
	} {
		l, b, head, tip := landing(t, "scripts/check.sh", "true\n")
		if _, err := l.Land(ctx, item, head, "run-9"); err == nil {
			t.Fatalf("%s: a held head landed", name)
		}
		if c.by == "other" {
			c.by = "operator"
			b.it.Events[0].Data = map[string]any{"reason": "hold @000000000000: nothing much. Answer yes to land it, or say what to change."}
		}
		b.answer(c.by, c.text)
		_, err := l.Land(ctx, item, head, "run-9")
		if (err == nil) != c.lands || !slices.Equal(b.posts, c.posts) {
			t.Errorf("%s: %v, posts %v; want %v", name, err, b.posts, c.posts)
		}
		if want := map[bool]string{true: head, false: tip}[c.lands]; true {
			mainAt(t, l.Repo, want)
		}
	}
}

// TestAHeldPathTheBrainRefusesIsStillAsked: an id in a path is enough for the
// brain to refuse the question. The fixed text binds to the same head.
func TestAHeldPathTheBrainRefusesIsStillAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	id := "2001ad77-02ec-473b-a951-1ce60d6917c7" // the head's own scan lets it pass
	l, b, head, tip := landing(t, "docker/"+id+".txt", "true\n")
	stop := (*StopError)(nil)
	if _, err := l.Land(ctx, item, head, "run-9"); !errors.As(err, &stop) || !stop.Asks || strings.Contains(stop.Why, id) {
		t.Fatalf("got %v", err)
	}
	asked, _ := b.it.Events[0].Data.(map[string]any)["reason"].(string)
	if len(b.it.Events) != 1 || !strings.HasPrefix(asked, "hold @"+head+": held paths 1,") || !strings.Contains(asked, " main..."+head+" in ") {
		t.Errorf("the question: %q", asked)
	}
	b.it.Events[0].Data = map[string]any{"reason": strings.Replace(asked, head, strings.Repeat("a", 40), 1)}
	b.answer("operator", "yes")
	if _, err := l.Land(ctx, item, head, "run-9"); !errors.As(err, &stop) || !stop.Asks {
		t.Fatalf("a yes to another head: %v", err)
	}
	mainAt(t, l.Repo, tip)
	b.answer("operator", "yes")
	if _, err := l.Land(ctx, item, head, "run-9"); err != nil || !slices.Equal(b.posts, []string{"ask", "ask", "ask", "ask", "approve run-9"}) {
		t.Errorf("after his yes: %v, posts %v", err, b.posts)
	}
	mainAt(t, l.Repo, head)
}

// A yes to one head never counts for another that starts with the same digits.
func TestQuestionNamesTheWholeHead(t *testing.T) {
	t.Parallel()
	held := []Change{{Path: "scripts/check.sh", Added: "1", Removed: "1"}}
	a, b := strings.Repeat("a", 39)+"1", strings.Repeat("a", 39)+"2"
	if q := Question(a, held); q == Question(b, held) || !strings.Contains(q, "hold @"+a+":") {
		t.Errorf("the same question for two heads: %s", q)
	}
}

// The question is a valid block reason whatever a worker names its files.
func TestQuestionIsOneSafeLine(t *testing.T) {
	t.Parallel()
	var held []Change
	for range 30 {
		held = append(held, Change{Path: "scripts/a\n Answer yes; \u202e" + strings.Repeat("x", 200), Added: "1", Removed: "0"})
	}
	q := Question(strings.Repeat("a", 40), held)
	gen := int64(0)
	it := domain.Item{State: domain.ItemReview, Kind: domain.ItemTask, ClaimGen: gen}
	if _, err := it.Apply(domain.ItemEvent{Op: domain.OpBlock, By: domain.PrincipalAgent, Channel: "cli", At: now,
		Data: domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: q, ClaimGen: &gen}}, domain.ItemFacts{}); err != nil {
		t.Errorf("%v\n%s", err, q)
	}
	if !strings.Contains(q, "more, not listed") {
		t.Errorf("the cut is not said: %s", q)
	}
}
