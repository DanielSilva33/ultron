package governor

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func replayRun(id, item string, start, end int) api.AgentRun {
	r := api.AgentRun{ID: id, Kind: "subagent", Agent: "backend-dev", StartedAt: *at(time.Duration(start) * time.Minute)}
	if item != "" {
		r.Item = &item
	}
	if end > 0 {
		r.EndedAt = at(time.Duration(end) * time.Minute)
		r.LastSeen = *r.EndedAt
	} else {
		r.LastSeen = r.StartedAt
	}
	return r
}

func minute(m int) time.Time { return *at(time.Duration(m) * time.Minute) }

func claimed(from int, more ...api.ItemEvent) []api.ItemEvent {
	return append([]api.ItemEvent{{Op: "add", At: minute(-600)}, {Op: "claim", At: minute(from)}}, more...)
}

func step(from, to int, a, b float64, reset int) api.MeterStep {
	return api.MeterStep{From: minute(from), To: minute(to), FromPct: a, ToPct: b, Window: minute(reset)}
}

// refusedBy renders "rule:run,run" for every rule that refused.
func refusedBy(r ReplayResult) string {
	var out []string
	for _, rr := range r.Rules {
		var ids []string
		for _, f := range rr.Refusals {
			ids = append(ids, f.Run)
		}
		if len(ids) > 0 {
			out = append(out, string(rr.Rule)+":"+strings.Join(ids, ","))
		}
	}
	return strings.Join(out, " ")
}

func unknown(r ReplayResult) string {
	var out []string
	for _, rr := range r.Rules {
		out = append(out, fmt.Sprint(rr.Unknown))
	}
	return strings.Join(out, " ")
}

// Fixtures with a known answer per rule; the period is minutes [0, 600).
func TestReplayPerRule(t *testing.T) {
	low := map[int][]api.MeterStep{
		FiveHours: {step(-10, 900, 10, 10, 1000)},
		SevenDays: {step(-10, 900, 10, 10, 9000)},
	}
	items := map[string][]api.ItemEvent{"ULT-1": claimed(-60)}
	base := func(runs ...api.AgentRun) History {
		return History{Runs: runs, Steps: low, Items: items, LiveWindow: 30 * time.Minute}
	}
	with := func(h History, f func(*History)) History { f(&h); return h }
	explore := replayRun("x", "", 12, 13)
	explore.Agent = "Explore"
	main := replayRun("m", "", 10, 11)
	main.Kind = "main"
	open := replayRun("a", "ULT-1", 1, 0) // never ended, last seen at minute 1
	for _, c := range []struct {
		name          string
		h             History
		want, unknown string // unknown per rule, in the order of AllRules
	}{
		{"nothing fires", base(replayRun("a", "ULT-1", 10, 11)), "", "1 0 0 0 0"},
		{"only subagent starts in the period", base(main, replayRun("old", "", -5, -4), replayRun("late", "", 600, 601)), "", "0 0 0 0 0"},
		{"halt: from its time on", with(base(replayRun("a", "ULT-1", 10, 11), replayRun("b", "ULT-1", 20, 21)),
			func(h *History) { h.Halt = &Halt{At: minute(20)} }), "halt:b", "1 0 0 0 0"},
		{"halt with no time", with(base(replayRun("a", "ULT-1", 10, 11)), func(h *History) { h.Halt = &Halt{} }), "", "1 0 0 0 0"},
		{"five_hour: the reading of then, not the next one", with(base(replayRun("a", "ULT-1", 10, 11), replayRun("b", "ULT-1", 20, 21), replayRun("c", "ULT-1", 70, 71), replayRun("d", "ULT-1", 100, 101)),
			func(h *History) {
				h.Steps = map[int][]api.MeterStep{SevenDays: low[SevenDays], FiveHours: {step(0, 20, 90, 95, 100), step(20, 60, 95, 97, 100)}}
			}), "five_hour:b,c", "4 1 0 0 0"},
		{"seven_day", with(base(replayRun("a", "ULT-1", 10, 11), replayRun("b", "ULT-1", 20, 21)),
			func(h *History) {
				h.Steps = map[int][]api.MeterStep{FiveHours: low[FiveHours], SevenDays: {step(0, 20, 54, 55, 9000), step(20, 60, 55, 56, 9000)}}
			}), "seven_day:b", "2 0 0 0 0"},
		{"no meter at all", with(base(replayRun("a", "ULT-1", 10, 11)), func(h *History) { h.Steps = nil }), "", "1 1 1 0 0"},
		{"agents: a fourth beside three, one from before the period", base(replayRun("a", "ULT-1", -5, 50), replayRun("b", "ULT-1", 1, 50), replayRun("c", "ULT-1", 2, 50),
			replayRun("d", "ULT-1", 3, 50), replayRun("e", "ULT-1", 50, 51)), "agents:d", "4 0 0 0 0"},
		{"agents: an open run unseen for the live window is gone", base(open, replayRun("b", "ULT-1", 2, 60), replayRun("c", "ULT-1", 3, 60),
			replayRun("d", "ULT-1", 31, 32), replayRun("e", "ULT-1", 32, 33)), "agents:d", "5 0 0 0 0"},
		{"item: no name, no row, not claimed yet, given back", with(base(replayRun("a", "", 10, 11), replayRun("b", "ULT-404", 20, 21), replayRun("c", "ULT-2", 30, 31),
			replayRun("d", "ULT-2", 50, 51), replayRun("e", "ULT-2", 70, 71), explore),
			func(h *History) {
				h.Items = map[string][]api.ItemEvent{"ULT-404": nil, "ULT-2": claimed(40, api.ItemEvent{Op: "set", At: minute(45)}, api.ItemEvent{Op: "review", At: minute(60)}, api.ItemEvent{Op: "done", At: minute(65)})}
			}), "item:a,b,c,e", "6 0 0 0 0"},
		{"item: a review and a fix round, blocked, given back to the queue", with(base(replayRun("a", "ULT-2", 10, 11), replayRun("b", "ULT-2", 20, 21), replayRun("c", "ULT-3", 30, 31), replayRun("d", "ULT-3", 50, 51)),
			func(h *History) {
				h.Items = map[string][]api.ItemEvent{
					"ULT-2": claimed(0, api.ItemEvent{Op: "review", At: minute(5)}, api.ItemEvent{Op: "block", At: minute(12)}, api.ItemEvent{Op: "unblock", At: minute(15)}),
					"ULT-3": claimed(0, api.ItemEvent{Op: "block", At: minute(25)}, api.ItemEvent{Op: "unblock", At: minute(40)})}
			}), "item:d", "4 0 0 0 0"},
		{"item: a project without items", with(base(replayRun("a", "", 10, 11)), func(h *History) { h.Projects = []string{"demo-app"} }), "", "1 0 0 0 0"},
		{"item: its journal could not be read", base(replayRun("a", "ULT-9", 10, 11)), "", "1 0 0 0 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Replay(c.h, deny(), minute(0), minute(600))
			if refusedBy(got) != c.want || unknown(got) != c.unknown {
				t.Fatalf("refused %q unknown %q, want %q and %q", refusedBy(got), unknown(got), c.want, c.unknown)
			}
		})
	}
}

// Agents that started together are a real burst: each counts the ones
// before it, by start and then by id.
func TestReplayJudgesABurst(t *testing.T) {
	later := replayRun("a", "ULT-1", 10, 60)
	later.StartedAt = later.StartedAt.Add(900 * time.Millisecond)
	h := History{LiveWindow: time.Hour, Items: map[string][]api.ItemEvent{"ULT-1": claimed(0)}, Runs: []api.AgentRun{
		later, replayRun("d", "ULT-1", 10, 60), replayRun("c", "ULT-1", 10, 60), replayRun("b", "ULT-1", 10, 60)}}
	r := DefaultRules()
	r.MaxAgents = 2
	got := Replay(h, r, minute(0), minute(600))
	if refusedBy(got) != "agents:d,a" || got.Starts != 4 || got.Inherited != 0 {
		t.Fatalf("%s %+v", refusedBy(got), got)
	}
	if m := got.Rules[3].Refusals; !strings.Contains(m[0].Message, "2 agents are live") || !strings.Contains(m[1].Message, "3 agents are live") {
		t.Errorf("%+v", m)
	}
}

// An inherited start is judged by no rule and fills no slot, alone in its
// second or not. Only the brain's list says which: a main run in the same
// second does not.
func TestReplayLeavesInheritedStartsOut(t *testing.T) {
	main := replayRun("m", "", 10, 60)
	main.Kind = "main"
	h := History{LiveWindow: time.Hour, Items: map[string][]api.ItemEvent{"ULT-1": claimed(0)}, Inherited: []string{"a", "gone"}, Runs: []api.AgentRun{
		main, replayRun("a", "", 10, 60), replayRun("b", "ULT-1", 20, 60), replayRun("c", "ULT-1", 30, 60)}}
	r := DefaultRules()
	r.MaxAgents = 2
	if got := Replay(h, r, minute(0), minute(600)); refusedBy(got) != "" || got.Starts != 3 || got.Inherited != 1 || got.Refused != 0 || got.Rules[0].Unknown != 2 {
		t.Errorf("%s %+v", refusedBy(got), got)
	}
	h.Inherited = nil
	if got := Replay(h, r, minute(0), minute(600)); refusedBy(got) != "agents:c item:a" || got.Inherited != 0 {
		t.Errorf("anchor: %s %+v", refusedBy(got), got)
	}
}

// The mode in the rules does not matter, other numbers do, and a start two
// rules refuse is one refused start.
func TestReplayNumbersAndTotals(t *testing.T) {
	h := History{Runs: []api.AgentRun{replayRun("a", "ULT-1", 10, 40), replayRun("b", "ULT-404", 20, 40)}, LiveWindow: time.Hour,
		Items: map[string][]api.ItemEvent{"ULT-1": claimed(0), "ULT-404": nil}}
	r := DefaultRules()
	r.Modes = map[Rule]Mode{RuleItem: ModeOff}
	got := Replay(h, r, minute(0), minute(600))
	if refusedBy(got) != "item:b" || got.Starts != 2 || got.Refused != 1 || got.NoRow != 1 || got.Named != 2 {
		t.Fatalf("%s %+v", refusedBy(got), got)
	}
	r.MaxAgents = 1
	got = Replay(h, r, minute(0), minute(600))
	if refusedBy(got) != "agents:b item:b" || got.Refused != 1 {
		t.Fatalf("max_agents 1: %s, %d refused", refusedBy(got), got.Refused)
	}
	f := got.Rules[3].Refusals[0]
	if !f.At.Equal(minute(20)) || f.Agent != "backend-dev" || f.Item != "ULT-404" ||
		!strings.Contains(f.Message, "1 agents are live across all projects and hosts and the limit is 1") {
		t.Fatalf("%+v", f)
	}
	if r.Modes[RuleItem] != ModeOff {
		t.Fatal("Replay changed the caller's modes")
	}
}

// A renewed lease and the operator's ok are written on an item someone holds:
// neither ends the claim.
func TestReplayKeepsAClaimThroughNotes(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for _, op := range []domain.ItemOp{domain.OpSet, domain.OpGit, domain.OpRenew, domain.OpGrant, domain.OpRevoke} {
		evs := []api.ItemEvent{{At: t0, Op: string(domain.OpClaim)}, {At: t0.Add(time.Minute), Op: string(op)}}
		if !workedAt(evs, t0.Add(time.Hour)) {
			t.Errorf("%s ended the claim", op)
		}
	}
	if evs := []api.ItemEvent{{At: t0, Op: string(domain.OpClaim)}, {At: t0.Add(time.Minute), Op: string(domain.OpExpire)}}; workedAt(evs, t0.Add(time.Hour)) {
		t.Error("an expired claim still counts")
	}
}
