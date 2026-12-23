package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func noDocker(t *testing.T, d func(context.Context, ...string) (string, error)) {
	t.Helper()
	real := docker
	t.Cleanup(func() { docker = real })
	docker = d
}

func TestBrainCommand(t *testing.T) {
	home := tempHome(t)
	var calls []string
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		line := strings.Join(args, " ")
		calls = append(calls, line)
		switch {
		case strings.HasPrefix(line, "ps --all --filter"):
			return "ultron-brain|running\nultron-pg|running", nil
		case args[0] == "version", strings.HasPrefix(line, "compose version"), strings.HasPrefix(line, "ps --all"), strings.HasPrefix(line, "volume ls"):
			return "", nil
		}
		return "", errors.New("unexpected docker " + line)
	})
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := brainCmd(t.Context(), args, &out)
		return out.String(), err
	}
	for _, args := range [][]string{nil, {"start"}, {"up", "x"}, {"down", "ultron-pgdata"}} {
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "usage: ultron brain") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := run("up"); err == nil || !strings.Contains(err.Error(), "run `"+invoked()+" init` first") {
		t.Errorf("without a config: %v", err)
	}
	brainBlock(t, home, `{"project": "trial", "subnet": "10.221.0.16/28", "port": 7830, "postgres_port": 5540}`)
	if _, err := run("down"); err == nil || !strings.Contains(err.Error(), "operator token") || len(calls) != 0 {
		t.Errorf("without a token: %v, docker %q", err, calls)
	}
	writeTokens(t, home)
	if _, err := run("down", "--data"); err == nil || !strings.Contains(err.Error(), "deletes the volume trial-pgdata") || len(calls) != 0 {
		t.Errorf("--data without the name: %v, docker %q", err, calls)
	}
	if _, err := run("up"); err == nil || !strings.Contains(err.Error(), "`"+invoked()+" init` writes it") {
		t.Errorf("without passwords: %v", err)
	}
}

func TestVectorQuestion(t *testing.T) {
	for _, c := range []struct {
		in    string
		model bool
		want  bool
		asked int
	}{
		{"\n", false, false, 1}, {"\n", true, true, 1}, {"", true, true, 1}, {"", false, false, 1},
		{"YES\n", false, true, 1}, {"n\n", true, false, 1}, {"maybe\nno\n", true, false, 2},
	} {
		var out bytes.Buffer
		got, err := vectorQuestion(strings.NewReader(c.in), &out)(t.Context(), c.model)
		if err != nil || got != c.want || strings.Count(out.String(), "Search by meaning too?") != c.asked ||
			c.in == "" && !strings.HasSuffix(out.String(), "\n") {
			t.Errorf("%q, model %v: %v, %v\n%s", c.in, c.model, got, err, out.String())
		}
	}
}

// The signal does not end the read of a terminal: the question looks at it.
func TestCtrlCEndsAQuestion(t *testing.T) {
	for name, ask := range map[string]func(context.Context, io.Reader) (bool, error){
		"the plan": func(ctx context.Context, in io.Reader) (bool, error) { return askYes(ctx, in, io.Discard, "go on?") },
		"search by meaning": func(ctx context.Context, in io.Reader) (bool, error) {
			return vectorQuestion(in, io.Discard)(ctx, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			in, his := io.Pipe()
			defer his.Close()
			end := make(chan error, 1)
			go func() { _, err := ask(ctx, in); end <- err }()
			stop()
			select {
			case err := <-end:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("it still waits for Enter")
			}
		})
	}
}

// A config.json that cannot be read says nothing about the harvest: the
// brain is not started again with it off, nor with it on.
func TestAnUnreadConfigTouchesNoBrain(t *testing.T) {
	home := tempHome(t)
	writeTokens(t, home)
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		t.Errorf("docker %q", args)
		return "", nil
	})
	for _, text := range []string{`{"brain": {"harvest": "on"}`, `{"brain": {"harvest": true}}`, `{"brain": {"harvest": "yes"}}`} {
		putFile(t, config.ConfigPath(home), text, 0o600)
		if err := brainCmd(t.Context(), []string{"up"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("brain up with %s: %v", text, err)
		}
		if err := installCmd(t.Context(), []string{"--brain", "--from", t.TempDir(), "--yes"}, func(...string) error { return nil }, 0, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("install --brain with %s: %v", text, err)
		}
	}
}

// The last line of a good start is the board's address.
func TestBrainUpEndsWithTheBoard(t *testing.T) {
	home := tempHome(t)
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"version":"abc"}`)) }))
	defer srv.Close()
	brainHealthz = srv.URL
	t.Cleanup(func() { brainHealthz = "" })
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		if strings.HasPrefix(strings.Join(args, " "), "ps --all --filter") {
			return "ultron-brain|running\nultron-pg|running", nil
		}
		return "", nil
	})
	var out bytes.Buffer
	if err := brainCmd(t.Context(), []string{"up"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if want := "the board: http://127.0.0.1:7730 (sign in with the token in " + home + "/tokens/agent)"; lines[len(lines)-1] != want {
		t.Errorf("last line %q, want %q", lines[len(lines)-1], want)
	}
}

// The answer that comes with the Ctrl-C is no answer, though it was read.
func TestReadLineTakesNoLateAnswer(t *testing.T) {
	ctx := lateContext{t.Context()}
	if line, err := readLine(ctx, bufio.NewReader(strings.NewReader("y\n"))); err == nil || line != "" {
		t.Fatalf("%q, %v", line, err)
	}
	if ok, err := askYes(ctx, strings.NewReader("y\n"), io.Discard, "go on?"); ok || err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("%v, %v", ok, err)
	}
}

// lateContext is over, and the select took the answer.
type lateContext struct{ context.Context }

func (lateContext) Done() <-chan struct{} { return nil }
func (lateContext) Err() error            { return context.Canceled }
