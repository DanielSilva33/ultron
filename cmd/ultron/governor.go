package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/limits"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	readsvc "github.com/DanielSilva33/ultron/internal/service/read"
)

// governorWriter is the edge agent's half of the governor: it keeps the
// state file the hook decides on.
func governorWriter(home, brainURL string) *governor.Writer {
	return &governor.Writer{
		Path:  governor.StatePath(home),
		Brain: governorBrain(home, brainURL),
		Meter: func() *governor.Meter { return governorMeter(home) },
	}
}

// governorBrain reads runs and items with the agent token: the edge token
// holds no read capability, on purpose.
func governorBrain(home, url string) func() governor.Reads {
	hc := &http.Client{Timeout: 3 * time.Second}
	return func() governor.Reads {
		if brainclient.CheckURL(url) != nil {
			return nil
		}
		tok, err := config.ReadSecret(agentTokenFile(home))
		if err != nil || strings.TrimSpace(tok) == "" {
			return nil
		}
		return &brainclient.Client{BaseURL: url, Token: tok, HTTP: hc}
	}
}

// governorMeter reads the Anthropic plan's limit files on this host and
// keeps the newest reading; nil when there is none.
func governorMeter(home string) *governor.Meter {
	u, err := config.LoadUser(home)
	if err != nil {
		return nil
	}
	srcs, _ := u.LimitSources(home) // a bad source is left out, the good ones still read
	var out *governor.Meter
	for _, s := range srcs {
		if s.Meter != domain.MeterAnthropicPlan {
			continue
		}
		rd, err := limits.ReadSource(limits.Source{Path: s.Path, Shape: s.Shape, Meter: s.Meter})
		if err != nil || len(rd.Windows) == 0 || (out != nil && !rd.SampledAt.After(out.SampledAt)) {
			continue
		}
		m := &governor.Meter{SampledAt: rd.SampledAt.UTC()}
		for _, w := range rd.Windows {
			gw := governor.Window{Minutes: w.Minutes, Utilization: w.Utilization}
			if at, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil {
				gw.ResetsAt = &at
			}
			m.Windows = append(m.Windows, gw)
		}
		out = m
	}
	return out
}

// governorRules lays the config block over the defaults. A rule the block
// does not name keeps its default mode: observe, and deny for halt.
func governorRules(g *config.Governor) governor.Rules {
	r := governor.DefaultRules()
	if g == nil {
		return r
	}
	if g.MaxAgents != nil {
		r.MaxAgents = *g.MaxAgents
	}
	if g.Hold5h != nil {
		r.Hold5h = *g.Hold5h
	}
	if g.Hold7d != nil {
		r.Hold7d = *g.Hold7d
	}
	r.Modes = map[governor.Rule]governor.Mode{}
	for rule, mode := range g.Rules {
		r.Modes[governor.Rule(rule)] = governor.Mode(mode)
	}
	return r
}

// governorTypos names what the hook ignores because it does not know it: a rule that does not exist, or a mode that is not one of three.
func governorTypos(g *config.Governor) []string {
	if g == nil {
		return nil
	}
	var out []string
	for rule, mode := range g.Rules {
		switch {
		case !slices.Contains(governor.AllRules, governor.Rule(rule)):
			out = append(out, fmt.Sprintf("governor.rules.%s: no such rule, so it switches nothing (rules: %s)", rule, ruleNames()))
		case !slices.Contains(governor.Modes, governor.Mode(mode)):
			out = append(out, fmt.Sprintf("governor.rules.%s: unknown mode %q, read as %s (want off, observe or deny)", rule, mode, governor.DefaultMode(governor.Rule(rule))))
		}
	}
	sort.Strings(out)
	return out
}

// governorLowHolds warns on a hold that reads like a fraction: 0.95 is a
// valid percentage that is reached at once.
func governorLowHolds(r governor.Rules) []string {
	var out []string
	for _, h := range []struct {
		key string
		v   float64
	}{{"hold_5h", r.Hold5h}, {"hold_7d", r.Hold7d}} {
		if h.v > 0 && h.v < 10 {
			out = append(out, fmt.Sprintf("warning: governor.%s is %g%%, which is reached almost at once: it is a percentage (95), not a fraction (0.95)", h.key, h.v))
		}
	}
	return out
}

func ruleNames() string {
	names := make([]string, len(governor.AllRules))
	for i, r := range governor.AllRules {
		names[i] = string(r)
	}
	return strings.Join(names, ", ")
}

// governorLine is the rules as one line: numbers, then each rule's mode.
// A rule with no number is off, whatever its mode says.
func governorLine(r governor.Rules) string {
	num := func(set bool, rule governor.Rule, v string) string {
		if !set {
			return fmt.Sprintf("none (rule %s is off)", rule)
		}
		return v
	}
	s := fmt.Sprintf("governor: max_agents %s, hold_5h %s, hold_7d %s;",
		num(r.MaxAgents > 0, governor.RuleAgents, fmt.Sprint(r.MaxAgents)),
		num(r.Hold5h > 0, governor.RuleFiveHour, fmt.Sprintf("%g%%", r.Hold5h)),
		num(r.Hold7d > 0, governor.RuleSevenDay, fmt.Sprintf("%g%%", r.Hold7d)))
	for _, rule := range governor.AllRules {
		s += fmt.Sprintf(" %s=%s", rule, r.Mode(rule))
	}
	return s
}

const governorUsage = "usage: ultron governor status | replay [--since D] [--set RULE=VALUE]... [--json] [--brain URL]"

func governorMain(args []string) error {
	if len(args) == 0 || args[0] != "replay" && (args[0] != "status" || len(args) != 1) {
		return errors.New(governorUsage)
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	if args[0] == "replay" {
		return governorReplay(home, args[1:], time.Now(), os.Stdout)
	}
	hc, err := config.LoadHook(home)
	if err != nil {
		return err
	}
	governorStatus(home, governorRules(hc.Governor), time.Now(), os.Stdout)
	return nil
}

// liveAgents names who fills the places the agents rule counts: they may
// belong to another session, or to one that is gone.
func liveAgents(out io.Writer, b *governor.Board, now time.Time) {
	if b == nil || len(b.Agents) == 0 {
		return
	}
	for _, a := range b.Agents {
		fmt.Fprintf(out, "  live: %s (%s), started %s ago\n", a.ID, or(a.Item, "no item"), now.Sub(a.StartedAt).Round(time.Second))
	}
	fmt.Fprintf(out, "  Every project and host counts. An agent that died without its stop event keeps its place until it has been silent for %.0f minutes.\n", readsvc.LiveWindow.Minutes())
}

// governorStatus prints what the hook would read right now: the state and
// its age, the rules, what a spawn would be told, and the last day's log.
func governorStatus(home string, rules governor.Rules, now time.Time, out io.Writer) {
	st, fail := governor.Load(governor.StatePath(home), now)
	switch {
	case st == nil:
		fmt.Fprintf(out, "state: %s, so only a halt holds a spawn\n", fail)
	case fail != "":
		fmt.Fprintf(out, "state: %s (written %s ago), so only a halt holds a spawn\n", fail, now.Sub(st.WrittenAt).Round(time.Second))
	default:
		fmt.Fprintf(out, "state: fresh, written %s ago\n", now.Sub(st.WrittenAt).Round(time.Second))
	}
	if st != nil {
		meter := "none read"
		if st.Meter != nil {
			meter = ""
			for _, w := range st.Meter.Windows {
				reset := "no reset time"
				if w.ResetsAt != nil {
					reset = "resets " + w.ResetsAt.UTC().Format("2006-01-02 15:04Z")
				}
				// With no usable state no reading holds: the line above says so.
				if why := st.Meter.Unused(w, now); fail == "" && why != "" {
					reset += "; not used: " + why
				} else if fail == "" && st.Meter.Old(now) {
					reset = "old reading, holds until " + w.ResetsAt.UTC().Format("2006-01-02 15:04Z")
				}
				meter += fmt.Sprintf("%dm at %g%% (%s); ", w.Minutes, w.Utilization, reset)
			}
			meter += "sampled " + now.Sub(st.Meter.SampledAt).Round(time.Second).String() + " ago"
		}
		fmt.Fprintln(out, "meter:", meter)
		board := "unknown (the brain could not be asked)"
		if st.Board != nil {
			board = fmt.Sprintf("%d live agents, %d items being worked on", len(st.Board.Agents), len(st.Board.Items))
		}
		fmt.Fprintln(out, "board:", board)
		liveAgents(out, st.Board, now)
	}
	haltLine := "no"
	halt := governor.ReadHalt(home)
	if halt != nil {
		haltLine = fmt.Sprintf("since %s (%s)", halt.At.UTC().Format(time.RFC3339), or(halt.Reason, "no reason given"))
	}
	fmt.Fprintln(out, "halt:", haltLine)
	if halt != nil {
		fmt.Fprint(out, haltScope)
	}
	fmt.Fprintln(out, governorLine(rules))

	// Not Check, which would note a spawn. The item rule depends on the
	// call: an exempt agent leaves it out.
	if fail != "" {
		st = &governor.State{}
	} else {
		st.Recent = governor.RecentSpawns(home, now)
	}
	st.Halt = halt
	d := governor.Decide(governor.Event{Tool: "Agent", SubagentType: rules.ItemExempt[0]}, st, rules, now)
	if len(d.Findings) == 0 {
		fmt.Fprintln(out, "now: an Agent call for a claimed item would start")
	}
	for _, f := range d.Findings {
		verb := "would be logged and allowed (observe)"
		if f.Mode == governor.ModeDeny {
			verb = "would be refused"
		}
		fmt.Fprintf(out, "now: an Agent call %s: %s\n", verb, f.Message)
	}

	counts := map[string]map[string]int{"refused": {}, "observed": {}, "fail-open": {}}
	for _, e := range governor.ReadLog(governor.LogPath(home), now.Add(-24*time.Hour)) {
		if e.Fail != "" {
			counts["fail-open"][e.Fail]++
		}
		switch {
		case e.Rule == "":
		case e.Mode == governor.ModeDeny:
			counts["refused"][string(e.Rule)]++
		default:
			counts["observed"][string(e.Rule)]++
		}
	}
	for _, kind := range []string{"refused", "observed", "fail-open"} {
		total, parts := 0, []string{}
		for _, key := range slices.Sorted(maps.Keys(counts[kind])) {
			total += counts[kind][key]
			parts = append(parts, fmt.Sprintf("%s %d", key, counts[kind][key]))
		}
		line := fmt.Sprintf("last 24h %s: %d", kind, total)
		if total > 0 {
			line += " (" + strings.Join(parts, ", ") + ")"
		}
		fmt.Fprintln(out, line)
	}
}
