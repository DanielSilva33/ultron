package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const projectUsage = "usage: ultron project ls [--brain URL] [--token-file F] | tier <project> <off|telemetry|standard|full>"

func project(args []string) error {
	if len(args) == 0 {
		return errors.New(projectUsage)
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	switch args[0] {
	case "ls":
		return projectLs(home, args[1:], os.Stdout)
	case "tier":
		if len(args) != 3 {
			return errors.New(projectUsage)
		}
		return projectTier(home, args[1], domain.Tier(args[2]), os.Stdout)
	}
	return errors.New(projectUsage)
}

// projectTier writes the override to config.json and recompiles the hook
// cache. The brain mirrors it from the project's next event; an off project
// sends none, so the brain keeps the last tier it saw.
func projectTier(home, slug string, t domain.Tier, out io.Writer) error {
	if !t.Valid() {
		return fmt.Errorf("tier %q: want off, telemetry, standard or full", t)
	}
	if !config.ValidSlug(slug) {
		return fmt.Errorf("project %q: want a folder name", slug)
	}
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	if _, err := operatorToken(home, "project tier"); err != nil {
		return err
	}
	if u.Tiers == nil {
		u.Tiers = map[string]domain.Tier{}
	}
	u.Tiers[slug] = t
	if err := config.SaveUser(home, u); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s (config.json; the brain mirrors it on the project's next event)\n", slug, t)
	if tc, err := u.TurnsConfig(); len(u.Turns) > 0 && (err != nil || !slices.Contains(tc.Tiers, t)) {
		fmt.Fprintf(out, "turns stored before are no longer shown but stay in the brain; `ultron turns purge --project %s` deletes them\n", strings.ToLower(slug))
	}
	return nil
}

// projectLs merges the brain's registry with config.json. TIER is what the
// hook applies now (config); SEEN is the tier of the latest event the brain
// projected. A config override the brain has not seen yet still shows.
func projectLs(home string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("project ls", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	u, err := config.LoadUser(home)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	pol := u.Policy()
	var seen []api.Project
	tok, terr := config.ReadSecret(*tokenFile)
	if terr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		seen, terr = (&brainclient.Client{BaseURL: *brain, Token: tok}).ListProjects(ctx)
	}
	rows := map[string]api.Project{}
	for _, p := range seen {
		rows[p.Slug] = p
	}
	for slug := range u.Tiers {
		if _, ok := rows[slug]; !ok {
			// A project known by its items alone has no tier and a lower-case slug.
			if low := strings.ToLower(slug); rows[low].Tier == "" {
				delete(rows, low)
			}
			rows[slug] = api.Project{Slug: slug}
		}
	}
	slugs := make([]string, 0, len(rows))
	for s := range rows {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tTIER\tSEEN\tFIRST SEEN\tLAST SEEN")
	for _, s := range slugs {
		p := rows[s]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s, pol.Tier(s), or(p.Tier, "-"), stamp(p.FirstSeen), stamp(p.LastSeen))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if terr != nil {
		return fmt.Errorf("brain registry unavailable, showing config only: %w", terr)
	}
	return nil
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}
