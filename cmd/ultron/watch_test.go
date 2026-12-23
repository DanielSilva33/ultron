package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

func noLaunchctl(...string) error { return errors.New("a scratch layout has no daemon") }

// TestInstallWatchChild is the install TestInstallWatch kills.
func TestInstallWatchChild(t *testing.T) {
	args := os.Getenv("ULTRON_TEST_INSTALL_ARGS")
	if args == "" {
		return
	}
	watchEvery = 100 * time.Millisecond
	ctx, stop := untilStopped()
	defer stop()
	_ = installCmd(ctx, strings.Split(args, "\n"), noLaunchctl, 0, os.Stdout)
}

// The real binary: the previous one runs the watch, and goes back though
// the install that started it is gone.
func TestInstallWatch(t *testing.T) {
	repo, first := checkoutCopy(t)
	_, home := installHome(t)
	writeTokens(t, home)
	if err := writeFixtureConfig(home); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	l := install.Layout{Root: filepath.Join(dir, "s"), Bin: filepath.Join(dir, "u")}
	args := []string{"--from", repo, "--root", l.Root, "--bin", l.Bin}
	commit := func() string {
		t.Helper()
		if out, err := exec.Command("git", "-C", repo, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x", "--allow-empty").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if err := installCmd(t.Context(), append(args, "--watch", "1m"), noLaunchctl, 0, io.Discard); err == nil || !strings.Contains(err.Error(), "is not installed: no previous version") {
		t.Fatalf("a watch nobody can run: %v", err)
	}
	if err := installCmd(t.Context(), args, noLaunchctl, 0, io.Discard); err != nil {
		t.Fatal(err)
	}

	// A session's hook line, dated past the swap to come.
	later := time.Now().Add(time.Hour)
	day := filepath.Join(config.SpoolDir(home), "2026-12-22.jsonl")
	line := `{"ts":"` + later.Format(time.RFC3339Nano) + `","event":"tool_post","hook_us":300}` + "\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(day), 0o700), os.WriteFile(day, []byte(line), 0o600), os.Chtimes(day, later, later)); err != nil {
		t.Fatal(err)
	}

	second := commit()
	var out strings.Builder
	if err := installCmd(t.Context(), append(args, "--watch", "200ms"), noLaunchctl, 0, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "watching "+second+" for 200ms with "+l.Binary(first)) || !strings.Contains(out.String(), "green: "+second) {
		t.Fatalf("not watched by the previous binary:\n%s", out.String())
	}

	third := commit()
	r, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	parent := exec.Command(os.Args[0], "-test.run", "^TestInstallWatchChild$")
	parent.Env = append(os.Environ(), "ULTRON_TEST_INSTALL_ARGS="+strings.Join(append(args, "--watch", "2m"), "\n"))
	parent.Stdout = pw
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	var seen strings.Builder
	waitFor := func(text string) {
		t.Helper()
		for buf := make([]byte, 4096); !strings.Contains(seen.String(), text); {
			n, err := r.Read(buf)
			if err != nil {
				t.Fatalf("%v in\n%s", err, seen.String())
			}
			seen.Write(buf[:n])
		}
	}
	waitFor("checks on " + third)
	if err := syscall.Kill(-parent.Process.Pid, syscall.SIGHUP); err != nil { // the terminal closes before the swap
		t.Fatal(err)
	}
	waitFor("watching " + third)
	_ = parent.Process.Signal(syscall.SIGKILL)
	_ = parent.Wait()
	r.Close()
	if err := syscall.Kill(-parent.Process.Pid, syscall.SIGHUP); err != nil { // the watch is left in its group
		t.Fatalf("nothing watches any more: %v", err)
	}
	// A doubt makes the watch write to the closed pipe.
	conf := config.ConfigPath(home)
	if err := os.Rename(conf, conf+".away"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if err := os.Rename(conf+".away", conf); err != nil {
		t.Fatal(err)
	}
	if cur, err := l.Current(); err != nil || cur != third {
		t.Fatalf("current %s before the red, %v", cur, err)
	}
	line = `{"ts":"` + time.Now().Format(time.RFC3339Nano) + `","event":"hook_error","err":"panic"}` + "\n"
	if err := appendFile(day, line); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		cur, err := l.Current()
		if err == nil && cur == second {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("current %s after the red, %v", cur, err)
		}
	}
}

func appendFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

func TestInstallWatchFlags(t *testing.T) {
	for _, args := range [][]string{{"--watch", "-1m"}, {"--brain", "--watch", "30m"}} {
		if err := installCmd(t.Context(), args, noLaunchctl, 0, io.Discard); err == nil || !strings.Contains(err.Error(), "--watch takes") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// Draining is checked only where launchd runs the daemon, with its token.
func TestWatchAsksTheBrainOnlyWithADaemon(t *testing.T) {
	_, home := installHome(t)
	for _, loaded := range []bool{true, false} {
		var out strings.Builder
		var asked []string
		err := watchCmd(t.Context(), []string{"--expect", strings.Repeat("a", 40)}, func(args ...string) error {
			asked = append(asked, args[0])
			if loaded {
				return nil
			}
			return errors.New("113")
		}, &out)
		if !errors.Is(err, install.ErrMoved) || len(asked) != 1 || asked[0] != "print" || strings.Contains(out.String(), "no agent daemon") == loaded {
			t.Fatalf("loaded %v: %v, launchctl %q\n%s", loaded, err, asked, out.String())
		}
	}

	writeTokens(t, home)
	if err := errors.Join(writeFixtureConfig(home), os.WriteFile(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test"), 0o600)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bearerOf(r) != "Bearer ult_edge_test" || !strings.Contains(string(b), `"host":"bench"`) || !strings.Contains(string(b), "a.jsonl") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"cursor":41}`)
	}))
	defer srv.Close()
	t.Setenv("ULTRON_BRAIN_URL", srv.URL)
	if n, err := brainCursor(home)(context.Background(), "a.jsonl", 90); err != nil || n != 41 {
		t.Fatalf("cursor %d, %v", n, err)
	}
}
