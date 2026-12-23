package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// checkoutCopy commits this tree's sources to main of a throwaway repo.
func checkoutCopy(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, p := range []string{"go.mod", "go.sum", "cmd", "internal", "migrations", "deploy"} {
		run("cp", "-R", filepath.Join(root, p), ".")
	}
	embeds, _ := filepath.Glob(filepath.Join(root, "web", "*.go"))
	run("mkdir", "web")
	run("cp", append(embeds, "web/")...)
	run("git", "init", "-qb", "main")
	run("git", "add", "-A")
	run("git", "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x")
	return dir, run("git", "rev-parse", "HEAD")
}

// installHome is a scratch user home that keeps the Go caches.
func installHome(t *testing.T) (user, home string) {
	t.Helper()
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		out, err := exec.Command("go", "env", k).Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(k, strings.TrimSpace(string(out)))
	}
	user, home = t.TempDir(), t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("ULTRON_HOME", home)
	return user, home
}

// The real binary, built from a repository, passes the real checks and is
// what ~/.local/bin/ultron runs; the daemon is restarted once.
func TestInstallCommand(t *testing.T) {
	repo, sha := checkoutCopy(t)
	user, home := installHome(t)
	var calls []string
	launchctl := func(args ...string) error {
		if calls = append(calls, strings.Join(args, " ")); len(calls) == 1 { // no agent yet
			return exec.Command("/bin/sh", "-c", "exit 113").Run()
		}
		return nil
	}
	var out strings.Builder
	err := installCmd(t.Context(), []string{"--from", repo}, launchctl, 0, &out)
	if err == nil || !strings.Contains(err.Error(), "install needs the operator token") {
		t.Fatalf("without a token: %v", err)
	}
	l := install.DefaultLayout(user, "ultron")
	if _, err := os.Lstat(l.Root); err == nil {
		t.Fatal("a refused install wrote the versions folder")
	}
	writeTokens(t, home)
	if err := installCmd(t.Context(), []string{"--from", repo}, launchctl, 0, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got, err := exec.Command(filepath.Join(user, ".local", "bin", "ultron"), "version").Output()
	if err != nil || !strings.HasPrefix(string(got), sha+" dirty=false built=2") {
		t.Fatalf("version %q, %v", got, err)
	}
	if want := "kickstart -k gui/" + strconv.Itoa(os.Getuid()) + "/dev.ultron.agent"; len(calls) != 1 || calls[0] != want {
		t.Fatalf("launchctl calls %q, want %q once", calls, want)
	}
	if strings.Contains(out.String(), "nothing to restart") {
		t.Errorf("a first install speaks of a restart:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "ok hook, 12 kinds") {
		t.Fatalf("the hook contract was not checked:\n%s", out.String())
	}
	// The timed runs compare with the installed binary; two of them prove no
	// speed, so either verdict will do.
	fast := strings.Repeat("f", 40)
	if err := errors.Join(os.MkdirAll(filepath.Dir(l.Binary(fast)), 0o755), os.WriteFile(l.Binary(fast), []byte("#!/bin/sh\n"), 0o755),
		os.WriteFile(filepath.Join(filepath.Dir(l.Binary(fast)), "build.json"), []byte(`{"id":"`+fast+`","hook_p95_ns":1}`), 0o644)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = installCmd(t.Context(), []string{"--from", repo}, func(...string) error { return nil }, 2, &out)
	if said := fmt.Sprint(err, out.String()); !strings.Contains(said, ", current binary ") || !strings.Contains(said, ", fastest one kept ") {
		t.Fatalf("the hook was not compared with the installed binary and the fastest one: %s", said)
	}
	// Another layout is not the daemon's: it is never restarted.
	other := t.TempDir()
	if err := installCmd(t.Context(), []string{"--from", repo, "--root", filepath.Join(other, "s"), "--bin", filepath.Join(other, "u")}, launchctl, 0, &out); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("a scratch layout restarted the daemon: %q", calls)
	}
}

// Rollback through the command: no brain listens, no token exists, the
// current binary does not start, and the previous one is run by its path.
func TestRollbackCommandByFullPath(t *testing.T) {
	user, _ := installHome(t)
	bin := buildUltron(t)
	l := install.DefaultLayout(user, "ultron")
	old, bad := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, id := range []string{old, bad} {
		if err := os.MkdirAll(filepath.Dir(l.Binary(id)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Rename(bin, l.Binary(old)), os.WriteFile(l.Binary(bad), []byte("garbage"), 0o755),
		os.Symlink("versions/"+bad, filepath.Join(l.Root, "current")), os.Symlink("versions/"+old, filepath.Join(l.Root, "previous")),
		os.MkdirAll(filepath.Dir(l.Bin), 0o755), os.Symlink(filepath.Join(l.Root, "current", "ultron"), l.Bin)); err != nil {
		t.Fatal(err)
	}
	if exec.Command(l.Bin, "version").Run() == nil {
		t.Fatal("the current binary is not broken")
	}
	// --root and --bin name the same layout and keep launchctl out of it.
	out, err := exec.Command(filepath.Join(l.Root, "previous", "ultron"), "rollback", "--root", l.Root, "--bin", l.Bin).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "current is "+old+" again") {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := exec.Command(l.Bin, "version").Run(); err != nil {
		t.Fatalf("after the rollback: %v", err)
	}
	// The default layout restarts the daemon.
	if err := os.WriteFile(l.Binary(bad), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls int
	if err := rollbackCmd(nil, func(...string) error { calls++; return errors.New("no launchd") }, io.Discard); err == nil || !strings.Contains(err.Error(), "still runs "+old) || calls != 1 {
		t.Fatalf("restart failure: %v, %d calls", err, calls)
	}
	// A job he booted out stays out, and the rollback is whole without it.
	if err := errors.Join(os.Remove(l.Binary(bad)), os.Remove(filepath.Join(l.Root, "current")), os.Remove(filepath.Join(l.Root, "previous"))); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(l.Binary(bad), []byte("#!/bin/sh\n"), 0o755), os.Symlink("versions/"+bad, filepath.Join(l.Root, "current")),
		os.Symlink("versions/"+old, filepath.Join(l.Root, "previous"))); err != nil {
		t.Fatal(err)
	}
	j := newJobs(t)
	var said strings.Builder
	if err := rollbackCmd(nil, func(args ...string) error {
		j.calls = append(j.calls, args[0])
		return exitCode(113)
	}, &said); err != nil || !slices.Equal(j.calls, []string{"kickstart"}) || !strings.Contains(said.String(), "is not loaded, nothing to restart") {
		t.Fatalf("a job booted out: %v, launchctl %q\n%s", err, j.calls, said.String())
	}
	if to, _ := l.Current(); to != old {
		t.Fatalf("current is %s", to)
	}
}

func TestRestartAgentNotLoaded(t *testing.T) {
	exit := func(code string) func(...string) error {
		return func(...string) error { return exec.Command("/bin/sh", "-c", "exit "+code).Run() }
	}
	var out strings.Builder
	if err := restartAgent(exit("113"), t.TempDir(), false, &out); err != nil || !strings.Contains(out.String(), "not loaded") {
		t.Fatalf("not loaded: %v %q", err, out.String())
	}
	var ee *exec.ExitError
	if err := restartAgent(exit("5"), t.TempDir(), true, &out); !errors.As(err, &ee) {
		t.Fatalf("a failed kickstart: %v", err)
	}
}

// The brain verb asks for the operator token, prints without --yes, and
// reaches docker only through the variable.
func TestInstallBrainCommand(t *testing.T) {
	_, home := installHome(t)
	var calls []string
	real := docker
	t.Cleanup(func() { docker = real })
	docker = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", errors.New("no docker here")
	}
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-qb", "main").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x", "--allow-empty").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := func(args ...string) error {
		return installCmd(t.Context(), append(args, "--from", repo), nil, 0, io.Discard)
	}
	if err := run("--brain", "--yes"); err == nil || !strings.Contains(err.Error(), "operator token") || len(calls) != 0 {
		t.Fatalf("without a token: %v, docker %q", err, calls)
	}
	writeTokens(t, home)
	if err := run("--allow-migration", "0001_a.sql"); err == nil || !strings.Contains(err.Error(), "goes with --brain") {
		t.Fatalf("--allow-migration alone: %v", err)
	}
	if err := run("--brain"); err == nil || !strings.Contains(err.Error(), "read who owns the containers") || len(calls) != 1 {
		t.Fatalf("%v, docker %q", err, calls)
	}
}

func TestVersionsCommand(t *testing.T) {
	user, _ := installHome(t)
	real := docker
	t.Cleanup(func() { docker = real })
	docker = func(context.Context, ...string) (string, error) { return "", errors.New("docker is down") }
	l := install.DefaultLayout(user, "ultron")
	hand := l.Bin + ".pre-x"
	sha := strings.Repeat("a", 40)
	if err := errors.Join(os.MkdirAll(filepath.Dir(l.Binary(sha)), 0o755), os.MkdirAll(filepath.Dir(l.Bin), 0o755),
		os.WriteFile(hand, nil, 0o755), os.Symlink("versions/"+sha, filepath.Join(l.Root, "previous"))); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := versionsCmd(t.Context(), nil, &out)
	if err == nil || !strings.Contains(err.Error(), "docker is down") || !strings.Contains(out.String(), sha) ||
		!strings.Contains(out.String(), "previous") || !strings.Contains(out.String(), hand+"  by hand") {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := versionsCmd(t.Context(), []string{"--prune-legacy"}, &out); err == nil || !strings.Contains(err.Error(), "operator token") {
		t.Fatalf("without a token: %v", err)
	}
	if _, err := os.Stat(hand); err != nil {
		t.Fatal("a refused prune removed the copy")
	}
}

func TestBrainVersion(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","version":"abc"}`)
	}))
	defer srv.Close()
	if v, err := brainVersion(t.Context(), srv.URL); err != nil || v != "abc" || n != 2 {
		t.Fatalf("%q %v after %d requests: one 503 is not a sick brain", v, err, n)
	}
}

func TestBuildID(t *testing.T) {
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "true"}}}
	for _, c := range []struct{ got, want string }{
		{buildFrom("s1", "false", "t1", info).String(), "s1 dirty=false built=t1"},
		{buildFrom("dev", "", "", info).String(), "abc dirty=true built=unknown"},
		{buildFrom("dev", "", "", nil).String(), "dev dirty=unknown built=unknown"},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
	}
}

// Every doctor run shows the note; the scratch home has none otherwise.
func TestDoctorShowsACutBrainInstall(t *testing.T) {
	user, home := installHome(t)
	if err := writeFixtureConfig(home); err != nil {
		t.Fatal(err)
	}
	real := brainHealthz
	t.Cleanup(func() { brainHealthz = real })
	brainHealthz = "http://127.0.0.1:1/healthz"
	root := install.DefaultLayout(user, "ultron").Root
	if err := errors.Join(os.MkdirAll(root, 0o755), os.WriteFile(filepath.Join(root, "brain-install.json"),
		[]byte(`{"sha":"abc","back":"old","repair":[["tag","x","y"]]}`), 0o600)); err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	t.Cleanup(func() { os.Stderr = stderr })
	f, err := os.Create(filepath.Join(t.TempDir(), "err"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Stderr = f
	err = doctor([]string{"--config"})
	os.Stderr = stderr
	b, _ := os.ReadFile(f.Name())
	if err != nil || !strings.Contains(string(b), "the brain install of abc was cut") || !strings.Contains(string(b), "docker tag x y && ") || !strings.Contains(string(b), " brain up\n") {
		t.Fatalf("%v\n%s", err, b)
	}
}

// ULT-C3 M4: an allowed migration asks for the newest dump's age.
func TestLastDump(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "backup", "dumps")
	conf := `{"version":1,"roots":["/Users/alice"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
		"backup":{"repository":"/r","keychain_service":"trial-backup","sets":[{"name":"notes","paths":["/Users/alice/notes"]}]}}`
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(config.ConfigPath(home), []byte(conf), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := lastDump(home); err == nil || !strings.Contains(err.Error(), "no dump in ") {
		t.Fatalf("an empty folder: %v", err)
	}
	for _, day := range []string{"20", "22", "21"} {
		p := filepath.Join(dir, "ultron-202612"+day+"T010203Z.dump")
		m := `{"dump":"x","taken_at":"2026-12-` + day + `T01:02:03Z","counts":{"public.a":1}}`
		if err := errors.Join(os.WriteFile(p, nil, 0o600), os.WriteFile(backup.ManifestPath(p), []byte(m), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if at, err := lastDump(home); err != nil || at.Day() != 22 {
		t.Fatalf("%v, %v", at, err)
	}
}

// `versions` shows the mark a watch left, `rollback` says how to go anyway.
func TestRollbackCommandToARedVersion(t *testing.T) {
	user, _ := installHome(t)
	real := docker
	t.Cleanup(func() { docker = real })
	docker = func(context.Context, ...string) (string, error) { return "", errors.New("docker is down") }
	l := install.DefaultLayout(user, "ultron")
	cur, red := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, id := range []string{cur, red} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(l.Binary(id)), 0o755), os.WriteFile(l.Binary(id), []byte("#!/bin/sh\n"), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.WriteFile(filepath.Join(filepath.Dir(l.Binary(red)), "build.json"), []byte(`{"id":"`+red+`","red":"too slow"}`), 0o644),
		os.Symlink("versions/"+cur, filepath.Join(l.Root, "current")), os.Symlink("versions/"+red, filepath.Join(l.Root, "previous"))); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := versionsCmd(t.Context(), nil, &out); err == nil || !strings.Contains(out.String(), "previous  red") {
		t.Fatalf("%v\n%s", err, out.String())
	}
	ok := func(...string) error { return nil }
	if err := rollbackCmd(nil, ok, io.Discard); err == nil || !strings.Contains(err.Error(), "too slow") || !strings.Contains(err.Error(), "--to-red") {
		t.Fatalf("a silent rollback onto a red version: %v", err)
	}
	if err := rollbackCmd([]string{"--to-red"}, ok, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, err := l.Current(); err != nil || got != red {
		t.Fatalf("current %s, %v", got, err)
	}
}

// A second home with the first one's names does not reach its command, its
// agent, its copies or its images; one that cannot be read installs nothing.
func TestInstallOfASecondHome(t *testing.T) {
	user, home := installHome(t)
	writeTokens(t, home)
	l := install.DefaultLayout(user, "ultron")
	hand := l.Bin + ".pre-x"
	if err := errors.Join(os.MkdirAll(filepath.Dir(l.Bin), 0o755), os.WriteFile(hand, nil, 0o755), l.Claim(home)); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(user, "second")
	brainBlock(t, second, `{}`)
	writeTokens(t, second)
	t.Setenv("ULTRON_HOME", second)
	real := docker
	t.Cleanup(func() { docker = real })
	docker = func(_ context.Context, args ...string) (string, error) {
		t.Errorf("docker %q", args)
		return "", errors.New("no docker here")
	}
	launchctl := func(args ...string) error { t.Errorf("launchctl %q", args); return nil }
	want := "belongs to the Ultron home " + home
	for _, args := range [][]string{{"--from", "/nowhere"}, {"--from", "/nowhere", "--brain"}} {
		if err := installCmd(t.Context(), args, launchctl, 0, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
	for _, args := range [][]string{{"--prune-legacy"}, {"--prune-legacy", "--root", t.TempDir(), "--bin", filepath.Join(t.TempDir(), "x")}} {
		if err := versionsCmd(t.Context(), args, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := os.Stat(hand); err != nil {
		t.Error("the first home's copy is gone")
	}
	for _, h := range []string{second, home} {
		brainBlock(t, h, `{"prot": 7830}`)
		t.Setenv("ULTRON_HOME", h)
		if err := installCmd(t.Context(), []string{"--from", "/nowhere"}, launchctl, 0, io.Discard); err == nil || !strings.Contains(err.Error(), "prot") {
			t.Errorf("a typo in the block of %s: %v", h, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(user, ".local", "share", "ultron-unreadable")); err == nil {
		t.Error("a home that cannot be read has a versions folder")
	}
}
