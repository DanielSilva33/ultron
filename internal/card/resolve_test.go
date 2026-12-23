package card

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge"
)

// stubGit points gitBin at a script and returns the file it appends its
// arguments to.
func stubGit(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "git")
	script := "#!/bin/sh\necho \"$@\" >> '" + log + "'\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := gitBin
	gitBin = bin
	t.Cleanup(func() { gitBin = old })
	return log
}

func runIn(host, slug string, runCwd, cwd *string) api.RunDetail {
	return api.RunDetail{Run: api.AgentRun{ID: "s-1", SessionID: "s-1", Kind: "main", HostID: host, ProjectSlug: slug}, RunCwd: runCwd, Cwd: cwd}
}

func subIn(host, slug string, runCwd, cwd *string) api.RunDetail {
	d := runIn(host, slug, runCwd, cwd)
	d.Run.ID, d.Run.Kind = "agent-1", "subagent"
	return d
}

// A cwd is refused before git runs when it climbs out, when its real path
// leaves the roots or the run's project (an operator --cwd too), or when
// the run is another host's; the accepted case does reach git, so an
// absent call log means "not run".
func TestResolveDirRefusesBeforeGit(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, edge.FixtureProject)
	outside := t.TempDir()
	for _, d := range []string{filepath.Join(proj, "wt"), filepath.Join(root, "x")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(proj, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "x"), filepath.Join(proj, "sibling")); err != nil {
		t.Fatal(err)
	}
	cut := strings.Repeat("y", 150) + "/" + strings.Repeat("y", 147)
	if err := os.MkdirAll(filepath.Join(proj, cut), 0o755); err != nil {
		t.Fatal(err)
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	cases := []struct {
		name    string
		d       api.RunDetail
		cwd     string
		refusal string
	}{
		{"dotdot", runIn("mac-1", "demo-app", sp("../x"), nil), "", "cwd unknown"},
		{"absolute", runIn("mac-1", "demo-app", sp(outside), nil), "", "cwd unknown"},
		{"cut", runIn("mac-1", "demo-app", sp(cut), nil), "", "cwd unknown"},
		{"quarantined", runIn("mac-1", "demo-app", nil, sp("[quarantined]")), "", "cwd unknown"},
		{"unclean", runIn("mac-1", "demo-app", sp("wt/../wt"), nil), "", "not a clean relative path"},
		{"symlink out of the roots", runIn("mac-1", "demo-app", nil, sp("escape")), "", "outside the configured roots"},
		{"symlink into a sibling project", runIn("mac-1", "demo-app", sp("sibling"), nil), "", "in project x, not the run's project demo-app"},
		{"operator cwd outside the roots", runIn("mac-1", "demo-app", nil, nil), outside, "outside the configured roots"},
		{"operator cwd in another project", runIn("mac-1", "demo-app", nil, nil), filepath.Join(root, "x"), "in project x, not the run's project demo-app"},
		{"foreign host", runIn("mac-2", "demo-app", sp("wt"), nil), "", "run is on host mac-2"},
		{"foreign host, operator cwd", runIn("mac-2", "demo-app", nil, nil), outside, "run is on host mac-2"},
		{"operator cwd not clean", runIn("mac-1", "demo-app", nil, nil), outside + "/../x", "not a clean absolute path"},
		{"no project folder", runIn("mac-1", "other-app", sp("wt"), nil), "", "has no folder"},
		{"unknown", runIn("mac-1", "demo-app", nil, sp("")), "", "cwd unknown"},
	}
	for _, c := range cases {
		log := stubGit(t, "exit 1")
		dir, refusal := resolveDir(context.Background(), c.d, Options{Cwd: c.cwd, Local: local})
		if dir != "" || !strings.Contains(refusal, c.refusal) {
			t.Errorf("%s: dir %q refusal %q, want %q", c.name, dir, refusal, c.refusal)
		}
		if _, err := os.Stat(log); !os.IsNotExist(err) {
			t.Errorf("%s: git ran", c.name)
		}
	}
	// Accepted: the run's cwd beats its latest write's folder, which beats
	// the session's cwd; a candidate outside the project folder, quarantined
	// or cut places nothing and the next one is tried; an operator cwd in the
	// project is allowed. Each reaches git's top lookup, which answers the
	// real path.
	withWrite := func(d api.RunDetail, target string) api.RunDetail { d.WriteTarget = &target; return d }
	realWt, _ := filepath.EvalSymlinks(filepath.Join(proj, "wt"))
	for i, c := range []struct {
		d        api.RunDetail
		cwd, arg string
	}{
		{withWrite(runIn("mac-1", "demo-app", sp("wt"), sp("escape")), "escape/x.go"), "", realWt},
		{withWrite(runIn("mac-1", "demo-app", nil, sp("escape")), "wt/x.go"), "", realWt},
		{withWrite(runIn("mac-1", "demo-app", nil, sp("wt")), "[quarantined]"), "", realWt},
		{withWrite(runIn("mac-1", "demo-app", nil, sp("wt")), "~/x.go"), "", realWt},
		{withWrite(runIn("mac-1", "demo-app", nil, sp("wt")), "escape/"+strings.Repeat("x", 293)), "", realWt},
		{withWrite(runIn("mac-1", "demo-app", sp("[quarantined]"), sp("escape")), "[quarantined]"), "", ""},
		{withWrite(runIn("mac-1", "demo-app", sp("[quarantined]"), sp("escape")), "wt/x.go"), "", realWt},
		{runIn("mac-1", "demo-app", sp("[quarantined]"), sp("wt")), "", realWt},
		{runIn("mac-1", "demo-app", sp("../x"), sp("wt")), "", realWt},
		{runIn("mac-1", "demo-app", sp("~/x"), sp("wt")), "", realWt},
		{runIn("mac-1", "demo-app", sp(cut), sp("wt")), "", realWt},
		{runIn("mac-1", "demo-app", nil, nil), filepath.Join(proj, "wt"), realWt},
	} {
		if c.arg == "" {
			// escape is the only candidate left: refused, the anchor that the
			// fallbacks above are what placed wt.
			if _, refusal := resolveDir(context.Background(), c.d, Options{Local: local}); !strings.Contains(refusal, "outside the configured roots") {
				t.Errorf("case %d: refusal %q", i, refusal)
			}
			continue
		}
		log := stubGit(t, `case "$*" in *git-common-dir*) pwd -P; pwd -P; pwd -P;; *show-toplevel*) pwd -P;; *) echo true;; esac`)
		dir, refusal := resolveDir(context.Background(), c.d, Options{Cwd: c.cwd, Local: local})
		if dir != c.arg || refusal != "" {
			t.Errorf("case %d: dir %q refusal %q, want %q", i, dir, refusal, c.arg)
		}
		if b, err := os.ReadFile(log); err != nil || !strings.Contains(string(b), "core.hooksPath=/dev/null") {
			t.Errorf("git calls %q %v", b, err)
		}
	}
}

// A subagent whose only write is outside the project is not placed by its
// session's cwd (the main agent's, wherever that went); the same run as the
// session's main agent is.
func TestResolveDirSubagentSkipsSessionCwd(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, edge.FixtureProject)
	if err := os.MkdirAll(filepath.Join(proj, "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	outside := "~/notes/x.md"
	sub := subIn("mac-1", "demo-app", nil, sp("wt"))
	sub.WriteTarget = &outside
	log := stubGit(t, "exit 1")
	if dir, refusal := resolveDir(context.Background(), sub, Options{Local: local}); dir != "" || refusal != "cwd unknown (pass --cwd)" {
		t.Errorf("subagent: dir %q refusal %q", dir, refusal)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("subagent: git ran")
	}
	main := runIn("mac-1", "demo-app", nil, sp("wt"))
	main.WriteTarget = &outside
	stubGit(t, `case "$*" in *git-common-dir*) pwd -P; pwd -P; pwd -P;; *show-toplevel*) pwd -P;; *) echo true;; esac`)
	realWt, _ := filepath.EvalSymlinks(filepath.Join(proj, "wt"))
	if dir, refusal := resolveDir(context.Background(), main, Options{Local: local}); dir != realWt || refusal != "" {
		t.Errorf("main: dir %q refusal %q, want %q", dir, refusal, realWt)
	}
}

// The folder a run's Bash command cd'd into places it after its write's
// folder and before its session's cwd: each case's losing candidate is
// "escape", refused on its own (the anchor).
func TestResolveDirBashCwd(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, edge.FixtureProject)
	if err := os.MkdirAll(filepath.Join(proj, "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(proj, "escape")); err != nil {
		t.Fatal(err)
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	with := func(d api.RunDetail, write, bash *string) api.RunDetail {
		d.WriteTarget, d.BashCwd = write, bash
		return d
	}
	realWt, _ := filepath.EvalSymlinks(filepath.Join(proj, "wt"))
	for name, c := range map[string]struct {
		d    api.RunDetail
		want string
	}{
		"subagent, bash only":     {with(subIn("mac-1", "demo-app", nil, sp("escape")), nil, sp("wt")), realWt},
		"write beats bash":        {with(subIn("mac-1", "demo-app", nil, nil), sp("wt/x.go"), sp("escape")), realWt},
		"bash beats session":      {with(runIn("mac-1", "demo-app", nil, sp("escape")), nil, sp("wt")), realWt},
		"run cwd beats bash":      {with(subIn("mac-1", "demo-app", sp("wt"), nil), nil, sp("escape")), realWt},
		"quarantined bash":        {with(runIn("mac-1", "demo-app", nil, sp("wt")), nil, sp("[quarantined]")), realWt},
		"anchor: escape refused":  {with(subIn("mac-1", "demo-app", nil, nil), nil, sp("escape")), ""},
		"anchor: subagent, no cd": {with(subIn("mac-1", "demo-app", nil, sp("wt")), nil, nil), ""},
	} {
		stubGit(t, `case "$*" in *git-common-dir*) pwd -P; pwd -P; pwd -P;; *show-toplevel*) pwd -P;; *) echo true;; esac`)
		dir, refusal := resolveDir(context.Background(), c.d, Options{Local: local})
		if dir != c.want || (c.want != "" && refusal != "") || (c.want == "" && refusal == "") {
			t.Errorf("%s: dir %q refusal %q, want %q", name, dir, refusal, c.want)
		}
	}
}

// gitSpy runs the real git through a script that logs each call.
func gitSpy(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return stubGit(t, "exec '"+real+"' \"$@\"")
}

// A cwd never reaches a repository the run's project does not hold: one
// above the roots (a dotfiles repo at home) is out of discovery's reach; one
// whose core.worktree points out of the project folder, a symlink (or an
// operator --cwd) into a sibling project, and a .git file naming a
// repository outside the roots are refused. No snapshot runs `add`.
func TestResolveDirConfinesTheRepo(t *testing.T) {
	hermetic(t)
	outer := t.TempDir()
	run(t, outer, "init", "-q", "-b", "main")
	root := filepath.Join(outer, "root")
	proj := filepath.Join(root, edge.FixtureProject)
	sibling := filepath.Join(root, "other-app")
	for _, d := range []string{filepath.Join(proj, "plain"), filepath.Join(proj, "moved"), filepath.Join(proj, "linked"), sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, outer, "secret.txt", "home file\n")
	run(t, filepath.Join(proj, "moved"), "init", "-q", "-b", "main")
	run(t, filepath.Join(proj, "moved"), "config", "core.worktree", outer)
	run(t, sibling, "init", "-q", "-b", "main")
	write(t, sibling, "b.go", "package b\n")
	if err := os.Symlink(sibling, filepath.Join(proj, "link")); err != nil {
		t.Fatal(err)
	}
	away := t.TempDir()
	run(t, away, "init", "-q", "-b", "main")
	write(t, filepath.Join(proj, "linked"), ".git", "gitdir: "+filepath.Join(away, ".git")+"\n")
	write(t, filepath.Join(proj, "linked"), "c.go", "package c\n")
	// Anchor: plain git takes the .git file to the repository outside.
	want, _ := filepath.EvalSymlinks(filepath.Join(away, ".git"))
	if got, _ := filepath.EvalSymlinks(run(t, filepath.Join(proj, "linked"), "rev-parse", "--path-format=absolute", "--git-common-dir")); got != want {
		t.Fatalf("anchor: linked's common dir %q, want %q", got, want)
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	for _, c := range []struct{ cwd, op, refusal string }{
		{"plain", "", "not a git work tree"},
		{"moved", "", "outside the project folder"},
		{"link", "", "not the run's project demo-app"},
		{"", sibling, "not the run's project demo-app"},
		{"linked", "", "refused git dir"},
	} {
		log := gitSpy(t)
		dir, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp(c.cwd), nil), Options{Cwd: c.op, Local: local})
		if refusal == "" {
			// What Build would do next.
			_, err := Snapshot(context.Background(), dir, "agent-1", local)
			t.Errorf("%s: resolved %q (snapshot err %v)", c.cwd, dir, err)
		} else if !strings.Contains(refusal, c.refusal) {
			t.Errorf("%s: refusal %q, want %q", c.cwd, refusal, c.refusal)
		}
		if b, _ := os.ReadFile(log); strings.Contains(string(b), " add ") {
			t.Errorf("%s: git add ran: %q", c.cwd, b)
		}
	}
	for _, r := range []string{outer, sibling, away} {
		if out := run(t, r, "for-each-ref", "refs/wip"); out != "" {
			t.Errorf("snapshot landed in %s: %s", r, out)
		}
	}
}

// Two folders resolving to one slug (the same name under two roots) leave
// the card unable to tell which one the run used: refused, git never runs.
func TestProjectDirRefusesAmbiguousSlug(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, r := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(r, edge.FixtureProject, "wt"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := stubGit(t, "exit 1")
	local := Local{Host: "mac-1", Roots: []string{a, b}, Policy: edge.FixturePolicy()}
	dir, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp("wt"), nil), Options{Local: local})
	if dir != "" || !strings.Contains(refusal, "project demo-app matches 2 folders under the roots") {
		t.Errorf("dir %q refusal %q", dir, refusal)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("git ran")
	}
	// Anchor: one root alone resolves (its alias listed by ExpandRoots counts once).
	local.Roots = []string{a}
	if p, r := projectDir("demo-app", local); p == "" || r != "" {
		t.Errorf("one root: %q %q", p, r)
	}
}

// A hung git (a stuck fsmonitor or filter whose child holds stdout) ends at
// the context deadline, not when the child exits.
func TestGitStopsAtTheDeadline(t *testing.T) {
	stubGit(t, "sleep 20")
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	g := ReadGit(ctx, dir, localOf(dir))
	if took := time.Since(start); took > 5*time.Second || g.Err != "not a git repository" {
		t.Errorf("took %v, git %+v", took, g)
	}
}

// The target repo's hooks and fsmonitor never run: a snapshot writes an
// index (post-index-change) and a ref (reference-transaction).
func TestSnapshotRunsNoRepoHooks(t *testing.T) {
	dir := ScratchRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	hook := "#!/bin/sh\necho \"$0\" >> '" + marker + "'\n"
	hooks := filepath.Join(dir, ".git", "hooks")
	for _, h := range []string{"post-index-change", "reference-transaction"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fsmon := filepath.Join(t.TempDir(), "fsmonitor")
	if err := os.WriteFile(fsmon, []byte(hook+"exit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "config", "core.fsmonitor", fsmon)
	// Anchor: plain git does run them.
	run(t, dir, "update-ref", "refs/anchor", "HEAD")
	run(t, dir, "status", "--porcelain")
	b, _ := os.ReadFile(marker)
	for _, h := range []string{"reference-transaction", "fsmonitor", "post-index-change"} {
		if !strings.Contains(string(b), h) {
			t.Fatalf("anchor: %s did not run: %q", h, b)
		}
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if g := ReadGit(context.Background(), dir, localOf(dir)); g.Err != "" {
		t.Fatal(g.Err)
	}
	if _, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Errorf("repo hooks ran: %q", b)
	}
}

// Agent-authored text cannot reach the terminal as a control sequence.
func TestRenderStripsControls(t *testing.T) {
	d := detail()
	d.LastMark.Text = "done\x1b]52;c;ZXZpbA==\x07 | next: x"
	d.Run.Agent = "backend-dev\x1b[2J"
	d.Run.ProjectSlug = "demo\u009b31m-app"
	d.Run.ID, d.Run.Status = "agent-1\x1b[1m", "done\u009b2J"
	g := gitState()
	g.Branch = "main\x1b]52;c;eA==\x07"
	g.Commits[0].Subject = "Add A\x1b]52;c;ZXZpbA==\x07\u009b31m\x00"
	out := Render(d, g, WIP{Note: "skipped"}, d.Run.LastSeen)
	for _, bad := range []string{"\x1b", "\x07", "\u009b", "\x00", `\x1b`} {
		if strings.Contains(out, bad) {
			t.Errorf("card holds %q:\n%q", bad, out)
		}
	}
	for _, want := range []string{"Add A\uFFFD]52;c;ZXZpbA==\uFFFD31m\uFFFD\n", "\"done\uFFFD]52;c;ZXZpbA==\uFFFD | next: x\"", "backend-dev\uFFFD[2J",
		"run agent-1\uFFFD[1m · project demo\uFFFD31m-app\n", " done\uFFFD2J ", "(main\uFFFD]52;c;eA==\uFFFD)"} {
		if !strings.Contains(out, want) {
			t.Errorf("card lacks %q:\n%s", want, out)
		}
	}
}

// A .git file naming another work tree's repository under the roots (b's
// own, or a's linked worktree's), or a .git dir whose commondir names b's,
// or a linked worktree's admin dir rewritten so, would land the snapshot
// there: refused. A real linked worktree (absolute or relative
// back-pointer) passes and snapshots into its main repository.
func TestGitDirsMustBelongToTheWorkTree(t *testing.T) {
	hermetic(t)
	root := realTemp(t)
	proj := filepath.Join(root, edge.FixtureProject)
	for _, d := range []string{"main", "b", "a", "a2", "a3/.git"} {
		if err := os.MkdirAll(filepath.Join(proj, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	main, b := filepath.Join(proj, "main"), filepath.Join(proj, "b")
	run(t, b, "init", "-q", "-b", "main")
	run(t, main, "init", "-q", "-b", "main")
	write(t, main, "a.go", "package a\n")
	run(t, main, "add", "-A")
	run(t, main, "commit", "-q", "-m", "Seed")
	run(t, main, "worktree", "add", "-q", filepath.Join(proj, "wt"))
	write(t, filepath.Join(proj, "a"), ".git", "gitdir: "+filepath.Join(b, ".git")+"\n")
	run(t, main, "worktree", "add", "-q", "--relative-paths", filepath.Join(proj, "wt2"))
	write(t, filepath.Join(proj, "a2"), ".git", "gitdir: "+filepath.Join(main, ".git", "worktrees", "wt")+"\n")
	// a3's own .git dir borrows b's through commondir, with a forged
	// back-pointer to itself.
	a3 := filepath.Join(proj, "a3", ".git")
	write(t, a3, "HEAD", "ref: refs/heads/main\n")
	write(t, a3, "commondir", filepath.Join(b, ".git")+"\n")
	write(t, a3, "gitdir", a3+"\n")
	// wt3 is a real linked worktree whose admin dir's commondir is
	// rewritten to b's.
	run(t, main, "worktree", "add", "-q", filepath.Join(proj, "wt3"))
	write(t, filepath.Join(main, ".git", "worktrees", "wt3"), "commondir", filepath.Join(b, ".git")+"\n")
	// Anchor: plain git takes a's .git file and a3's and wt3's commondir to
	// b's repository.
	for _, c := range []string{"a", "a3", "wt3"} {
		if got := run(t, filepath.Join(proj, c), "rev-parse", "--path-format=absolute", "--git-common-dir"); got != filepath.Join(b, ".git") {
			t.Fatalf("anchor: %s's common dir %q", c, got)
		}
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	for _, c := range []string{"a", "a2", "a3", "wt3"} {
		if dir, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp(c), nil), Options{Local: local}); !strings.Contains(refusal, "not this work tree's") {
			t.Errorf("%s: resolved %q, refusal %q", c, dir, refusal)
		}
	}
	// Anchor: wt2's back-pointer is relative.
	if b, err := os.ReadFile(filepath.Join(main, ".git", "worktrees", "wt2", "gitdir")); err != nil || filepath.IsAbs(strings.TrimSpace(string(b))) {
		t.Fatalf("anchor: wt2 gitdir %q %v", b, err)
	}
	for _, wt := range []string{"wt", "wt2"} {
		dir, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp(wt), nil), Options{Local: local})
		if refusal != "" || dir != filepath.Join(proj, wt) {
			t.Fatalf("linked worktree %s: dir %q refusal %q", wt, dir, refusal)
		}
		if _, err := Snapshot(context.Background(), dir, "agent-"+wt, local); err != nil {
			t.Fatal(err)
		}
	}
	if out := run(t, main, "for-each-ref", "--format=%(refname)", "refs/wip"); out != "refs/wip/agent-wt\nrefs/wip/agent-wt2" {
		t.Errorf("main's refs: %q", out)
	}
	if out := run(t, b, "for-each-ref", "refs/wip"); out != "" {
		t.Errorf("snapshot landed in b: %s", out)
	}
}

// A .git directory swapped for a .git file after resolveDir (the race the
// manual names) sends neither the read nor the snapshot to the repository
// it names.
func TestReadGitAndSnapshotRefuseASwappedGitFile(t *testing.T) {
	hermetic(t)
	root := realTemp(t)
	proj := filepath.Join(root, edge.FixtureProject)
	dir, b := filepath.Join(proj, "a"), filepath.Join(proj, "b")
	for _, d := range []string{dir, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		run(t, d, "init", "-q", "-b", "main")
		write(t, d, "a.go", "package a\n")
	}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	if got, refusal := resolveDir(context.Background(), runIn("mac-1", "demo-app", sp("a"), nil), Options{Local: local}); got != dir {
		t.Fatalf("anchor: resolved %q, refusal %q", got, refusal)
	}
	if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(root, "a.git")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".git", "gitdir: "+filepath.Join(b, ".git")+"\n")
	if g := ReadGit(context.Background(), dir, local); !strings.Contains(g.Err, "not this work tree's") {
		t.Errorf("read: %+v", g)
	}
	if _, err := Snapshot(context.Background(), dir, "agent-1", local); err == nil || !strings.Contains(err.Error(), "not this work tree's") {
		t.Errorf("snapshot: %v", err)
	}
	if out := run(t, b, "for-each-ref", "refs/wip"); out != "" {
		t.Errorf("snapshot landed in b: %s", out)
	}
}

// The repo's gpg.program never runs: not to verify a signed commit on log
// (log.showSignature), not to sign the snapshot (commit.gpgSign).
func TestCardRunsNoGPG(t *testing.T) {
	dir := ScratchRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	gpg := filepath.Join(t.TempDir(), "gpg")
	if err := os.WriteFile(gpg, []byte("#!/bin/sh\necho \"$@\" >> '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	obj := "tree " + run(t, dir, "rev-parse", "HEAD^{tree}") + "\nparent " + run(t, dir, "rev-parse", "HEAD") +
		"\nauthor Alice <alice@example.com> 1700000000 +0000\ncommitter Alice <alice@example.com> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n fake\n -----END PGP SIGNATURE-----\n\nSigned\n"
	objFile := filepath.Join(t.TempDir(), "obj")
	if err := os.WriteFile(objFile, []byte(obj), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "update-ref", "refs/heads/item/x", run(t, dir, "hash-object", "-t", "commit", "-w", objFile))
	for _, kv := range [][2]string{{"gpg.program", gpg}, {"commit.gpgSign", "true"}, {"log.showSignature", "true"}} {
		run(t, dir, "config", kv[0], kv[1])
	}
	// Anchor: plain git verifies on log. commit-tree ignores commit.gpgSign
	// (git 2.9+) and signs only on -S, which reaches the stub.
	run(t, dir, "log", "--format=%h %s", "-1")
	if b, _ := os.ReadFile(marker); !strings.Contains(string(b), "--verify") {
		t.Fatalf("anchor: log did not verify: %q", b)
	}
	if out, err := exec.Command("git", "-C", dir, "commit-tree", "-S", "HEAD^{tree}", "-m", "x").CombinedOutput(); err == nil {
		t.Fatalf("anchor: commit-tree signed with a failing gpg: %s", out)
	}
	if b, _ := os.ReadFile(marker); !strings.Contains(string(b), "-bsau") {
		t.Fatalf("anchor: commit-tree did not sign: %q", b)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if g := ReadGit(context.Background(), dir, localOf(dir)); g.Err != "" || len(g.Commits) == 0 || g.Commits[0].Subject != "Signed" {
		t.Fatalf("read: %+v", g)
	}
	if _, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Errorf("gpg.program ran: %q", b)
	}
}

// Every card git call forbids every transport and a partial clone's lazy
// fetch, which would run the repo's core.sshCommand or a remote helper.
func TestCardGitNeverFetches(t *testing.T) {
	dir := ScratchRepo(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	stubGit(t, `echo "lazy=$GIT_NO_LAZY_FETCH allow=${GIT_ALLOW_PROTOCOL-unset}. $*" >> '`+calls+`'
exec '`+real+`' "$@"`)
	if g := ReadGit(context.Background(), dir, localOf(dir)); g.Err != "" || len(g.Commits) != 2 {
		t.Fatalf("read: %+v", g)
	}
	if _, err := Snapshot(context.Background(), dir, "agent-1", localOf(dir)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	ls := strings.Split(strings.TrimSpace(string(b)), "\n")
	// Anchor: the read and the snapshot both went through the stub.
	if !strings.Contains(string(b), " merge-base ") || !strings.Contains(string(b), " update-ref ") {
		t.Fatalf("anchor: calls %q", b)
	}
	for _, l := range ls {
		if !strings.HasPrefix(l, "lazy=1 allow=. ") || !strings.Contains(l, " -c protocol.allow=never ") {
			t.Errorf("call %q", l)
		}
	}
}

// A repo's own protocol.file.allow=always outranks `-c protocol.allow=never`;
// GIT_ALLOW_PROTOCOL outranks every config. GIT_NO_LAZY_FETCH=0 stands in
// for a git older than 2.44, which ignores the variable.
func TestCardGitAllowsNoTransport(t *testing.T) {
	hermetic(t)
	remote := realTemp(t)
	run(t, remote, "init", "-q", "-b", "main")
	write(t, remote, "a.txt", "lazy\n")
	run(t, remote, "add", "-A")
	run(t, remote, "commit", "-q", "-m", "Seed")
	run(t, remote, "config", "uploadpack.allowFilter", "true")
	blob := run(t, remote, "rev-parse", "HEAD:a.txt")
	clone := func() string {
		dir := filepath.Join(realTemp(t), "c")
		run(t, filepath.Dir(dir), "clone", "-q", "--no-checkout", "--filter=blob:none", "file://"+remote, dir)
		run(t, dir, "config", "protocol.file.allow", "always")
		return dir
	}
	// Anchor: the flags alone, with lazy fetch on, still fetch the blob.
	a := clone()
	cmd := exec.Command("git", append(hardened[:len(hardened):len(hardened)], "cat-file", "-p", blob)...)
	cmd.Dir = a
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=0")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "lazy\n" {
		t.Fatalf("anchor: %v %q", err, out)
	}
	b := clone()
	if out, err := git(context.Background(), b, []string{"GIT_NO_LAZY_FETCH=0"}, "cat-file", "-p", blob); err == nil {
		t.Errorf("lazy fetch ran: %q", out)
	}
	if _, err := git(context.Background(), b, nil, "cat-file", "-e", blob); err == nil {
		t.Error("the blob was fetched")
	}
}
