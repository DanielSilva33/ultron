package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scripts/eval-reranker.sh against a docker that only logs its calls: a
// start that fails or is interrupted leaves no container, and none of its
// ways out removes another run's.
func TestEvalRerankerScriptRemovesOnlyItsOwnContainer(t *testing.T) {
	bin := t.TempDir()
	stub := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stub("docker", `echo "$1" >>"$CALLS"
case "$1" in
container) echo "$STUB_RUNNING" ;;
run) exit "$STUB_RUN_EXIT" ;;
esac
`)
	// The small candidate's pinned hash, for any file.
	stub("shasum", `echo "81fbeaea6735e33bc0395e0c08beeeb3f84b222a374db674fbb83ae68cfeafd9  x"`+"\n")
	stub("curl", `exit "$STUB_HEALTH"`+"\n")
	gguf := filepath.Join(bin, "model.gguf")
	if err := os.WriteFile(gguf, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name            string
		args            []string
		running         string
		runExit, health string
		term            bool
		calls           string // docker's, after the start
		ok              bool
	}{
		{"up", []string{"up"}, "", "0", "0", false, "container rm run", true},
		{"up, docker run fails", []string{"up"}, "", "125", "0", false, "container rm run rm", false},
		{"up, stopped in the health wait", []string{"up"}, "", "0", "1", true, "container rm run rm", false},
		{"up beside a running one", []string{"up"}, "true", "0", "0", false, "container", false},
		{"run", []string{"run", "true"}, "", "0", "0", false, "container rm run rm", true},
		{"run, the command fails", []string{"run", "false"}, "", "0", "0", false, "container rm run rm", false},
		{"run beside a running one", []string{"run", "true"}, "true", "0", "0", false, "container", false},
		{"run after a stopped one", []string{"run", "true"}, "false", "0", "0", false, "container rm run rm", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "calls")
			calls := func() string {
				b, _ := os.ReadFile(log)
				return strings.Join(strings.Fields(string(b)), " ")
			}
			cmd := exec.Command("../../scripts/eval-reranker.sh", c.args...)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "CALLS=" + log, "RERANK_GGUF=" + gguf,
				"STUB_RUNNING=" + c.running, "STUB_RUN_EXIT=" + c.runExit, "STUB_HEALTH=" + c.health}
			cmd.WaitDelay = 5 * time.Second
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if c.term {
				for range 200 {
					if strings.HasSuffix(calls(), "run") {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			err := cmd.Wait()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if (err == nil) != c.ok {
				t.Errorf("err %v, want ok %v", err, c.ok)
			}
			if got := calls(); got != c.calls {
				t.Errorf("docker calls %q, want %q", got, c.calls)
			}
		})
	}
}
