package main

import (
	"context"
	"encoding/json"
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

const (
	searchUsage = "usage: ultron search <text> [--project P] [--k N] [--max-tokens N] [--include-stale] [--no-now] [--turns [--role human|final|handback|worker] [--session ID] [--since DATE]] [--json] [--brain URL] [--token-file F]"
	getUsage    = "usage: ultron get <id> [--project P] [--json] [--brain URL] [--token-file F]"
)

func searchMain(verb string, args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	return searchCmd(home, cwd, verb, args, os.Stdout)
}

// searchCmd is `ultron search` and `ultron get`. Without --project the
// project is the one cwd belongs to, resolved like the hook does; outside
// every root it is none, which reads shared and global only.
func searchCmd(home, cwd, verb string, args []string, out io.Writer) error {
	usage := searchUsage
	if verb == "get" {
		usage = getUsage
	}
	fl := flag.NewFlagSet(verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", agentTokenFile(home), "token file (default: the agent token)")
	project := fl.String("project", "", "project slug (default: the project of the working directory)")
	asJSON := fl.Bool("json", false, "print the response as JSON")
	var req api.SearchRequest
	var turns bool
	var tq api.TurnSearchRequest
	if verb == "search" {
		fl.IntVar(&req.K, "k", 0, fmt.Sprintf("result lines (default %d, max %d)", api.SearchDefaultK, api.SearchMaxK))
		fl.IntVar(&req.MaxTokens, "max-tokens", 0, fmt.Sprintf("token budget of the lines (default %d, max %d)", api.SearchDefaultTokens, api.SearchMaxTokens))
		fl.BoolVar(&req.IncludeStale, "include-stale", false, "keep superseded, quarantined and retired results")
		fl.BoolVar(&req.NoNow, "no-now", false, "leave out the block that says where the project stands")
		fl.BoolVar(&turns, "turns", false, "search the project's captured session turns instead of docs and memories")
		fl.StringVar(&tq.Role, "role", "", "with --turns: human, final, handback or worker")
		fl.StringVar(&tq.Session, "session", "", "with --turns: one session id")
		fl.StringVar(&tq.Since, "since", "", "with --turns: said on or after this day, YYYY-MM-DD (UTC)")
	}
	// Flags may follow the text: parse, take one word, parse again.
	var words []string
	for rest := args; ; {
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		words = append(words, fl.Arg(0))
		rest = fl.Args()[1:]
	}
	if len(words) == 0 || verb == "get" && len(words) != 1 {
		return errors.New(usage)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	if !turns && (tq.Role != "" || tq.Session != "" || tq.Since != "") {
		return errors.New("--role, --session and --since go with --turns")
	}
	if turns && (req.IncludeStale || req.NoNow) {
		return errors.New("--include-stale and --no-now do not go with --turns")
	}
	set := false
	fl.Visit(func(f *flag.Flag) { set = set || f.Name == "project" })
	if !set {
		*project = cwdProject(home, cwd)
	}
	// Hook slugs keep the folder's case (Demo-App); search scopes are
	// lowercase (project:demo-app), and the brain accepts only lowercase.
	*project = strings.ToLower(*project)
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	logSearch(c, home, cwd, *project, strings.Join(words, " "))
	if verb == "get" {
		res, err := c.Get(ctx, api.GetRequest{ID: words[0], Project: *project})
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(res)
		}
		if res.Frame != "" {
			fmt.Fprintln(out, res.Frame)
		}
		fmt.Fprintln(out, strings.Replace(res.Line(), " ·  · ", " · ", 1))
		if res.Question != "" {
			fmt.Fprintln(out, "question: "+api.InQuotes(res.Question))
		}
		if res.Answer != nil {
			fmt.Fprintln(out, res.Answer.Line())
		}
		if len(res.Links) > 0 {
			fmt.Fprintln(out, "links:", strings.Join(res.Links, ", "))
		}
		if res.Quote != "" {
			fmt.Fprintf(out, "quote: %q\n", res.Quote)
		}
		fmt.Fprintln(out)
		if res.Kind != domain.KindItem { // an item's comes behind the bar
			res.Body = api.Barred(res.Body)
		}
		fmt.Fprintln(out, res.Body)
		if res.Truncated {
			fmt.Fprintf(out, "[cut at %d characters]\n", api.GetMaxChars)
		}
		return nil
	}
	if turns {
		tq.Text, tq.Project, tq.K, tq.MaxTokens = strings.Join(words, " "), *project, req.K, req.MaxTokens
		if *project != "" { // the brain refuses none
			if err := turnsReadable(home, *project); err != nil {
				return err
			}
		}
		res, err := c.SearchTurns(ctx, tq)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(res)
		}
		fmt.Fprintln(out, res.Frame)
		for _, r := range res.Results {
			fmt.Fprintln(out, r.Line())
		}
		if res.More > 0 {
			fmt.Fprintf(out, "(%d more: raise --max-tokens)\n", res.More)
		}
		if res.Withheld > 0 {
			fmt.Fprintf(out, "(%d withheld, flagged by today's rules: raise --k for the matches after them)\n", res.Withheld)
		}
		return nil
	}
	req.Text, req.Project = strings.Join(words, " "), *project
	res, err := c.Search(ctx, req)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	if res.Now != nil {
		for _, l := range res.Now.Lines() {
			fmt.Fprintln(out, l)
		}
		fmt.Fprintln(out)
	}
	head := "scopes: " + strings.Join(res.Scopes, ", ")
	if withoutVectors(home, res.Degraded) {
		head = byWords + " · " + head
	} else if res.Degraded != "" {
		head = "degraded: " + api.DegradedWords(res.Degraded) + " · " + head
	}
	fmt.Fprintln(out, head)
	if res.Frame != "" {
		fmt.Fprintln(out, res.Frame)
	}
	index := false
	for _, r := range res.Results {
		if r.Brief && !index {
			index = true
			fmt.Fprintln(out, api.SearchIndexHead)
		}
		fmt.Fprintln(out, r.Line())
	}
	if res.More > 0 {
		fmt.Fprintf(out, "(%d more: raise --k or --max-tokens)\n", res.More)
	}
	if len(res.Items) > 0 {
		fmt.Fprintln(out, res.ItemsFrame)
	}
	for _, r := range res.Items {
		fmt.Fprintln(out, r.Line())
		if r.Answer != nil {
			fmt.Fprintln(out, r.Answer.Line())
		}
	}
	return nil
}

// cwdProject is the slug of cwd's project, "" outside every root or when
// there is no config.
func cwdProject(home, cwd string) string {
	hc, err := config.LoadHook(home)
	if err != nil || cwd == "" {
		return ""
	}
	if p := edge.ResolveProject(cwd, edge.ExpandRoots(hc.Roots), hc.Policy); p.Slug != domain.OtherProject {
		return p.Slug
	}
	return ""
}
