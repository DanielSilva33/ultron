package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const searchesUsage = "usage: ultron searches [--project P] [--since D] [--misses | --summary | --export-queries] [--limit N] [--json] | --purge P  [--brain URL]"

func searchesMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return searchesCmd(home, args, time.Now(), os.Stdout)
}

// searchesCmd reads the search log. One project takes the agent token, like
// a search of it; every project, the export and the purge the operator's.
func searchesCmd(home string, args []string, now time.Time, out io.Writer) error {
	fl := flag.NewFlagSet("searches", flag.ContinueOnError)
	brain := brainFlag(fl)
	project := fl.String("project", "", "project slug (default: every project, with the operator token)")
	since := fl.String("since", "7d", "how far back (36h, 7d)")
	misses := fl.Bool("misses", false, "queries no get followed within 30 minutes, near-equal ones together")
	summary := fl.Bool("summary", false, "the week's numbers: searches, share opened, median rank, misses")
	export := fl.Bool("export-queries", false, "write candidates for the private eval set to ULTRON_HOME/eval")
	purge := fl.String("purge", "", "delete every logged search and get of this project, and its queries in the exported drafts")
	limit := fl.Int("limit", 0, fmt.Sprintf("rows (default %d, max %d)", api.SearchLogDefaultLimit, api.SearchLogMaxLimit))
	asJSON := fl.Bool("json", false, "print the response as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	modes := 0
	for _, m := range []bool{*misses, *summary, *export, *purge != ""} {
		if m {
			modes++
		}
	}
	if fl.NArg() != 0 || modes > 1 {
		return errors.New(searchesUsage)
	}
	age, err := parseAge(*since)
	if err != nil {
		return fmt.Errorf("--since %q: want a positive duration like 7d or 36h", *since)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	var tok string
	if *project == "" || *export || *purge != "" {
		tok, err = operatorToken(home, "searches of every project, --export-queries or --purge")
	} else if tok, err = config.ReadSecret(agentTokenFile(home)); err != nil {
		err = fmt.Errorf("token: %w", err)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	q := brainclient.SearchLogQuery{Project: strings.ToLower(*project), Since: now.Add(-age), Limit: *limit}
	var res any
	var text func(io.Writer)
	switch {
	case *purge != "":
		p, e := c.PurgeSearches(ctx, strings.ToLower(*purge))
		if e != nil {
			return e
		}
		n, e := purgeDrafts(home, strings.ToLower(*purge))
		if e != nil {
			e = fmt.Errorf("the log of %s is purged, but not every draft: %w", *purge, e)
		}
		res, err = map[string]any{"searches": p.Searches, "gets": p.Gets, "draft_queries": n}, e
		text = func(w io.Writer) {
			fmt.Fprintf(w, "purged %d searches and %d gets of %s\n", p.Searches, p.Gets, *purge)
			if n > 0 {
				fmt.Fprintf(w, "and %d queries from the exported drafts\n", n)
			}
		}
	case *summary:
		q.Limit = 0
		s, e := c.SearchSummary(ctx, q)
		res, err = s, e
		text = func(w io.Writer) { printSummary(w, s) }
	case *misses:
		q.Missed = true
		g, e := c.SearchGroups(ctx, q)
		res, err = g, e
		text = func(w io.Writer) { printGroups(w, g.Groups) }
	case *export:
		q.Limit = cmp.Or(q.Limit, api.SearchLogMaxLimit)
		g, e := c.SearchGroups(ctx, q)
		if e != nil {
			return e
		}
		file, n, e := exportQueries(home, g.Groups, now)
		res, err = map[string]any{"file": file, "queries": n}, e
		text = func(w io.Writer) { fmt.Fprintf(w, "%d candidate queries: %s\n", n, file) }
	default:
		s, e := c.Searches(ctx, q)
		res, err = s, e
		text = func(w io.Writer) { printSearches(w, s.Searches) }
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	text(out)
	return nil
}

// queryText is a logged query for a terminal; a flagged one shows its rule.
func queryText(q string, flagged bool) string {
	if q = scanner.OneLine(q, api.SearchMaxText); flagged {
		return "[" + q + "]"
	}
	return q
}

func printSearches(w io.Writer, ss []api.LoggedSearch) {
	for _, s := range ss {
		state := s.State
		if len(s.Opened) > 0 {
			ranks := make([]string, len(s.Opened))
			for i, g := range s.Opened {
				ranks[i] = "unlisted"
				if g.Rank > 0 {
					ranks[i] = fmt.Sprintf("#%d", g.Rank)
				}
			}
			state += " " + strings.Join(ranks, ",")
		}
		if s.Degraded != "" {
			state += " · " + s.Degraded
		}
		fmt.Fprintf(w, "%s · %s · %s · %d results · %.0f ms · %s · %s\n", stamp(s.At), s.Project, s.Caller, len(s.Results), s.LatencyMS, state, queryText(s.Query, s.Flagged))
	}
	if len(ss) == 0 {
		fmt.Fprintln(w, "no logged searches")
	}
}

func printGroups(w io.Writer, gs []api.SearchGroup) {
	for _, g := range gs {
		fmt.Fprintf(w, "%d missed of %d · %s · %s · %s\n", g.Missed, g.Searches, stamp(g.Last), g.Project, queryText(g.Query, g.Flagged))
	}
	if len(gs) == 0 {
		fmt.Fprintln(w, "no misses")
	}
}

func printSummary(w io.Writer, s api.SearchSummary) {
	share, rank := "-", "-"
	if s.OpenedShare != nil {
		share = fmt.Sprintf("%.0f%%", *s.OpenedShare*100)
	}
	if s.MedianRank != nil {
		rank = fmt.Sprintf("%.1f", *s.MedianRank)
	}
	fmt.Fprintf(w, "searches %d · opened %s (%d) · median rank %s · missed %d · waiting %d · aside %d\n", s.Searches, share, s.Opened, rank, s.Missed, s.Waiting, s.Aside)
	if s.Dropped+s.Failed > 0 {
		fmt.Fprintf(w, "not logged since the brain started: %d dropped, %d failed\n", s.Dropped, s.Failed)
	}
	if len(s.TopMissed) > 0 {
		fmt.Fprintln(w, "top missed:")
		printGroups(w, s.TopMissed)
	}
}

// candidate is a draft golden query. It is not an eval set: a person checks
// each Expect, which only holds what somebody opened, before it becomes one.
type candidate struct {
	Query    string   `json:"query"`
	Lang     string   `json:"lang"`
	Scope    []string `json:"scope"`
	Expect   []string `json:"expect"` // empty for a miss: fill it in
	Searches int      `json:"searches"`
	Missed   int      `json:"missed"`
}

// queryDraft is a candidates-*.json file.
type queryDraft struct {
	Draft      bool        `json:"draft"`
	Note       string      `json:"note"`
	Candidates []candidate `json:"candidates"`
}

const draftPrefix = "candidates-"

// draftDir is home's eval folder as the disk has it: either may be a link.
func draftDir(home string) (string, error) {
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(real, "eval")
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return dir, nil
	}
	return filepath.EvalSymlinks(dir)
}

func writeDraft(file string, d queryDraft) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteSecret(file, append(b, '\n'))
}

// purgeDrafts takes project's queries out of every draft and returns how many
// went; a draft left empty is deleted. A draft it cannot read is an error,
// after the others are done.
func purgeDrafts(home, project string) (n int, err error) {
	dir, err := draftDir(home)
	if err != nil {
		return 0, err
	}
	scopes, err := domain.SearchScopes(project)
	if err != nil {
		return 0, err
	}
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var failed []error
	for _, e := range es {
		if !strings.HasPrefix(e.Name(), draftPrefix) || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		file := filepath.Join(dir, e.Name())
		var d queryDraft
		b, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(b, &d)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", file, err))
			continue
		}
		had := len(d.Candidates)
		d.Candidates = slices.DeleteFunc(d.Candidates, func(c candidate) bool { return slices.Equal(c.Scope, scopes) })
		switch gone := had - len(d.Candidates); {
		case gone == 0:
			continue
		case len(d.Candidates) == 0:
			err = os.Remove(file)
		default:
			err = writeDraft(file, d)
		}
		if err != nil {
			failed = append(failed, err)
			continue
		}
		n += had - len(d.Candidates)
	}
	return n, errors.Join(failed...)
}

// exportQueries writes the draft under home and returns its path. The file
// holds private queries, so an eval folder inside a git work tree is refused.
func exportQueries(home string, gs []api.SearchGroup, now time.Time) (string, int, error) {
	dir, err := draftDir(home)
	if err != nil {
		return "", 0, err
	}
	for d := dir; ; d = filepath.Dir(d) {
		if config.Exists(filepath.Join(d, ".git")) {
			return "", 0, fmt.Errorf("--export-queries: %s is inside the git work tree %s; the queries never go into a repo", dir, d)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	draft := queryDraft{true, "check every expect, then copy the entry into private.json", []candidate{}}
	for _, g := range gs {
		// Flagged: only a rule's name is left. The rest is scanned again,
		// since a row may be older than a rule.
		if g.Flagged || scanner.ScanTalk(g.Query) != "" {
			continue
		}
		scope, err := domain.SearchScopes(g.Project)
		if err != nil {
			return "", 0, err
		}
		draft.Candidates = append(draft.Candidates, candidate{Query: g.Query, Lang: domain.QueryLang(g.Query), Scope: scope,
			Expect: append([]string{}, g.Opened...), Searches: g.Searches, Missed: g.Missed})
	}
	file := filepath.Join(dir, draftPrefix+now.UTC().Format("20060102-150405")+".json")
	return file, len(draft.Candidates), writeDraft(file, draft)
}
