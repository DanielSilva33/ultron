package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const demoLook = `, "live": {"url": "https://example.com/", "commit": {"path": "/version.json", "field": "commit"}, "requests": [{"path": "/", "status": 200}]}`

func laneStatus(t *testing.T, home string) string {
	t.Helper()
	var out bytes.Buffer
	if err := laneFiles(home, []string{"status", "demo-app"}, time.Now(), nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// TestLaneStatusNamesWhoIsRefused: a misspelt company shows there.
func TestLaneStatusNamesWhoIsRefused(t *testing.T) {
	const line = "  never published to: example-org, other-org (config.json)\n"
	for more, want := range map[string]int{"": 0, demoAddress: 1} {
		home, _, _ := publishHome(t, more)
		if got := laneStatus(t, home); strings.Count(got, line) != want {
			t.Errorf("with %q, want the line %d times:\n%s", more, want, got)
		}
	}
}

// TestLaneStatusOfWhatIsLive: a line only where lane.json has the block, and
// one that is no good is named and keeps nothing but the sends.
func TestLaneStatusOfWhatIsLive(t *testing.T) {
	for more, want := range map[string]string{
		demoAddress:            "",
		demoAddress + demoLook: "live: nothing is awaited\n",
		demoAddress + `, "live": {"url": "https://example.com/", "token": "x"}`: `  live: nothing is published by itself until this is mended: lane.json: projects.demo-app.live: json: unknown field "token"`,
	} {
		home, _, _ := publishHome(t, more)
		if got := laneStatus(t, home); !strings.Contains(got, want) || want == "" && strings.Contains(got, "live:") {
			t.Errorf("with %s:\n%s", more, got)
		}
	}
	home, _, dir := publishHome(t, demoAddress+`, "live": {"smoke": []}`)
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := publisher(home, l, "demo-app", lane.Repo{}); err != nil || p.Live != nil || p.LiveErr == nil {
		t.Errorf("a bad block: %+v, %v", p, err)
	}
	if err := laneStop(home, "demo-app", "x", nil, nil, &bytes.Buffer{}); err != nil {
		t.Error(err)
	}
	if why, _ := lane.Stopped(dir); why != "x" {
		t.Errorf("not stopped: %q", why)
	}
}

func TestLaneLiveByHand(t *testing.T) {
	look := func(home string, args ...string) (string, error) {
		var out bytes.Buffer
		err := laneLive(t.Context(), home, args, &out)
		return out.String(), err
	}
	home, _, dir := publishHome(t, demoAddress)
	for want, args := range map[string][]string{"usage: ultron lane live P [--now]": nil, "[--now]": {"--now"}, "live P": {"demo-app", "--soon"}, "ultron lane live": {"--now", "demo-app", "--now"},
		"has no live block": {"demo-app"}, "other": {"other"}} {
		if _, err := look(home, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
	home, _, dir = publishHome(t, demoAddress+demoLook)
	if err := os.Remove(config.TokenPath(home, domain.ClassOperator)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"demo-app"}, {"demo-app", "--now"}, {"--now", "demo-app"}} {
		if out, err := look(home, args...); err != nil || !strings.Contains(out, "nothing was ever sent") {
			t.Errorf("%v: %q, %v", args, out, err)
		}
	}
	if err := lane.WriteStop(dir, "his"); err != nil {
		t.Fatal(err)
	}
	if _, err := look(home, "demo-app"); err == nil || !strings.Contains(err.Error(), "the lane is stopped: his") {
		t.Errorf("under a stop: %v", err)
	}
	if exists := config.Exists(filepath.Join(dir, "journal.jsonl")); exists {
		t.Error("it wrote to the journal")
	}
}
