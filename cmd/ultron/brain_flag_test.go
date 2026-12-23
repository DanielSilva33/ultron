package main

import (
	"context"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// verbsWithBrain has, for each file with a --brain flag, the verbs it serves.
var verbsWithBrain = map[string][]string{
	"agent.go":       {"agent"},
	"backfill.go":    {"backfill --items"},
	"board.go":       {"board open --print", "board close", "board wait --project demo-app"},
	"card.go":        {"card run-1 --no-snapshot", "card prune"},
	"gate.go":        {"gate DEMO-1", "gate --main demo-app"},
	"harvest.go":     {"memory undo"},
	"harvest_try.go": {"harvest try"},
	"index.go":       {"index"},
	"ingest.go":      {"ingest"},
	"item.go":        {"item ls", "item show DEMO-1", "item propose words", "item add words", "item approve DEMO-1", "item block DEMO-1", "board"},
	"land.go":        {"item land DEMO-1", "item review DEMO-1"},
	"lane.go":        {"lane approve DEMO-1", "lane land DEMO-1"},
	"lane_run.go":    {"lane run --project demo-app"},
	"memory.go":      {"memory status", "memory inbox", "memory accept mem_01JZZZZZZZZZZZZZZZZZZZZZZZ", "memory remember"},
	"project.go":     {"project ls"},
	"propose.go":     {"memory propose --kind fact", "memory propose --operator", "memory flag mem_01JZZZZZZZZZZZZZZZZZZZZZZZ stale"},
	"replay.go":      {"governor replay"},
	"report.go":      {"report weekly"},
	"runs.go":        {"runs"},
	"search.go":      {"search words", "get mem_01JZZZZZZZZZZZZZZZZZZZZZZZ"},
	"searches.go":    {"searches"},
	"session.go":     {"session brief"},
	"turns.go":       {"turns purge", "turns backfill"},
	"waste.go":       {"waste --item DEMO-1"},
}

// An allow line such as "Bash(ultron search:*)" passes every flag. The proxy
// stands for the network: https to another host would ask it for a tunnel.
func TestBrainFlagOfNoVerbLeavesThisMachine(t *testing.T) {
	bin, home := buildUltron(t), t.TempDir()
	writeTokens(t, home)
	putFile(t, filepath.Join(home, "tokens", "edge"), "ult_edge_test", 0o600)
	putFile(t, config.ConfigPath(home), `{"version":1,"roots":["`+home+`"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"}`, 0o600)
	var left atomic.Int32
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		left.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer network.Close()
	run := func(line, url string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append(strings.Fields(line), "--brain", url)...)
		cmd.Dir = home
		cmd.Env = []string{"ULTRON_HOME=" + home, "HOME=" + home, "PATH=" + os.Getenv("PATH"), "HTTPS_PROXY=" + network.URL}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for file, lines := range verbsWithBrain {
		for _, line := range lines {
			left.Store(0)
			out, err := run(line, "https://192.0.2.7")
			if n := left.Load(); err == nil || n != 0 {
				t.Errorf("%s: %s: error %v, went to another machine %d time(s)", file, line, err, n)
			}
			if !strings.Contains(out, errBrainElsewhere.Error()) || !strings.Contains(out, "ULTRON_BRAIN_URL") {
				t.Errorf("%s: %s: the refusal does not name the variable:\n%.300s", file, line, out)
			}
			if out, _ := run(line, "http://127.0.0.1:1"); strings.Contains(out, errBrainElsewhere.Error()) {
				t.Errorf("%s: %s: a brain on this machine is refused:\n%.300s", file, line, out)
			}
		}
	}
}

// A verb with a --brain of its own making would miss the rule.
func TestBrainFlagIsMadeInOnePlace(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	own := regexp.MustCompile(`"brain", brainURL\(\)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "place.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if own.Match(b) && f != "agent.go" { // the daemon: nobody pastes an allow line for it
			t.Errorf("%s makes its own --brain: use brainFlag", f)
		}
		if made := strings.Contains(string(b), "brainFlag("); made != (verbsWithBrain[f] != nil) && f != "agent.go" {
			t.Errorf("%s: has the flag %v, is in verbsWithBrain %v", f, made, !made)
		}
	}
}

func TestBrainFlagTakesTheAddressTheVariableNames(t *testing.T) {
	t.Setenv("ULTRON_BRAIN_URL", "https://brain.example.com")
	for url, want := range map[string]bool{
		"https://brain.example.com":                   true, // a lane hands its own brain to the gate
		"http://127.0.0.1:7730":                       true,
		"http://localhost:7730":                       true,
		"http://[::1]:7730":                           true,
		"https://other.example.com":                   false,
		"https://brain.example.com.other.example.com": false,
		"https://127.0.0.1@other.example.com":         false,
		"http://10.0.0.5:7730":                        false,
		"":                                            false,
	} {
		fl := flag.NewFlagSet("x", flag.ContinueOnError)
		fl.SetOutput(io.Discard)
		brain := brainFlag(fl)
		if *brain != "https://brain.example.com" {
			t.Fatalf("default %q", *brain)
		}
		err := fl.Parse([]string{"--brain", url})
		if (err == nil) != want || err == nil && *brain != url {
			t.Errorf("--brain %q: %v, brain %q, want taken=%v", url, err, *brain, want)
		}
	}
}
