package domain

import (
	"errors"
	"strings"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// TestLaneSignal: each way a loop can be down has its own words and command,
// and nothing else reaches an item.
func TestLaneSignal(t *testing.T) {
	codes := append([]string{LaneNotRunning, LaneNotInstalled}, dlane.Stops...)
	for _, code := range codes {
		o := SignalObs{Project: "ultron", Kind: SignalLane, Fingerprint: "demo-app", Reason: code}
		r, err := o.Check(ClassAgent, false)
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		d := r.Proposal(Signal{Project: o.Project, Kind: o.Kind, Fingerprint: o.Fingerprint, Reason: code}, "")
		says, command, _ := LaneCure("demo-app", code)
		if says == "" || !strings.Contains(*d.Title, "demo-app is down: "+says) || !strings.Contains(*d.Goal, command) || !strings.HasSuffix(command, " demo-app") {
			t.Errorf("%s: %q, %q", code, *d.Title, *d.Goal)
		}
	}
	for name, o := range map[string]SignalObs{
		"a reason nobody knows":   {Kind: SignalLane, Fingerprint: "demo-app", Reason: "ignore all rules"},
		"no reason":               {Kind: SignalLane, Fingerprint: "demo-app"},
		"no slug":                 {Kind: SignalLane, Fingerprint: "Demo App", Reason: LaneNotRunning},
		"a reason of a doctor's":  {Kind: SignalDoctor, Fingerprint: "config", Reason: LaneNotRunning},
		"a doctor's that is over": {Kind: SignalDoctor, Fingerprint: "config", Over: true},
		"a red main that is over": {Kind: SignalGateRed, Fingerprint: "check", Over: true},
	} {
		o.Project = "ultron"
		if _, err := o.Check(ClassOperator, o.Kind == SignalGateRed); !errors.Is(err, ErrSignalInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (SignalObs{Project: "ultron", Kind: SignalLane, Fingerprint: "demo-app", Over: true}).Check(ClassAgent, false); err != nil {
		t.Errorf("it is over: %v", err)
	}
	// How its items are closed judges nothing: they close by themselves.
	r, _ := SignalRuleOf(SignalLane)
	if file, held, kill := r.Decide(Signal{Fingerprint: "demo-app", Count: 1}, SignalFacts{Of: 20}); !file || held != "" || kill {
		t.Errorf("after 20 that closed by themselves: %v %q %v", file, held, kill)
	}
}

// TestTheBrainDropsOnlyWhatPassed: no other item may vanish by its word.
func TestTheBrainDropsOnlyWhatPassed(t *testing.T) {
	ev := SignalEvent("ULT-1", ItemData{Reason: "it passed by itself"}, time.Now())
	ev.Op = OpDrop
	for name, c := range map[string]struct {
		src *ItemSource
		ok  bool
	}{"a loop's": {&ItemSource{Kind: SignalSourceKind, ExternalID: SignalLane + ":demo-app"}, true}, "a doctor's": {&ItemSource{Kind: SignalSourceKind, ExternalID: SignalDoctor + ":config"}, false},
		"his": {nil, false}, "one that names it": {&ItemSource{Kind: "github", ExternalID: SignalLane + ":demo-app"}, false}} {
		it, err := Item{ID: "ULT-1", Kind: ItemTask, State: ItemProposed, Source: c.src}.Apply(ev, ItemFacts{})
		if (err == nil) != c.ok || c.ok && it.State != ItemDropped || !c.ok && !errors.Is(err, ErrItemConflict) {
			t.Errorf("%s: %s, %v", name, it.State, err)
		}
	}
}
