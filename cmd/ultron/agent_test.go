package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SIGTERM stops the agent cleanly (exit 0) even while the brain is down and
// it is backing off.
func TestAgentStopsCleanlyOnSIGTERM(t *testing.T) {
	bin := buildUltron(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "tokens"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "tokens", "edge"), []byte("ult_edge_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, errb := startAgent(t, bin, home, "http://127.0.0.1:1")
	time.Sleep(500 * time.Millisecond)
	stopAgent(t, cmd, errb)
}

func startAgent(t *testing.T, bin, home, brain string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(bin, "agent", "--brain", brain, "--host", "mac-1",
		"--transcripts", filepath.Join(home, "no-transcripts"))
	cmd.Env = []string{"ULTRON_HOME=" + home, "HOME=" + home}
	errb := &bytes.Buffer{}
	cmd.Stderr = errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, errb
}

func stopAgent(t *testing.T, cmd *exec.Cmd, errb *bytes.Buffer) {
	t.Helper()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("exit: %v\n%s", err, errb.String())
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("agent ignored SIGTERM")
	}
	if !strings.Contains(errb.String(), "agent_stopped") {
		t.Fatalf("no clean stop logged:\n%s", errb.String())
	}
}
