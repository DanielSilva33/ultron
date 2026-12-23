package domain

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// A signal is one recurring fact code observed: a doctor check that
// fails, a red gate on main. A rule turns it into a proposed item. The item's
// text comes from the rule and an allowlisted token, never from the event.

// ProtectedAreas is where nothing changes without the operator.
var ProtectedAreas = []string{"guards", "limits", "autonomy", "tokens", "gate", "hook", "recovery", "policy"}

// SelfFileDeny is the areas a signal never files an item for: the protected
// ones, by construction.
var SelfFileDeny = ProtectedAreas

const (
	// SelfFiledOpenMax bounds the open signal-born items of one project.
	SelfFiledOpenMax = 5
	// A rule is judged on its last SignalKillWindow closed items, once it
	// has SignalKillMin of them: under half landed without rework (no red
	// gate, no verdict that asked for changes) turns it off.
	SignalKillWindow = 20
	SignalKillMin    = 10

	SignalSourceKind   = "signal"
	signalEvidenceMax  = 20
	signalChannel      = "signal"
	SignalRuleOffToken = "rule-off"
)

// Why an observation filed nothing.
const (
	HeldThreshold = "threshold" // seen fewer times than the rule asks
	HeldOpen      = "open"      // its item is still open: only counted
	HeldDropped   = "dropped"   // the operator dropped its item
	HeldProtected = "protected" // its area is on the deny list
	HeldCap       = "cap"       // the project is at SelfFiledOpenMax
	HeldRuleOff   = "rule-off"  // the kill rule turned the rule off
	HeldQuota     = "quota"     // an agent or the edge reported it, and its class is at its daily proposals
)

var (
	ErrSignalInvalid   = errors.New("signal: invalid")
	ErrSignalForbidden = errors.New("signal: forbidden")

	evidenceRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	gateTokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,79}$`)
)

// SignalRule is one row of the rule table: kind → threshold → template.
type SignalRule struct {
	Kind      string
	Threshold int64
	// Reporters are the token classes that may report the kind through the
	// route. Empty: only code inside the brain raises it.
	Reporters []Class
	// Area names what a fingerprint concerns; "" is a fingerprint off the
	// allowlist.
	Area                func(fingerprint string) string
	Title, Goal, Accept string // each takes the fingerprint once
	Class               string
	Checks              []string
	Priority            int
	// Say makes the three texts instead, from a reason on its allowlist.
	Say func(fingerprint, reason string) (title, goal, accept string, ok bool)
	// Passes: the fact ends by itself, and its reporter says when. The brain
	// then closes the item, and how it was closed judges nothing.
	Passes bool
}

// The doctor checks that can become an item, and the area each one guards.
var doctorAreas = map[string]string{
	"healthz": "brain", "config": "config", "memory": "memory",
	"items":  "recovery", // the journal is what a restore is judged by
	"limits": "limits", "canary": "hook", "hook-bench": "hook",
	"index": "index", "probe": "search",
}

const (
	SignalDoctor  = "doctor"
	SignalGateRed = "gate-red-main"
	SignalBackup  = "backup-failed"
	// SignalSelfCheck is a doctor check that the agent runs by itself.
	SignalSelfCheck = "self-check-failed"
)

var SignalRules = []SignalRule{
	{Kind: SignalDoctor, Threshold: 1, Reporters: []Class{ClassAgent, ClassOperator},
		Area:   func(fp string) string { return doctorAreas[fp] },
		Title:  "doctor: the %s check fails",
		Goal:   "`ultron doctor --%s` exits non-zero. Find the cause and fix it.",
		Accept: "`ultron doctor --%s` exits 0.",
		Class:  "small", Checks: []string{"check"}, Priority: 1},
	{Kind: SignalGateRed, Threshold: 1,
		Area: func(fp string) string {
			if gateTokenRE.MatchString(fp) {
				return "main"
			}
			return ""
		},
		Title:  "gate red on main: %s",
		Goal:   "The gate on main fails at %s. Make main green again.",
		Accept: "The gate on main is green and %s passes.",
		Class:  "small", Checks: []string{"check"}, Priority: 0},
	laneRule,
	liveRule,
	// A kind of its own: it ends with the next good run, which says nothing
	// of the doctor rule's items, and an item closed so must not judge them.
	{Kind: SignalBackup, Threshold: 1, Reporters: laneRule.Reporters, Passes: true,
		Area: func(fp string) string {
			if fp == "backup" {
				return "backup"
			}
			return ""
		},
		Title:  "the last %s of this Mac failed or is late",
		Goal:   "`ultron doctor` on the Mac says which set of the %s and since when, and the command that shows why.",
		Accept: "The jobs line of `ultron doctor` is green. This item closes by itself after a good %s.",
		Class:  "protected", Priority: 0},
	// Of a kind of its own for the same reason. The item may be on the board
	// of any project, so it is about the Mac and no work for a lane.
	{Kind: SignalSelfCheck, Threshold: 1, Reporters: laneRule.Reporters, Passes: true,
		Area: func(fp string) string {
			if fp == "index" || fp == "probe" {
				return doctorAreas[fp]
			}
			return ""
		},
		Title:  "Ultron on this Mac: the %s check fails",
		Goal:   "`ultron doctor --%s` on the Mac says why. Until it is mended, what the search finds may be old or missing.",
		Accept: "`ultron doctor --%s` exits 0. This item closes by itself after the next good check of the agent.",
		Class:  "protected", Priority: 1},
}

func SignalRuleOf(kind string) (SignalRule, bool) {
	i := slices.IndexFunc(SignalRules, func(r SignalRule) bool { return r.Kind == kind })
	if i < 0 {
		return SignalRule{}, false
	}
	return SignalRules[i], true
}

// SignalObs is one observation, as a caller reports it.
type SignalObs struct {
	Project, Kind, Fingerprint string
	Evidence                   []string // ids of what showed it: a run, a gate result
	Reason                     string   // for a rule with a Say
	Over                       bool     // it passed: for a rule that Passes
}

// Check refuses what would reach a title or a key from outside the allowlist.
func (o SignalObs) Check(by Class, inProcess bool) (SignalRule, error) {
	r, ok := SignalRuleOf(o.Kind)
	switch {
	case !ok:
		return r, fmt.Errorf("%w: no rule for kind %q", ErrSignalInvalid, o.Kind)
	case !inProcess && !slices.Contains(r.Reporters, by):
		return r, fmt.Errorf("%w: a %s signal is not the %s's to report", ErrSignalForbidden, o.Kind, or(string(by), "caller"))
	case !IsItemProject(o.Project):
		return r, fmt.Errorf("%w: project %q", ErrSignalInvalid, o.Project)
	case r.Area(o.Fingerprint) == "":
		return r, fmt.Errorf("%w: fingerprint is not on the %s allowlist", ErrSignalInvalid, o.Kind)
	case o.Over && !r.Passes:
		return r, fmt.Errorf("%w: a %s signal does not end by itself", ErrSignalInvalid, o.Kind)
	case r.Say == nil && o.Reason != "" || r.Say != nil && !o.Over && !r.says(o):
		return r, fmt.Errorf("%w: reason is not on the %s allowlist", ErrSignalInvalid, o.Kind)
	case len(o.Evidence) > signalEvidenceMax:
		return r, fmt.Errorf("%w: over %d evidence ids", ErrSignalInvalid, signalEvidenceMax)
	}
	for _, e := range o.Evidence {
		if !evidenceRE.MatchString(e) {
			return r, fmt.Errorf("%w: evidence takes ids, not text", ErrSignalInvalid)
		}
	}
	return r, nil
}

func (r SignalRule) says(o SignalObs) bool {
	_, _, _, ok := r.Say(o.Fingerprint, o.Reason)
	return ok
}

// Signal is the stored row.
type Signal struct {
	Project, Kind, Fingerprint string
	FirstSeen, LastSeen        time.Time
	Count                      int64
	Evidence                   []string
	OriginTrust                string
	ItemID                     string   // the item it last filed
	PriorItems                 []string // the ones before it
	Held                       string   // why the last observation filed nothing
	Reason                     string   // of the observation in hand; not stored
}

// LeastTrust is the trust of a row one more observation reached: one report
// by an agent, then by the edge, marks it for good.
func LeastTrust(prev, now string) string {
	for _, t := range []string{TrustAgent, TrustEdge} {
		if prev == t || now == t {
			return t
		}
	}
	return or(prev, now)
}

// Waits: the last observation, o, filed nothing for want of room (a cap or
// the day's quota), which another look at it may find.
func (s Signal) Waits(o SignalObs) bool {
	return (s.Held == HeldCap || s.Held == HeldQuota) && len(o.Evidence) > 0 && len(s.Evidence) > 0 &&
		s.Evidence[len(s.Evidence)-1] == o.Evidence[len(o.Evidence)-1]
}

// SignalFacts is what a decision reads of other rows.
type SignalFacts struct {
	ItemState  ItemState // of Signal.ItemID, "" when none
	OpenFiled  int       // open signal-born items of the project
	RuleOff    bool
	Landed, Of int // the rule's last closed items: landed without rework, in all
	// QuotaSpent: the day's proposals of the class that reported it are
	// spent. Agents and the edge have the same caps, each its own count.
	QuotaSpent bool
}

// Decide says whether this observation files an item, and why not. kill is
// set when the rule's record turns it off now.
func (r SignalRule) Decide(s Signal, f SignalFacts) (file bool, held string, kill bool) {
	switch {
	case slices.Contains(SelfFileDeny, r.Area(s.Fingerprint)):
		return false, HeldProtected, false
	case f.ItemState == ItemDropped:
		return false, HeldDropped, false
	case f.ItemState != "" && f.ItemState != ItemDone:
		return false, HeldOpen, false
	case f.ItemState == "" && s.Count < r.Threshold:
		return false, HeldThreshold, false
	case f.RuleOff:
		return false, HeldRuleOff, false
	case !r.Passes && f.Of >= SignalKillMin && 2*f.Landed < f.Of:
		return false, HeldRuleOff, true
	case f.OpenFiled >= SelfFiledOpenMax:
		return false, HeldCap, false
	case (s.OriginTrust == TrustAgent || s.OriginTrust == TrustEdge) && f.QuotaSpent:
		return false, HeldQuota, false
	}
	return true, "", false
}

// Proposal is the item the rule files for s. prior is the closed item the
// signal recurs after, "" for a first one.
func (r SignalRule) Proposal(s Signal, prior string) ItemData {
	sp := func(format string) *string {
		v := fmt.Sprintf(format, s.Fingerprint)
		return &v
	}
	// One key per filing: a closed item keeps its own, so the next one
	// must not land on it.
	n := len(s.PriorItems) + 1
	if prior != "" {
		n++
	}
	d := ItemData{Project: s.Project, Kind: ItemTask, OriginTrust: s.OriginTrust,
		DedupKey: fmt.Sprintf("signal:%s:%s:%d", s.Kind, s.Fingerprint, n),
		ItemFields: ItemFields{Title: sp(r.Title), Goal: sp(r.Goal), Accept: sp(r.Accept),
			Priority: &r.Priority, Class: &r.Class, Checks: &r.Checks,
			Source: &ItemSource{Kind: SignalSourceKind, ExternalID: s.Kind + ":" + s.Fingerprint}}}
	if r.Say != nil {
		title, goal, accept, _ := r.Say(s.Fingerprint, s.Reason)
		d.Title, d.Goal, d.Accept = &title, &goal, &accept
	}
	if prior != "" {
		c := "Seen again after " + prior + " was closed."
		d.Context = &c
	}
	return d
}

// RuleOffNotice is the one item a rule files each time it turns itself off.
// nth counts those times, so a rule the operator turned on again that fails
// again says so in a new item, not on the closed one.
func (r SignalRule) RuleOffNotice(project string, landed, of, nth int) ItemData {
	title := fmt.Sprintf("signal rule %s turned itself off", r.Kind)
	goal := fmt.Sprintf("%d of the last %d items the %s rule filed landed without rework. It files nothing until the operator turns it on again (docs/board.md#signals), and is then judged only on items closed after that. Fix the rule or retire it.", landed, of, r.Kind)
	accept := "The rule is fixed or removed, and the operator decided whether it runs again."
	class, prio := "protected", 1
	key := fmt.Sprintf("%s:%s:%d", SignalRuleOffToken, r.Kind, nth)
	return ItemData{Project: project, Kind: ItemTask, DedupKey: "signal:" + key,
		ItemFields: ItemFields{Title: &title, Goal: &goal, Accept: &accept, Priority: &prio, Class: &class,
			Source: &ItemSource{Kind: SignalSourceKind, ExternalID: key}}}
}

// SignalEvent is the event that files d as the brain.
func SignalEvent(id string, d ItemData, at time.Time) ItemEvent {
	return ItemEvent{ItemID: id, Op: OpPropose, By: PrincipalBrain, Channel: signalChannel, At: at, Data: d}
}

// SignalTx is the item transaction plus the signal rows, so a count, the
// fences and the item it files commit together.
type SignalTx interface {
	ItemTx
	// SignalAt reads the row o counts on.
	SignalAt(ctx context.Context, o SignalObs) (s Signal, ok bool, err error)
	// Observe counts one observation and returns the row.
	Observe(ctx context.Context, o SignalObs, trust string, at time.Time) (Signal, error)
	// Bind records what the observation did: the item it filed ("" keeps
	// the current one) and why it filed none.
	Bind(ctx context.Context, s Signal, itemID, held string) error
	// Release lets go of the item o's signal filed, once it is dropped, so
	// that the next observation files again.
	Release(ctx context.Context, o SignalObs) error
	// OpenFiled counts the project's open signal-born items.
	OpenFiled(ctx context.Context, project string) (int, error)
	// RuleRecord reads the kill rule's input for kind: whether it is off,
	// and of its last SignalKillWindow closed items how many landed
	// without rework. Items closed before the operator last turned the
	// rule on again are not read.
	RuleRecord(ctx context.Context, kind string) (off bool, landed, of int, err error)
	// RuleOff turns kind off and says how many times it has been.
	RuleOff(ctx context.Context, kind string, landed, of int, at time.Time) (nth int, err error)
	// EdgeProposals counts the items filed for the edge's signals since.
	EdgeProposals(ctx context.Context, project string, since time.Time) (perProject, all int, err error)
	// ProjectKnown: a session of the project was ingested, or its board has
	// an item that is more than a proposal.
	ProjectKnown(ctx context.Context, project string) (bool, error)
}
