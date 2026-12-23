package domain

import (
	"fmt"
	"slices"
)

// SignalLane: the task loop of a project of the lane does not work though it
// should. The fingerprint is that project's slug.
const SignalLane = "lane-down"

// Why a loop is down, beside the codes of the lane's own stops.
const (
	LaneNotRunning   = "not-running"
	LaneNotInstalled = "not-installed"
)

// LaneCure is what a loop that is down for code says of itself, and the
// command that mends it. ok is false for a code nobody knows.
func LaneCure(project, code string) (says, command string, ok bool) {
	resume := "ultron lane resume " + project
	c, ok := map[string][2]string{
		LaneNotRunning:   {"work waits and no executor runs", "ultron lane service start " + project},
		LaneNotInstalled: {"work waits and the loop is not installed as a service", "ultron lane service install " + project},
		"interrupted":    {"it stopped itself: three sessions were interrupted", resume},
		"died":           {"it stopped itself: two sessions died at their start", resume},
		"plan-refused":   {"it stopped itself: the plan refused two sessions and does not say why", resume},
		"cut-in-work":    {"it stopped itself: the plan or the API ended three sessions in their work", resume},
		"login-refused":  {"it stopped itself: the API refuses the lane's login", "pbpaste | ultron lane login && " + resume},
	}[code]
	return c[0], c[1], ok
}

var laneRule = SignalRule{Kind: SignalLane, Threshold: 1, Reporters: []Class{ClassAgent, ClassOperator}, Passes: true,
	Area: func(fp string) string {
		if IsItemProject(fp) {
			return "lane"
		}
		return ""
	},
	Say: func(fp, reason string) (title, goal, accept string, ok bool) {
		says, command, ok := LaneCure(fp, reason)
		return fmt.Sprintf("the loop of %s is down: %s", fp, says),
			fmt.Sprintf("Run `%s`. `ultron lane service status %s` shows the state, the whole reason and the log.", command, fp),
			"`ultron doctor --lanes` exits 0. This item closes by itself when the loop works again.", ok
	},
	Class: "protected", Priority: 0}

// Untouched says whether nobody works on an item yet, so that the brain may
// close one whose signal passed.
func (s ItemState) Untouched() bool {
	return slices.Contains([]ItemState{ItemProposed, ItemBacklog, ItemReady}, s)
}

// passes says whether it was filed for a signal that ends by itself.
func (it Item) passes() bool {
	if it.Source == nil || it.Source.Kind != SignalSourceKind {
		return false
	}
	return slices.ContainsFunc(SignalRules, func(r SignalRule) bool {
		return r.Passes && len(it.Source.ExternalID) > len(r.Kind) && it.Source.ExternalID[:len(r.Kind)+1] == r.Kind+":"
	})
}
