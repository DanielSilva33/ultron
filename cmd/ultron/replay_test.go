package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// replayBrain serves four starts in the last day: ULT-1 is claimed, ULT-404
// has no row, ULT-500 fails, one names nothing; the 5-hour meter is at 90%.
func replayBrain(t *testing.T, now time.Time, week bool, inherited ...string) (home, url string) {
	t.Helper()
	home = t.TempDir()
	if err := config.WriteSecret(agentTokenFile(home), []byte("ult_agent_test\n")); err != nil {
		t.Fatal(err)
	}
	run := func(id, item string, h int) api.AgentRun {
		end := now.Add(-time.Duration(h)*time.Hour + time.Minute)
		r := api.AgentRun{ID: id, Kind: "subagent", Agent: "backend-dev", ProjectSlug: "demo-app", StartedAt: now.Add(-time.Duration(h) * time.Hour), LastSeen: end, EndedAt: &end}
		if item != "" {
			r.Item = &item
		}
		return r
	}
	meter := func(pct float64) api.MeterSteps {
		return api.MeterSteps{Steps: []api.MeterStep{{From: now.Add(-48 * time.Hour), To: now, FromPct: pct, ToPct: pct, Window: now.Add(time.Hour)}}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || bearerOf(r) != "Bearer ult_agent_test" {
			t.Errorf("%s %s with %q", r.Method, r.URL.Path, bearerOf(r))
		}
		var v any
		switch r.URL.Path {
		case api.RunsPath:
			v = []api.AgentRun{run("r1", "ULT-1", 1), run("r2", "ULT-404", 2), run("r3", "ULT-500", 3), run("r4", "", 4), run("r5", "", 30)}
		case api.MeterStepsPath:
			if r.URL.Query().Get("window") == "" {
				v = meter(90)
			} else if week {
				v = meter(40)
			} else {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		case api.RunStartsPath:
			v = api.RunStarts{Inherited: append([]string{}, inherited...)}
			if !week {
				v = map[string]int{"runs": 5}
			}
		case api.ItemsPath:
			v = []api.Item{{ID: "ULT-1", ProjectSlug: "demo-app"}}
		case api.ItemsPath + "/ULT-1":
			v = api.ItemDetail{Events: []api.ItemEvent{{Op: "claim", At: now.Add(-5 * time.Hour)}}}
		case api.ItemsPath + "/ULT-404":
			w.WriteHeader(http.StatusNotFound)
			return
		default:
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	return home, srv.URL
}

func TestGovernorReplay(t *testing.T) {
	now := time.Now()
	home, url := replayBrain(t, now, true)
	replay := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := governorReplay(home, append([]string{"--brain", url}, args...), now, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	has := func(got string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("no %q in\n%s", w, got)
			}
		}
	}
	at := func(h int) string {
		return now.Add(-time.Duration(h) * time.Hour).Local().Format("2006-01-02 15:04:05")
	}
	has(replay(), "4 agents started from ", "would have refused 2\n", "\nhalt: 0 of 4\n", "\nfive_hour: 0 of 4\n", "\nseven_day: 0 of 4 (it has no number, which turns it off)\n", "\nagents: 0 of 4\n", "\nitem: 2 of 4\n",
		"  "+at(4)+"  backend-dev  -  Ultron governor (rule item): this agent's description names no item",
		"  "+at(2)+"  backend-dev  ULT-404  Ultron governor (rule item): ULT-404 is not claimed",
		"  halt: 4 starts, no halt is known for then", "  item: 1 starts, the item's journal could not be read", "1 refusals are for an item with no row", "not read: item ULT-500: brain: 500")
	has(replay("--set", "hold_5h=80", "--set", "hold_7d=40", "--set", "max_agents=0"), "would have refused 4\n", "\nfive_hour: 4 of 4\n", "\nseven_day: 4 of 4\n",
		"the 7-day window is at 40% and the hold is 40%", "\nagents: 0 of 4 (it has no number, which turns it off)\n", "governor: max_agents none (rule agents is off), hold_5h 80%, hold_7d 40%;")
	if out := replay(); strings.Contains(out, "WARNING") {
		t.Errorf("a warning with no inherited start:\n%s", out)
	}
	has(replay("--since", "150m"), "2 agents started from ", "\nitem: 1 of 2\n")

	var js struct {
		Starts, Refused int
		Hold5h          float64 `json:"hold_5h"`
		Rules           []struct {
			Rule     string
			Refusals []struct{ Run, Message string }
		}
	}
	if err := json.Unmarshal([]byte(replay("--json", "--set", "hold_5h=80")), &js); err != nil {
		t.Fatal(err)
	}
	if js.Starts != 4 || js.Refused != 4 || js.Hold5h != 80 || len(js.Rules) != 5 || len(js.Rules[1].Refusals) != 4 || js.Rules[1].Refusals[0].Run != "r4" {
		t.Errorf("json: %+v", js)
	}
}

// What was left out is said before any number it would have changed. The
// brain's list decides: r1 and r2 are judged.
func TestGovernorReplayWarnsOnInheritedStarts(t *testing.T) {
	now := time.Now()
	home, url := replayBrain(t, now, true, "r4", "r5")
	var out bytes.Buffer
	if err := governorReplay(home, []string{"--brain", url}, now, &out); err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(out.String(), "governor: ")
	if !strings.HasPrefix(head, "4 agents started") || !strings.Contains(head, "WARNING: 1 of them hold a start time copied from another run of their session") ||
		!strings.Contains(head, "not counted as live for the other 3.") || !strings.Contains(head, "ultron backfill --starts") ||
		!strings.Contains(rest, "\nitem: 1 of 3\n") || strings.Contains(rest, "the copied starts") {
		t.Errorf("%s", out.String())
	}
	out.Reset()
	if err := governorReplay(home, []string{"--brain", url, "--json"}, now, &out); err != nil || !strings.Contains(out.String(), `"inherited_starts": 1`) {
		t.Errorf("%v %s", err, out.String())
	}
}

// A brain from before ?window= answers 400: the 7-day rule is unknown.
func TestGovernorReplayWithAnOlderBrain(t *testing.T) {
	now := time.Now()
	home, url := replayBrain(t, now, false)
	var out bytes.Buffer
	if err := governorReplay(home, []string{"--brain", url, "--set", "hold_7d=1"}, now, &out); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"\nseven_day: 0 of 4\n", "  seven_day: 4 starts, no reading", "not read: the 10080-minute meter: brain: 400", "not read: the copied starts: the brain is older and lists none, so every start is judged"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("no %q in\n%s", w, out.String())
		}
	}
}

func TestGovernorReplayRefusesBadArguments(t *testing.T) {
	for args, want := range map[string]string{
		"--set hold_5h=101":    "want a percentage, 0-100",
		"--set hold_7d=NaN":    "want a percentage, 0-100",
		"--set max_agents=2.5": "want max_agents=N",
		"--set halt=deny":      "want hold_5h=, hold_7d= or max_agents=",
		"--since 0d":           "want a positive duration",
		"now":                  "usage: ultron governor",
		"--brain http://brain.example:7730 --since 1d": errBrainElsewhere.Error(),
	} {
		err := governorReplay(t.TempDir(), strings.Fields(args), time.Now(), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}
