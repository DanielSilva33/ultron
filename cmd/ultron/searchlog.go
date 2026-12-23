package main

import (
	"os"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// logSearch lets the brain log c's searches and gets when this machine's
// config allows it for the project and the text, a query or an id
// (searchLogged).
func logSearch(c *brainclient.Client, home, cwd, project, text string) {
	if os.Getenv("ULTRON_OFF") != "1" && searchLogged(home, cwd, project, text) {
		c.SearchLog, c.Session = api.SearchLogCLI, os.Getenv("CLAUDE_CODE_SESSION_ID")
	}
}

// searchLogged reports whether a query may be kept. A query is content, so
// its project needs the standard tier, as a command head does: off and
// telemetry keep none, and neither does a search outside every root unless
// _other has that tier. Nothing is kept for a project index.deny names, nor
// from a folder discovery's rule excludes, on either side of a symlink and at
// any depth, whatever project the search names. A config that cannot be read,
// or has no index.deny, keeps nothing. A text that holds a denied name is not
// kept either, wherever it was typed.
func searchLogged(home, cwd, project, text string) bool {
	_, in, err := exclusionRules(home)
	if err != nil {
		return false
	}
	excluded, err := discover.Excluder(in)
	if err != nil {
		return false
	}
	pol, roots, deny := in.Policy, edge.ExpandRoots(in.Roots), docindex.DenyList(in.Deny)
	if excluded(cwd) || docindex.Denied(project, deny) || docindex.Denied(text, deny) || !edge.ResolveProject(cwd, roots, pol).Tier.AtLeast(domain.TierTelemetry) {
		return false
	}
	if project == "" {
		return pol.Tier(domain.OtherProject).AtLeast(domain.TierStandard)
	}
	// The brain knows a project in lower case only; the folder and the tiers
	// keep theirs.
	if p, ok := edge.FindProject(project, roots, pol); ok {
		return p.Tier.AtLeast(domain.TierStandard) && !excluded(p.Dir)
	}
	return pol.Tier(pol.Slug(strings.ToLower(project), true)).AtLeast(domain.TierStandard)
}
