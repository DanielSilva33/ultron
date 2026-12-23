package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// "Bash(ultron memory propose:*)" passes --operator too. A session's
// commands have no terminal, as this child has none.
func TestProposeAsOperatorNeedsATerminal(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	var mu sync.Mutex
	var seen []string
	tokens := func() []string { // since the last call
		mu.Lock()
		defer mu.Unlock()
		all := seen
		seen = nil
		return all
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, bearerOf(r))
		mu.Unlock()
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	bin := buildUltron(t)
	verbs := map[string][]string{
		"propose": {"--kind", "fact", "--title", "words", "--body", "words", "--scope", "project:demo-app"},
		"flag":    {"mem_01JZZZZZZZZZZZZZZZZZZZZZZZ", "stale", "--project", "demo-app"},
	}
	for verb, args := range verbs {
		run := func(more ...string) string {
			cmd := exec.Command(bin, append(append([]string{"memory", verb}, args...), more...)...)
			cmd.Env = []string{"ULTRON_HOME=" + home, "HOME=" + home, "ULTRON_BRAIN_URL=" + srv.URL}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		out := run("--operator")
		if asked := tokens(); len(asked) != 0 || !strings.Contains(out, "--operator needs a terminal") {
			t.Errorf("%s --operator with no terminal: asked %q\n%s", verb, asked, out)
		}
		out = run()
		if asked := tokens(); len(asked) != 1 || asked[0] != "Bearer ult_agent_test" {
			t.Errorf("%s with the agent token: asked %q\n%s", verb, asked, out)
		}
	}

	old := hasTerminal
	defer func() { hasTerminal = old }()
	hasTerminal = func() bool { return true }
	t.Setenv("ULTRON_BRAIN_URL", srv.URL)
	for verb, args := range verbs {
		_ = proposeRun(context.Background(), home, verb, append(args[:len(args):len(args)], "--operator"), strings.NewReader(""), io.Discard)
		if asked := tokens(); len(asked) != 1 || asked[0] != "Bearer ult_operator_test" {
			t.Errorf("%s --operator at a terminal: asked %q", verb, asked)
		}
	}
}
