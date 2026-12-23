package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	readsvc "github.com/DanielSilva33/ultron/internal/service/read"
)

// replayMargin is how far before the period runs are read: an agent that
// started earlier is not counted as live.
const replayMargin = 24 * time.Hour

// governorReplay prints what each rule would have refused among the
// recorded subagent starts. It reads, and changes nothing.
func governorReplay(home string, args []string, now time.Time, out io.Writer) error {
	hc, err := config.LoadHook(home)
	if err != nil {
		return err
	}
	g := config.Governor{}
	if hc.Governor != nil {
		g = *hc.Governor
	}
	fl := flag.NewFlagSet("governor replay", flag.ContinueOnError)
	brain := brainFlag(fl)
	since := fl.String("since", "1d", "how far back (36h, 7d)")
	asJSON := fl.Bool("json", false, "print the result as JSON")
	fl.Func("set", "try another number: hold_5h=80, hold_7d=60 or max_agents=2 (repeatable; the config keeps its own)", g.Set)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() != 0 {
		return errors.New(governorUsage)
	}
	age, err := parseAge(*since)
	if err != nil {
		return fmt.Errorf("--since %q: want a positive duration like 7d or 36h", *since)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	from := now.Add(-age)
	h, warns, err := replayHistory(ctx, &brainclient.Client{BaseURL: *brain, Token: tok}, from)
	if err != nil {
		return err
	}
	h.Halt = governor.ReadHalt(home)
	rules := governorRules(&g)
	res := governor.Replay(h, rules, from, now)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Since     time.Time `json:"since"`
			Until     time.Time `json:"until"`
			MaxAgents int       `json:"max_agents"`
			Hold5h    float64   `json:"hold_5h"`
			Hold7d    float64   `json:"hold_7d"`
			NotRead   []string  `json:"not_read"`
			governor.ReplayResult
		}{from.UTC(), now.UTC(), rules.MaxAgents, rules.Hold5h, rules.Hold7d, append([]string{}, warns...), res})
	}
	printReplay(out, res, rules, from, now, warns)
	return nil
}

// replayHistory reads the runs, the copied starts, both meters and the journal of every item
// a run names. Only the runs are needed: what else fails is a warning.
func replayHistory(ctx context.Context, c *brainclient.Client, from time.Time) (h governor.History, warns []string, err error) {
	h = governor.History{Steps: map[int][]api.MeterStep{}, Items: map[string][]api.ItemEvent{}, LiveWindow: readsvc.LiveWindow}
	if h.Runs, err = c.RunsSince(ctx, from.Add(-replayMargin)); err != nil {
		return h, nil, err
	}
	switch st, err := c.RunStarts(ctx); {
	case err != nil:
		warns = append(warns, fmt.Sprintf("the copied starts: %v, so every start is judged", err))
	case st.Inherited == nil:
		warns = append(warns, "the copied starts: the brain is older and lists none, so every start is judged")
	default:
		h.Inherited = st.Inherited
	}
	for _, m := range []struct {
		minutes int
		read    func(context.Context) (api.MeterSteps, error)
	}{{governor.FiveHours, c.MeterSteps}, {governor.SevenDays, c.WeekSteps}} {
		if ms, err := m.read(ctx); err != nil {
			warns = append(warns, fmt.Sprintf("the %d-minute meter: %v", m.minutes, err))
		} else {
			h.Steps[m.minutes] = ms.Steps
		}
	}
	if its, _, err := c.Items(ctx, brainclient.ItemsQuery{}); err != nil {
		warns = append(warns, fmt.Sprintf("the projects with items: %v", err))
	} else {
		h.Projects = append([]string{}, governor.Projects(its)...)
	}
	tried := map[string]bool{}
	for _, r := range h.Runs {
		if r.Kind != "subagent" || r.Item == nil || tried[*r.Item] || r.StartedAt.Before(from) {
			continue
		}
		tried[*r.Item] = true
		it, err := c.Item(ctx, *r.Item)
		var se *brainclient.StatusError
		switch {
		case err == nil:
			h.Items[*r.Item] = it.Events
		case errors.As(err, &se) && se.Status == http.StatusNotFound:
			h.Items[*r.Item] = nil
		default:
			warns = append(warns, fmt.Sprintf("item %s: %v", *r.Item, err))
		}
	}
	return h, warns, nil
}

func printReplay(out io.Writer, r governor.ReplayResult, rules governor.Rules, from, to time.Time, warns []string) {
	fmt.Fprintf(out, "%d agents started from %s to %s (%s); at least one rule would have refused %d\n",
		r.Starts, stamp(from), stamp(to), to.Local().Format("MST"), r.Refused)
	judged := r.Starts - r.Inherited
	if r.Inherited > 0 {
		fmt.Fprintf(out, "WARNING: %d of them hold a start time copied from another run of their session (an older backfill), so when they started is not known. They are left out: not judged, and not counted as live for the other %d. \"ultron backfill --starts\" repairs those whose own events tell their start; then replay again.\n", r.Inherited, judged)
	}
	fmt.Fprintln(out, governorLine(rules))
	fmt.Fprintln(out, "Every rule is judged as if it were in deny.")
	off := map[governor.Rule]bool{governor.RuleFiveHour: rules.Hold5h == 0, governor.RuleSevenDay: rules.Hold7d == 0, governor.RuleAgents: rules.MaxAgents == 0}
	for _, rr := range r.Rules {
		note := ""
		if off[rr.Rule] {
			note = " (it has no number, which turns it off)"
		}
		fmt.Fprintf(out, "\n%s: %d of %d%s\n", rr.Rule, len(rr.Refusals), judged, note)
		for _, f := range rr.Refusals {
			fmt.Fprintf(out, "  %s  %s  %s  %s\n", f.At.Local().Format("2006-01-02 15:04:05"), f.Agent, or(f.Item, "-"), f.Message)
		}
	}
	fmt.Fprintln(out, "\nWhat the history cannot tell (unknown = allowed):")
	why := map[governor.Rule]string{
		governor.RuleHalt:     "no halt is known for then; only the current one leaves a record",
		governor.RuleFiveHour: "no reading of the window at that time",
		governor.RuleSevenDay: "no reading of the window at that time",
		governor.RuleItem:     "the item's journal could not be read",
	}
	for _, rr := range r.Rules {
		if rr.Unknown > 0 {
			fmt.Fprintf(out, "  %s: %d starts, %s\n", rr.Rule, rr.Unknown, why[rr.Rule])
		}
	}
	fmt.Fprintf(out, "  item: %d starts carry an item; that the description named it is assumed. %d refusals are for an item with no row in the brain. The number of items being worked on in a sentence counts only the items these runs name.\n", r.Named, r.NoRow)
	fmt.Fprintf(out, "  agents: a finished agent woken by a message counts as live through its pause; one that started over %s before the period is not counted.\n", replayMargin)
	fmt.Fprintln(out, "  Each start is judged alone: a refused one still counts as live for the next. Messages that woke an agent, and calls refused at the time, are not recorded as starts.")
	for _, w := range warns {
		fmt.Fprintln(out, "  not read:", w)
	}
}
