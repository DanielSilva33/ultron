package domain

import (
	"strings"
	"time"
)

// Tier is how much Ultron captures for a project.
type Tier string

const (
	TierOff       Tier = "off"       // nothing
	TierTelemetry Tier = "telemetry" // ids, times, model, tool names, sizes, exit codes
	TierStandard  Tier = "standard"  // + paths, command heads, scanned one-liners
	TierFull      Tier = "full"      // + doc indexing and memory (not a hook concern)
)

// Valid reports whether t is one of the four tiers.
func (t Tier) Valid() bool {
	switch t {
	case TierOff, TierTelemetry, TierStandard, TierFull:
		return true
	}
	return false
}

// OtherProject holds sessions outside every configured root.
const OtherProject = "_other"

// Policy maps a folder under a root to its project slug and tier. It is the
// user's runtime config; the code holds no project names.
type Policy struct {
	Default Tier              // a project with no override; "" is telemetry
	Tiers   map[string]Tier   // per-project override, by slug
	Aliases map[string]string // old folder name → slug
}

// Slug applies aliases to a folder name. With fold (a case-insensitive
// filesystem), a folder or alias target that differs from a known project
// only in case is that project: an exact key wins, else the lowest-tier
// match, so a collision always resolves the same, privacy-first way.
func (p Policy) Slug(folder string, fold bool) string {
	s, ok := p.Aliases[folder]
	if !fold {
		if ok {
			return s
		}
		return folder
	}
	if ok {
		return p.foldTier(s)
	}
	var cands []string
	for a, s := range p.Aliases {
		if strings.EqualFold(a, folder) {
			cands = append(cands, p.foldTier(s))
		}
	}
	if len(cands) > 0 {
		return p.lowest(cands)
	}
	return p.foldTier(folder)
}

func (p Policy) foldTier(s string) string {
	if _, ok := p.Tiers[s]; ok {
		return s
	}
	var cands []string
	for k := range p.Tiers {
		if strings.EqualFold(k, s) {
			cands = append(cands, k)
		}
	}
	if len(cands) == 0 {
		return s
	}
	return p.lowest(cands)
}

func (p Policy) lowest(slugs []string) string {
	best := slugs[0]
	for _, s := range slugs[1:] {
		if r, b := rank(p.Tier(s)), rank(p.Tier(best)); r < b || r == b && s < best {
			best = s
		}
	}
	return best
}

// Tier is a slug's override, else the default. Sessions outside every root
// never get more than telemetry unless _other is overridden.
func (p Policy) Tier(slug string) Tier {
	if t, ok := p.Tiers[slug]; ok {
		return t
	}
	def := p.Default
	if def == "" {
		def = TierTelemetry
	}
	if slug == OtherProject && def.AtLeast(TierStandard) {
		return TierTelemetry
	}
	return def
}

// ProjectRecord is a project as the brain has seen it.
type ProjectRecord struct {
	Slug      string
	Tier      Tier // as of the project's latest event
	Host      string
	FirstSeen time.Time
	LastSeen  time.Time
}

// AtLeast reports whether t captures at least as much as min.
func (t Tier) AtLeast(min Tier) bool { return rank(t) >= rank(min) }

func rank(t Tier) int {
	switch t {
	case TierTelemetry:
		return 1
	case TierStandard:
		return 2
	case TierFull:
		return 3
	}
	return 0
}
