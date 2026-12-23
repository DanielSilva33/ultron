package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const reportUsage = "usage: ultron report weekly [--project P] [--since D] [--json] [--brain URL]"

// minJudged: under this many settled searches a share says nothing.
const minJudged = 20

// week is the report: what the brain counted, and what only this machine
// knows (the switches and the files left out). weekJSON is what leaves it.
type week struct {
	api.WeekReport
	Window           string // --since as given
	Search           api.SearchSummary
	SearchOn         bool
	TurnsOn          bool
	QuarantinedFiles int
	Probes           []probeDay // of the last 7 days, newest first
	Mirror           mirrorSum  // of the last `doctor --index`
	Rules            []rule
	Line             string
}

func reportMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return reportCmd(home, args, time.Now(), os.Stdout)
}

func reportCmd(home string, args []string, now time.Time, out io.Writer) error {
	if len(args) == 0 || args[0] != "weekly" {
		return errors.New(reportUsage)
	}
	fl := flag.NewFlagSet("report weekly", flag.ContinueOnError)
	brain := brainFlag(fl)
	project := fl.String("project", "", "project slug (default: every project, with the operator token)")
	since := fl.String("since", "7d", "how far back (36h, 7d)")
	asJSON := fl.Bool("json", false, "print the report as JSON")
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() != 0 {
		return errors.New(reportUsage)
	}
	age, err := parseAge(*since)
	if err != nil {
		return fmt.Errorf("--since %q: want a positive duration like 7d or 36h", *since)
	}
	c, err := reportClient(home, *brain, *project, "a report on every project")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	w, err := readWeek(ctx, c, home, strings.ToLower(*project), *since, now.Add(-age), now)
	if err != nil {
		return err
	}
	if *asJSON {
		return w.printJSON(out)
	}
	w.print(out)
	return nil
}

// reportClient reads one project with the agent token and all of them with
// the operator's. It carries no search-log header, so nothing it asks is
// logged as a search.
func reportClient(home, brain, project, verb string) (*brainclient.Client, error) {
	if project != "" {
		return agentClient(home, brain)
	}
	if err := brainclient.CheckURL(brain); err != nil {
		return nil, err
	}
	tok, err := operatorToken(home, verb)
	return &brainclient.Client{BaseURL: brain, Token: tok}, err
}

func agentClient(home, brain string) (*brainclient.Client, error) {
	if err := brainclient.CheckURL(brain); err != nil {
		return nil, err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return nil, fmt.Errorf("token: %w", err)
	}
	return &brainclient.Client{BaseURL: brain, Token: tok}, nil
}

func readWeek(ctx context.Context, c *brainclient.Client, home, project, window string, since, now time.Time) (w week, err error) {
	w.Window = window
	if w.WeekReport, err = c.WeekReport(ctx, project, since); err != nil {
		return w, err
	}
	if w.Search, err = c.SearchSummary(ctx, brainclient.SearchLogQuery{Project: project, Since: since}); err != nil {
		return w, err
	}
	u, err := userConfig(home)
	if err != nil {
		return w, err
	}
	t, err := u.TurnsConfig()
	if err != nil {
		return w, err
	}
	w.TurnsOn, w.SearchOn = t.Enabled, w.SearchLog && (project == "" || projectLogged(home, project))
	if w.QuarantinedFiles, err = quarantinedFiles(home, project); err != nil {
		return w, err
	}
	m, err := readMirror(home)
	if err != nil {
		return w, err
	}
	w.Mirror = m.mirrorSum
	if w.Probes, err = readProbes(home, project, now); err != nil {
		return w, err
	}
	w.Rules, w.Line = w.rules(now), w.line(now)
	return w, nil
}

// projectLogged reports whether a search made in the project's own folder is
// kept (searchLogged).
func projectLogged(home, project string) bool {
	_, in, err := exclusionRules(home)
	if err != nil {
		return false
	}
	if p, ok := edge.FindProject(project, edge.ExpandRoots(in.Roots), in.Policy); ok {
		return searchLogged(home, p.Dir, project, "")
	}
	return in.Policy.Tier(in.Policy.Slug(project, true)).AtLeast(domain.TierStandard)
}

// quarantinedFiles counts the files the last index run left out.
func quarantinedFiles(home, project string) (n int, err error) {
	q, err := config.ReadQuarantines(config.QuarantinesPath(home))
	if err != nil || q.At.IsZero() {
		return 0, err
	}
	x, err := config.LoadIndexRoots(config.IndexRootsPath(home))
	if err != nil {
		return 0, err
	}
	for _, r := range x.Roots {
		if project == "" || r.Scope == "project:"+project {
			n += q.Files[r.Name]
		}
	}
	return n, nil
}

// searchText never turns a switch that is off into a zero, nor a handful of
// searches into a share.
func (w week) searchText() string {
	s := w.Search
	switch settled := s.Opened + s.Missed; {
	case s.Searches == 0 && !w.SearchOn:
		return "search log off"
	case s.Searches == 0:
		return "no searches"
	case settled < minJudged || s.OpenedShare == nil:
		return count(s.Searches, "search", "searches") + ", not enough to judge" + w.offNow()
	default:
		t := fmt.Sprintf("%d searches, %.0f%% led to an opened result", s.Searches, *s.OpenedShare*100)
		if s.MedianRank != nil {
			t += fmt.Sprintf(" (median rank %.1f)", *s.MedianRank)
		}
		return t + w.offNow()
	}
}

func (w week) offNow() string {
	if w.SearchOn {
		return ""
	}
	return ", log off now"
}

func (w week) turnText() string {
	switch {
	case w.TurnsOn:
		return count(w.Turns, "turn", "turns") + " captured"
	case w.Turns > 0:
		return count(w.Turns, "turn", "turns") + " captured, capture off now"
	}
	return "turn capture off"
}

func (w week) mirrorText() string {
	if w.NoRoots {
		return "no index root is readable, so every doc is hidden"
	}
	if w.Docs == 0 {
		return "no files mirrored"
	}
	return fmt.Sprintf("%s mirrored now, %d new or changed", count(w.Docs, "file", "files"), w.DocsChanged)
}

// quarantineText keeps what is held now apart from what the window brought.
func (w week) quarantineText() string {
	s := fmt.Sprintf("%s and %s quarantined now", count(w.QuarantinedFiles, "file", "files"), count(w.QuarantinedSections, "section", "sections"))
	if w.Turns > 0 {
		s += fmt.Sprintf(", %d of the turns", w.QuarantinedTurns)
	}
	return s
}

func (w week) line(now time.Time) string {
	return "memory, last " + w.Window + ": " + strings.Join([]string{w.mirrorText(), w.searchText(), w.yesterday(now), w.turnText(), w.quarantineText()}, "; ")
}

// yesterday names its day: a UTC day is not everyone's.
func (w week) yesterday(now time.Time) string {
	day := now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	text := "not probed"
	if len(w.Probes) > 0 && w.Probes[0].Day == day {
		text = w.Probes[0].text()
	}
	return "yesterday (" + day + " UTC): " + text
}

func (w week) print(out io.Writer) {
	fmt.Fprintf(out, "%s\n\n", w.Line)
	row := func(name, text string) { fmt.Fprintf(out, "  %-12s %s\n", name, text) }
	row("since", stamp(w.Since))
	if s := w.Search; s.Searches > 0 {
		row("searches", fmt.Sprintf("%d opened, %d missed, %d waiting, %d answered beside the results", s.Opened, s.Missed, s.Waiting, s.Aside))
		if s.Dropped+s.Failed > 0 {
			row("", fmt.Sprintf("not logged since the brain started: %d dropped, %d failed", s.Dropped, s.Failed))
		}
		for i, g := range s.TopMissed {
			name := ""
			if i == 0 {
				name = "top missed"
			}
			row(name, fmt.Sprintf("%d of %d · %s · %s", g.Missed, g.Searches, g.Project, queryText(g.Query, g.Flagged)))
		}
	}
	row("quarantined", fmt.Sprintf("now %d files and %d sections, since %d turns", w.QuarantinedFiles, w.QuarantinedSections, w.QuarantinedTurns))
	if len(w.Tokens) == 0 {
		of := ""
		if w.Project != "" { // the runs may be there, for another project's items
			of = " of " + w.Project
		}
		row("tokens", "no run for an item"+of+" used any")
	}
	for i, t := range w.Tokens {
		name := ""
		if i == 0 {
			name = "tokens"
		}
		class := or(t.Class, "items without a class")
		if t.NoItem {
			class = "items not on the board"
		}
		row(name, fmt.Sprintf("%.1fM · %s", float64(t.Tokens)/1e6, class))
	}
	fmt.Fprintln(out, "\nrules (nothing acts by itself):")
	for _, r := range w.Rules {
		fmt.Fprintf(out, "  %-7s %s: %s (target %s)\n", r.State, r.Name, r.Number, r.Target)
		if r.State == ruleWatch || r.State == ruleAct {
			fmt.Fprintf(out, "          the action: %s\n", r.Action)
		}
	}
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
