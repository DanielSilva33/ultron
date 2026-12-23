package governor

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/ident"
)

type Rule string

// Rules, in the order they are checked: the widest stop first.
const (
	RuleHalt     Rule = "halt"
	RuleFiveHour Rule = "five_hour"
	RuleSevenDay Rule = "seven_day"
	RuleAgents   Rule = "agents"
	RuleItem     Rule = "item"
)

var AllRules = []Rule{RuleHalt, RuleFiveHour, RuleSevenDay, RuleAgents, RuleItem}

type Mode string

const (
	ModeOff     Mode = "off"
	ModeObserve Mode = "observe" // allow, and log what would have been refused
	ModeDeny    Mode = "deny"
)

var Modes = []Mode{ModeOff, ModeObserve, ModeDeny}

// Rules are the numbers and the switch of each rule. They come from the
// config: the operator changes them often.
type Rules struct {
	MaxAgents int     // live subagents; 0 turns the rule off
	Hold5h    float64 // percent of the 5-hour window; 0 turns the rule off
	Hold7d    float64 // percent of the 7-day window; 0 turns the rule off
	Modes     map[Rule]Mode
	// ItemExempt are the subagent types that need no item: built-in
	// read-only agents. Every other rule still holds for them.
	ItemExempt []string
}

// DefaultRules has no Hold7d: how much of a week to spend is the
// operator's call, so without a number that rule is off.
func DefaultRules() Rules {
	return Rules{MaxAgents: 3, Hold5h: 95,
		ItemExempt: []string{"Explore", "claude-code-guide", "web-fetch", "statusline-setup"}}
}

// Mode is the rule's default for a rule the config does not name, and for
// a value it does not know: a typo changes nothing.
func (r Rules) Mode(rule Rule) Mode {
	switch m := r.Modes[rule]; m {
	case ModeOff, ModeObserve, ModeDeny:
		return m
	}
	return DefaultMode(rule)
}

// DefaultMode is deny for halt, a direct order of the operator, and
// observe for the rules that infer.
func DefaultMode(rule Rule) Mode {
	if rule == RuleHalt {
		return ModeDeny
	}
	return ModeObserve
}

// Event is the part of a PreToolUse payload the rules read.
type Event struct {
	Tool         string
	Description  string // Agent
	SubagentType string // Agent
	To           string // SendMessage
	Project      string // the slug of the session's folder
}

// Finding is one rule that would refuse the spawn, with the sentence the
// agent reads. Mode is observe or deny.
type Finding struct {
	Rule    Rule
	Mode    Mode
	Message string
}

// Decision lists every rule that fired and is not off. Spawn is false for
// an event that starts no agent; such an event has no findings.
type Decision struct {
	Spawn bool
	// Unknown: a message to an agent the state does not know, so whether it
	// wakes one cannot be told. Allowed.
	Unknown bool
	// NoMeter: a meter rule that is on has no usable reading, so it allows.
	NoMeter  bool
	Findings []Finding
}

// Deny is the first finding of a rule in deny mode, or nil: allow.
func (d Decision) Deny() *Finding {
	for i := range d.Findings {
		if d.Findings[i].Mode == ModeDeny {
			return &d.Findings[i]
		}
	}
	return nil
}

// Decide is pure. A nil state, or a section the state lacks, allows.
func Decide(ev Event, st *State, rules Rules, now time.Time) Decision {
	var d Decision
	if st == nil {
		return d
	}
	agent := ev.Tool == "Agent" || ev.Tool == "Task"
	stop := "no agent starts"
	switch {
	case agent:
	case ev.Tool == "SendMessage":
		// A message to a live agent starts nothing. One to a finished agent
		// wakes it with its whole context: a spawn. `to` is an agent id or a
		// name (https://code.claude.com/docs/en/sub-agents "Resume subagents",
		// read 2026-12-22); no hook input ties a name to an id, so a name is
		// unknown, like an id the board does not list.
		is := func(a Agent) bool { return a.ID == ev.To }
		if ev.To == "" || st.Board != nil && slices.ContainsFunc(st.Board.Agents, is) || st.working(ev.To) {
			return d
		}
		if st.Board == nil || !slices.ContainsFunc(st.Board.Done, is) {
			d.Unknown = true
			return d
		}
		stop = "no finished agent is woken"
	default:
		return d
	}
	d.Spawn = true
	add := func(rule Rule, format string, args ...any) {
		if m := rules.Mode(rule); m != ModeOff {
			d.Findings = append(d.Findings, Finding{Rule: rule, Mode: m,
				Message: "Ultron governor (rule " + string(rule) + "): " + fmt.Sprintf(format, args...)})
		}
	}

	if st.Halt != nil {
		since := ""
		if !st.Halt.At.IsZero() {
			since = " since " + stamp(st.Halt.At)
		}
		add(RuleHalt, `Ultron has been halted%s, so %s; stop here, save your state and wait for the operator to run "ultron resume"; do not run it yourself.`,
			since, stop)
	}
	over := func(rule Rule, minutes int, hold float64) (Window, bool) {
		if hold <= 0 || rules.Mode(rule) == ModeOff {
			return Window{}, false
		}
		w, ok := st.window(minutes, now)
		d.NoMeter = d.NoMeter || !ok
		return w, ok && w.Utilization >= hold
	}
	if w, ok := over(RuleFiveHour, FiveHours, rules.Hold5h); ok {
		add(RuleFiveHour, "the 5-hour window is at %s%% and the hold is %s%%, so %s; save your state and try again after %s.",
			pct(w.Utilization), pct(rules.Hold5h), stop, reset(w))
	}
	if w, ok := over(RuleSevenDay, SevenDays, rules.Hold7d); ok {
		add(RuleSevenDay, "the 7-day window is at %s%% and the hold is %s%%, so %s; save your state and stop until %s, or until the operator raises governor.hold_7d.",
			pct(w.Utilization), pct(rules.Hold7d), stop, reset(w))
	}
	if st.Board != nil && rules.MaxAgents > 0 {
		live, starting := len(st.Board.Agents), st.Board.Starting(st.Recent, now)
		if live+starting >= rules.MaxAgents {
			more := ""
			if starting > 0 {
				more = fmt.Sprintf(" and %d are starting,", starting)
			}
			add(RuleAgents, "%d agents are live across all projects and hosts%s and the limit is %d, so %s; wait for one to finish (it may be another session's), then try again.",
				live, more, rules.MaxAgents, stop)
		}
	}
	// Work in a project the brain has no items of names none.
	if agent && st.Board.hasItems(ev.Project) && !slices.Contains(rules.ItemExempt, ev.SubagentType) {
		item, _ := ident.AgentItem(ev.Description)
		switch {
		case item == "":
			add(RuleItem, `this agent's description names no item, so it does not start; end the description with "| <ITEM>", the id of an item you claimed.`)
		case !slices.Contains(st.Board.Items, item):
			add(RuleItem, `%s is not claimed (%d items are being worked on and it is not one of them), so no agent starts on it; once it is in "ready", run "ultron item claim %s", then try again.`,
				item, len(st.Board.Items), item)
		}
	}
	return d
}

func (b *Board) hasItems(project string) bool {
	return b != nil && slices.ContainsFunc(b.Projects, func(p string) bool { return strings.EqualFold(p, project) })
}

// window is the reading of one window, unless it says nothing about now. A
// reset time that cannot be right is left out: a refusal would repeat it.
func (s *State) window(minutes int, now time.Time) (Window, bool) {
	if s.Meter == nil {
		return Window{}, false
	}
	for _, w := range s.Meter.Windows {
		if w.Minutes == minutes {
			ok := s.Meter.Unused(w, now) == ""
			if s.Meter.noReset(w) {
				w.ResetsAt = nil
			}
			return w, ok
		}
	}
	return Window{}, false
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04Z") }

func reset(w Window) string {
	if w.ResetsAt == nil {
		return "the window resets"
	}
	return "the reset at " + stamp(*w.ResetsAt)
}

// pct prints a percentage with at most one decimal: 95, 96.5.
func pct(v float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
}
