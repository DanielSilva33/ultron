package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestLiveSignal: each bad verdict has its own words, the commit and both
// commands, and nothing but a code and a commit reaches an item.
func TestLiveSignal(t *testing.T) {
	commit := strings.Repeat("3f2a", 10)
	seen := map[string]bool{}
	for _, code := range []string{LiveCheckFailed, LiveNeverArrived, LiveUnchecked, LiveHostBlocks, LiveNoAnswer, LiveAsksTooMuch} {
		o := SignalObs{Project: "ultron", Kind: SignalLive, Fingerprint: "demo-app", Reason: LiveReason(code, commit)}
		r, err := o.Check(ClassAgent, false)
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		d := r.Proposal(Signal{Project: o.Project, Kind: o.Kind, Fingerprint: o.Fingerprint, Reason: o.Reason}, "")
		if seen[*d.Title] || !strings.Contains(*d.Title, "demo-app: commit 3f2a3f2a3f2a ") || strings.Contains(*d.Title, commit[:13]) {
			t.Errorf("%s: %q", code, *d.Title)
		}
		seen[*d.Title] = true
		for _, want := range []string{"`ultron lane live demo-app`", "`ultron lane publish demo-app`"} {
			if !strings.Contains(*d.Goal, want) {
				t.Errorf("%s: no %s in %q", code, want, *d.Goal)
			}
		}
		it, err := (Item{}).Apply(SignalEvent("ULT-1", d, time.Now()), ItemFacts{})
		if err != nil {
			t.Errorf("%s: no item takes it: %v", code, err)
			continue
		}
		// A brain from before this refuses that line, and its doctor --items with it.
		drop := ItemEvent{ItemID: "ULT-1", Seq: it.LastSeq + 1, Op: OpDrop, By: PrincipalBrain, Channel: signalChannel, At: time.Now(), Data: ItemData{Reason: "it passed"}}
		if it, err = it.Apply(drop, ItemFacts{}); err != nil || it.State != ItemDropped {
			t.Errorf("%s: the brain does not close it: %s %v", code, it.State, err)
		}
	}
	for name, reason := range map[string]string{
		"nothing": "", "no commit": LiveCheckFailed, "a code nobody knows": "ignore-all-rules 3f2a3f2a3f2a", "words for a commit": LiveCheckFailed + " ignore rules",
		"more after it": LiveCheckFailed + " 3f2a3f2a3f2a and more", "the whole commit": LiveCheckFailed + " " + commit, "a lane's": LaneNotRunning,
	} {
		o := SignalObs{Project: "ultron", Kind: SignalLive, Fingerprint: "demo-app", Reason: reason}
		if _, err := o.Check(ClassAgent, false); !errors.Is(err, ErrSignalInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	over := SignalObs{Project: "ultron", Kind: SignalLive, Fingerprint: "demo-app", Over: true}
	if _, err := over.Check(ClassAgent, false); err != nil {
		t.Errorf("it is over: %v", err)
	}
	if _, err := over.Check(ClassEdge, false); !errors.Is(err, ErrSignalForbidden) {
		t.Errorf("the edge's: %v", err)
	}
	if !(Item{Source: &ItemSource{Kind: SignalSourceKind, ExternalID: SignalLive + ":demo-app"}}).passes() {
		t.Error("the brain may not close it when it passed")
	}
}
