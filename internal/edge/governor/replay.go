package governor

import (
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// History is what the brain recorded, for a replay. A source that could
// not be read is left out: the starts that need it are allowed and counted
// as unknown.
type History struct {
	// Runs reach back before the period, or its first starts see no agent.
	Runs []api.AgentRun
	// Inherited are the runs whose start the brain calls copied from another
	// run of their session (service/runstart). nil: not read, none left out.
	Inherited []string
	// Steps is the plan meter per window length in minutes, oldest first.
	Steps map[int][]api.MeterStep
	// Items holds the journal of each item a run names, oldest event first;
	// empty for an item that has no row.
	Items map[string][]api.ItemEvent
	// Projects have items; the item rule skips the others. nil: not read,
	// and no project is skipped.
	Projects []string
	Halt     *Halt // the switch as it is now: a past halt leaves no record
	// LiveWindow: an open run unseen for longer is not live.
	LiveWindow time.Duration
}

// Refusal is one recorded start a rule would have refused.
type Refusal struct {
	At      time.Time `json:"at"`
	Run     string    `json:"run"`
	Agent   string    `json:"agent"`
	Item    string    `json:"item,omitempty"`
	Message string    `json:"message"`
}

// RuleReplay.Unknown counts the starts allowed because the fact is missing.
type RuleReplay struct {
	Rule     Rule      `json:"rule"`
	Refusals []Refusal `json:"refusals"`
	Unknown  int       `json:"unknown"`
}

type ReplayResult struct {
	Starts int `json:"starts"`
	// Inherited counts the starts left out: a backfill dated them by a line
	// copied from another run, and a wrong time makes every rule's answer
	// wrong. Agents that really started together are judged.
	Inherited int          `json:"inherited_starts"`
	Refused   int          `json:"refused"` // by at least one rule
	Rules     []RuleReplay `json:"rules"`   // in the order of AllRules
	// NoRow counts the item refusals of an item the brain has no row for.
	NoRow int `json:"item_no_row"`
	// Named counts the starts whose run carries an item: that the
	// description named it is assumed.
	Named int `json:"item_assumed_named"`
}

// Replay asks Decide about every subagent start in [since, until), with
// every rule in deny mode. An inherited start is neither judged nor counted
// as live for the others. Each start is judged alone, after the ones before
// it (by time, then id), as the hook's ledger does in a burst: one that
// would have been refused still counts as live for the next.
func Replay(h History, rules Rules, since, until time.Time) ReplayResult {
	rules.Modes = map[Rule]Mode{}
	for _, r := range AllRules {
		rules.Modes[r] = ModeDeny
	}
	runs := slices.DeleteFunc(slices.Clone(h.Runs), func(r api.AgentRun) bool { return r.Kind != "subagent" })
	slices.SortFunc(runs, func(a, b api.AgentRun) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	inherited := map[string]bool{}
	for _, id := range h.Inherited {
		inherited[id] = true
	}
	out := ReplayResult{Rules: make([]RuleReplay, len(AllRules))}
	at := map[Rule]*RuleReplay{}
	for i, r := range AllRules {
		out.Rules[i] = RuleReplay{Rule: r, Refusals: []Refusal{}}
		at[r] = &out.Rules[i]
	}
	for i, run := range runs {
		t := run.StartedAt
		if t.Before(since) || !t.Before(until) {
			continue
		}
		out.Starts++
		if inherited[run.ID] {
			out.Inherited++
			continue
		}
		ev := Event{Tool: "Agent", SubagentType: run.Agent, Project: run.ProjectSlug}
		st := &State{Meter: &Meter{SampledAt: t}, Board: &Board{Projects: h.Projects}}
		if h.Projects == nil {
			st.Board.Projects = []string{run.ProjectSlug}
		}
		if h.Halt != nil && !h.Halt.At.IsZero() && !t.Before(h.Halt.At) {
			st.Halt = h.Halt
		} else {
			at[RuleHalt].Unknown++
		}
		for rule, minutes := range map[Rule]int{RuleFiveHour: FiveHours, RuleSevenDay: SevenDays} {
			if w, ok := windowAt(h.Steps[minutes], minutes, t); ok {
				st.Meter.Windows = append(st.Meter.Windows, w)
			} else {
				at[rule].Unknown++
			}
		}
		for _, o := range runs[:i] {
			if !inherited[o.ID] && liveAt(o, t, h.LiveWindow) {
				st.Board.Agents = append(st.Board.Agents, Agent{ID: o.ID})
			}
		}
		for id, evs := range h.Items {
			if workedAt(evs, t) {
				st.Board.Items = append(st.Board.Items, id)
			}
		}
		item, noRow := "", false
		if run.Item != nil {
			item = *run.Item
			ev.Description = "| " + item
			out.Named++
			evs, ok := h.Items[item]
			if !ok {
				at[RuleItem].Unknown++
				st.Board.Items = append(st.Board.Items, item)
			}
			noRow = ok && len(evs) == 0
		}
		d := Decide(ev, st, rules, t)
		for _, f := range d.Findings {
			r := at[f.Rule]
			r.Refusals = append(r.Refusals, Refusal{At: t, Run: run.ID, Agent: run.Agent, Item: item, Message: f.Message})
			if f.Rule == RuleItem && noRow {
				out.NoRow++
			}
		}
		if len(d.Findings) > 0 {
			out.Refused++
		}
	}
	return out
}

// windowAt is the last reading at or before t, unless its window has reset
// since. Between two windows nothing is known.
func windowAt(steps []api.MeterStep, minutes int, t time.Time) (Window, bool) {
	i, _ := slices.BinarySearchFunc(steps, t, func(s api.MeterStep, t time.Time) int {
		if s.To.After(t) {
			return 1
		}
		return -1
	})
	var s api.MeterStep
	var pct float64
	switch {
	case i < len(steps) && !steps[i].From.After(t):
		s, pct = steps[i], steps[i].FromPct
	case i > 0:
		s, pct = steps[i-1], steps[i-1].ToPct
	default:
		return Window{}, false
	}
	return Window{Minutes: minutes, Utilization: pct, ResetsAt: &s.Window}, s.Window.After(t)
}

func liveAt(r api.AgentRun, t time.Time, window time.Duration) bool {
	return (r.EndedAt == nil || r.EndedAt.After(t)) && !r.LastSeen.Add(window).Before(t)
}

// workedAt folds an item's journal into "in one of workedStates". A block
// counts from any state; lifting it gives a claimed item back to the queue
// and leaves one past its claim where it was.
func workedAt(evs []api.ItemEvent, t time.Time) bool {
	claimed, past, blocked := false, false, false
	for _, e := range evs {
		if e.At.After(t) {
			break
		}
		switch domain.ItemOp(e.Op) {
		case domain.OpClaim:
			claimed, past, blocked = true, false, false
		case domain.OpReview, domain.OpLand, domain.OpWatch:
			past = true
		case domain.OpBlock:
			blocked = true
		case domain.OpUnblock:
			claimed, blocked = claimed && past, false
		case domain.OpSet, domain.OpGit, domain.OpRenew, domain.OpGrant, domain.OpRevoke:
		default:
			claimed, past, blocked = false, false, false
		}
	}
	return claimed || blocked
}
