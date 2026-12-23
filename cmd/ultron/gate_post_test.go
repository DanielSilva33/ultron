package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// gateOnce runs the gate in dir against a brain that answers its first
// posts with the statuses in fail.
func gateOnce(t *testing.T, home, dir string, fail ...int) (code int, stub *gateStub, out string, err error) {
	t.Helper()
	stub = &gateStub{fail: fail, status: api.GateStatus{Project: "demo-app", State: "running", Checks: []string{"check"}}}
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
	var b bytes.Buffer
	code, err = gateCmd(t.Context(), home, dir, []string{"DEMO-1"}, &b, io.Discard)
	return code, stub, b.String(), err
}

func shortGateWaits(t *testing.T, n int) {
	old := gatePostWaits
	gatePostWaits = make([]time.Duration, n)
	t.Cleanup(func() { gatePostWaits = old })
}

// Review m3: a brain that restarts while a check runs costs a few tries,
// not the run.
func TestGatePostIsTriedAgain(t *testing.T) {
	shortGateWaits(t, 3)
	dir, _ := gateRepo(t)
	runs := filepath.Join(t.TempDir(), "runs")
	home, _ := gateHome(t, dir, []string{"/bin/sh", "-c", `echo x >> "$RUNS"`}, map[string]string{"RUNS": runs})
	code, stub, out, err := gateOnce(t, home, dir, 503, 429, 502)
	if code != gateExitGreen || err != nil || stub.failed != 3 || len(stub.posts) != 1 || !strings.Contains(out, ": green, item moved to review") {
		t.Fatalf("exit %d, %v, %d failed and %d taken post(s), %q; want the fourth try to post green", code, err, stub.failed, len(stub.posts), out)
	}
	if b, _ := os.ReadFile(runs); string(b) != "x\n" {
		t.Errorf("the check ran %q, want once", b)
	}
}

// Review m3: a verdict the brain never took is on disk, and the next gate
// of the same commit, check and config posts it without a run.
func TestGateKeepsAVerdictItCouldNotPost(t *testing.T) {
	shortGateWaits(t, 1)
	for _, c := range []struct {
		name   string
		fail   []int
		change func(t *testing.T, home, dir, runs string)
		kept   bool
		runs   string // after the second gate
	}{
		{"the same commit", []int{503, 503}, func(*testing.T, string, string, string) {}, true, "x\n"},
		{"another commit", []int{503, 503}, func(t *testing.T, _, dir, _ string) {
			gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "second")
		}, true, "x\nx\n"},
		{"another command", []int{503, 503}, func(t *testing.T, home, dir, runs string) {
			next, _ := gateHome(t, dir, []string{"/bin/sh", "-c", `echo x >> "$RUNS"; echo broke; exit 5`}, map[string]string{"RUNS": runs})
			b, err := os.ReadFile(filepath.Join(next, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, true, "x\nx\n"},
		// The same bytes get the same answer: neither sent again nor kept.
		{"a refused result", []int{422}, func(*testing.T, string, string, string) {}, false, "x\nx\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := gateRepo(t)
			runs := filepath.Join(t.TempDir(), "runs")
			home, _ := gateHome(t, dir, []string{"/bin/sh", "-c", `echo x >> "$RUNS"; echo broke; exit 4`}, map[string]string{"RUNS": runs})
			path := gateKeptPath(home, "DEMO-1", "check")

			code, stub, out, err := gateOnce(t, home, dir, append(c.fail, 500, 500)...)
			if code != gateExitError || err == nil || strings.Contains(err.Error(), "it is kept") != c.kept || stub.failed != len(c.fail) || out != "" {
				t.Fatalf("exit %d, %v, %d tries, %q; want exit 3 after %d", code, err, stub.failed, out, len(c.fail))
			}
			st, serr := os.Stat(path)
			if (serr == nil) != c.kept || c.kept && st.Mode().Perm() != 0o600 {
				t.Fatalf("the kept verdict: %v, %v; want kept = %v, mode 0600", st, serr, c.kept)
			}

			c.change(t, home, dir, runs)
			if c.kept && c.runs == "x\n" {
				before, _ := os.ReadFile(path)
				if code, _, _, err := gateOnce(t, home, dir, 422); code != gateExitError || err == nil {
					t.Fatalf("a refused kept verdict: exit %d, %v", code, err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("a refused verdict is still kept: %v", err)
				}
				if err := os.WriteFile(path, before, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, stub, out, err = gateOnce(t, home, dir)
			if code != gateExitRed || err != nil || len(stub.posts) != 1 {
				t.Fatalf("the second gate: exit %d, %v, %d post(s); want one red", code, err, len(stub.posts))
			}
			reused := c.runs == "x\n"
			p := stub.posts[0]
			if reused && (p.ExitCode != 4 || len(p.Tail) != 1 || p.Tail[0] != "broke" || p.DurationMS < 0 || len(p.Argv) != 3) || reused != strings.Contains(out, "an earlier run, whose post had failed") {
				t.Errorf("posted %+v, printed %q", p, out)
			}
			if b, _ := os.ReadFile(runs); string(b) != c.runs {
				t.Errorf("the check ran %q, want %q", b, c.runs)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("a posted verdict is still kept: %v", err)
			}
		})
	}
}
