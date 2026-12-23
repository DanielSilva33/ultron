package domain

import (
	"fmt"
	"strings"
)

// SignalLive: the newest send of a project of the lane did not prove itself
// on the site. The fingerprint is that project's slug.
const SignalLive = "live-failed"

// What the executor found, by the verdict it wrote.
const (
	LiveCheckFailed  = "check-failed"
	LiveNeverArrived = "never-arrived"
	LiveUnchecked    = "unchecked"
	LiveHostBlocks   = "host-blocks"
	LiveNoAnswer     = "no-answer"
	LiveAsksTooMuch  = "asks-too-much"
)

// liveShort is how much of the commit an item names.
const liveShort = 12

// LiveReason is the signal's reason for a verdict on a commit.
func LiveReason(code, commit string) string { return fmt.Sprintf("%s %.*s", code, liveShort, commit) }

// LiveFault is what a send with this reason says of itself. ok is false for a
// code nobody knows and for what is no commit.
func LiveFault(reason string) (says string, ok bool) {
	code, commit, _ := strings.Cut(reason, " ")
	if len(commit) != liveShort || !shaRE.MatchString(commit+strings.Repeat("0", 40-liveShort)) {
		return "", false
	}
	says, ok = map[string]string{
		LiveCheckFailed:  "is on the site, and its check failed twice",
		LiveNeverArrived: "did not arrive on the site, or did not stay there",
		LiveUnchecked:    "could not be looked for or checked: whether the site works is not known",
		LiveHostBlocks:   "could not be checked: the host blocks this Mac's checks, which says nothing about the site",
		LiveNoAnswer:     "could not be looked for: the site gave no answer, so it is down or this Mac's way to it is",
		LiveAsksTooMuch:  "is on the site, and its smoke asks too much of it: whether the site works is not known",
	}[code]
	return "commit " + commit + " " + says, ok
}

var liveRule = SignalRule{Kind: SignalLive, Threshold: 1, Reporters: laneRule.Reporters, Passes: true, Area: laneRule.Area,
	Say: func(fp, reason string) (title, goal, accept string, ok bool) {
		says, ok := LiveFault(reason)
		return fmt.Sprintf("the last send of %s: %s", fp, says),
			fmt.Sprintf("The next sends of %[1]s are held. `ultron lane status %[1]s` shows what was seen and names the log. `ultron lane live %[1]s` looks again; `ultron lane publish %[1]s` sends what waits anyway.", fp),
			"`ultron doctor --lanes` says nothing of its site. This item closes by itself when a send passes, or when lane.json has no `live` block for the project.", ok
	},
	Class: "protected", Priority: 0}
