package discover

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// A root that is gone keeps its last entry unless something excludes it: a
// denied name or path, a tier, an ignore file on its path, or a note under it
// that no root may hold any more.
func TestMissingRootsKeepTheirEntryUnlessExcluded(t *testing.T) {
	entry := func(in Input, name, scope string, paths ...string) config.IndexRoot {
		root := filepath.Join(in.Roots[0], "gone")
		if paths != nil {
			root = in.Conf.Vault
		}
		return config.IndexRoot{Name: name, Root: root, Scope: scope, Paths: paths}
	}
	for what, c := range map[string]struct {
		name, scope string
		paths       []string
		set         func(in *Input)
		missing     bool
	}{
		"gone":                {"docs-gone", "project:gone", nil, nil, true},
		"other letter case":   {"Docs-Gone", "project:gone", nil, nil, true},
		"vault notes gone":    {"vault-gone", "project:gone", []string{"30-Notes/away.md"}, nil, true},
		"denied name":         {"docs-hushco-x", "global", nil, nil, false},
		"denied path":         {"docs-gone", "global", nil, func(in *Input) { in.Deny = []string{"gone"} }, false},
		"denied note":         {"vault-gone", "project:gone", []string{"30-Notes/hushco plan.md"}, nil, false},
		"denied old folder":   {"vault-gone", "project:gone", []string{"10-Projects/gone", "10-Projects/Old-HushCo"}, nil, false},
		"denied session":      {"vault-sessions-gone", "global", []string{"50-Sessions/2026 hushco.md"}, nil, false},
		"off by name":         {"mem-quiet-tools", "global", nil, func(in *Input) { in.Policy.Tiers = map[string]domain.Tier{"Quiet": domain.TierOff} }, false},
		"off by scope":        {"docs-gone", "project:quiet", nil, func(in *Input) { in.Policy.Tiers = map[string]domain.Tier{"Quiet": domain.TierOff} }, false},
		"off by default":      {"docs-gone", "project:gone", nil, func(in *Input) { in.Policy.Default = domain.TierOff }, false},
		"ignore file above":   {"docs-gone", "global", nil, func(in *Input) { write(t, in.Roots[0], map[string]string{edge.IgnoreFile: ""}) }, false},
		"holds a barred note": {"vault-gone", "project:gone", []string{"30-Notes/hidden.md"}, func(in *Input) { in.Deny = []string{"Secret-Lab"} }, false},
	} {
		in := everySource(t, "Secret-Lab")
		in.Known = []config.IndexRoot{entry(in, "docs-gone", c.scope, c.paths...)}
		in.Known[0].Name = c.name
		if what == "other letter case" {
			in.Known[0].Name = "docs-gone"
		}
		in.Conf.Enable = []string{c.name, "docs-demo-app", "vault", c.name}
		if c.set != nil {
			c.set(&in)
		}
		got, err := Roots(in)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		if c.missing {
			want = []string{c.name}
		}
		if !slices.Equal(got.Missing, want) || len(got.Kept) != len(want) || len(want) == 1 && got.Kept[0].Name != in.Known[0].Name {
			t.Errorf("%s: missing %q, kept %v, want %q", what, got.Missing, got.Kept, want)
		}
	}
}
