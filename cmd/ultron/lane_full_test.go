package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func TestLaneStatusNamesWhoFillsTheCap(t *testing.T) {
	home, _ := stopHome(t)
	if err := os.WriteFile(config.ConfigPath(home), []byte(strings.TrimSuffix(goodConfig, "}")+`,"governor":{"max_agents":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	one := governor.Agent{ID: "a1", Item: "DEMO-1", StartedAt: now.Add(-6 * time.Minute)}
	two := governor.Agent{ID: "a2", StartedAt: now.Add(-time.Minute)}
	status := func(written time.Time, agents ...governor.Agent) string {
		t.Helper()
		if err := governor.Write(governor.StatePath(home), governor.State{WrittenAt: written, Board: &governor.Board{Agents: agents}}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := laneFiles(home, []string{"status"}, now, noLaunchd, nil, &out); err != nil || !strings.Contains(out.String(), "lane demo-app") {
			t.Fatalf("%s %v", out.String(), err)
		}
		return out.String()
	}
	got := status(now, one, two)
	for _, want := range []string{"the cap of 2 agents is full", "a1 (DEMO-1), started 6m0s ago", "a2 (no item), started 1m0s ago"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for name, got := range map[string]string{"a free place": status(now, one), "an old state": status(now.Add(-time.Hour), one, two)} {
		if strings.Contains(got, "cap") {
			t.Errorf("%s: %s", name, got)
		}
	}

	// A spawn the hook let through holds a place before the brain lists it.
	status(now, one)
	allowed := governor.Check(home, governor.Event{Tool: "Agent", SubagentType: "Explore"}, governor.Rules{MaxAgents: 2}, now)
	if got := status(now, one); !strings.Contains(got, "the cap of 2 agents is full") || !strings.Contains(got, "1 of them only just started") || !strings.Contains(got, "a1 (DEMO-1)") {
		t.Errorf("%+v\n%s", allowed, got)
	}
	// Two hosts let one through at once: the live alone fill the cap, and the
	// one that is starting is still said. The board knows neither as that spawn.
	old := governor.Agent{ID: "a3", StartedAt: now.Add(-7 * time.Minute)}
	if got := status(now, one, old); !strings.Contains(got, "a3 (no item)") || !strings.Contains(got, "1 of them only just started") {
		t.Errorf("a cap that is passed:\n%s", got)
	}
}
