package turns

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
)

// A project that said no is out wherever a session reaches it: nested in an
// allowed project, by its own ignore file, or behind a symlink.
func TestTheGateJudgesEveryFolderOnThePath(t *testing.T) {
	f := newFixture(t)
	mk := func(p string) string {
		p = filepath.Join(f.root, p)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, p := range []string{"demo-app/.worktrees/lab/X", "demo-app/.worktrees/quiet/X", "demo-app/sub/acme/x", "demo-app/private/deep", "demo-app/.worktrees/web/X", "lab/src"} {
		mk(p)
	}
	if err := os.WriteFile(filepath.Join(f.root, "demo-app/private/.ultron-ignore"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := func(target, name string) {
		if err := os.Symlink(target, filepath.Join(f.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(f.root, "demo-app/.worktrees/lab"), "demo-app/shortcut") // real path nested in the same project
	link(filepath.Join(f.root, "demo-app/.worktrees/web"), "demo-app/lab")      // only the spelled path names it
	outside := filepath.Join(t.TempDir(), "lab", "notes")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	link(outside, "demo-app/out")
	gate, err := f.pass.Gate()
	if err != nil {
		t.Fatal(err)
	}
	for cwd, want := range map[string]bool{
		"demo-app":                       true,
		"demo-app/.worktrees/web/X":      true,
		"demo-app/.worktrees/web/gone":   true,
		"demo-app/.worktrees/lab/X":      false, // tier off
		"demo-app/.worktrees/lab/gone":   false,
		"demo-app/.worktrees/lab-x/gone": false, // a run of words, as in discovery
		"demo-app/.worktrees/quiet/X":    false, // ignore file in the project's own folder
		"demo-app/sub/acme/x":            false, // denied
		"demo-app/private/deep":          false, // ignore file on the way
		"demo-app/shortcut/X":            false,
		"demo-app/lab/X":                 false,
		"demo-app/out":                   false,
	} {
		if _, _, ok := gate(filepath.Join(f.root, cwd)); ok != want {
			t.Errorf("gate(%s) = %v, want %v", cwd, ok, want)
		}
	}
}

// A wider list lets a telemetry project in and nothing else: off, denied,
// ignored and rootless stay out.
func TestTiersOpenTheGateToTelemetryAlone(t *testing.T) {
	root := edge.ExpandRoots([]string{t.TempDir()})[0]
	for _, d := range []string{"meter-only", "lab", "acme-api", "quiet", "_other", "demo-app"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	in := discover.Input{Deny: []string{"acme"}, Roots: []string{root}, Policy: domain.Policy{Default: domain.TierTelemetry,
		Tiers: map[string]domain.Tier{"lab": domain.TierOff, "demo-app": domain.TierFull}}}
	for _, tc := range []struct {
		tiers []domain.Tier
		want  map[string]bool
	}{
		{[]domain.Tier{domain.TierTelemetry, domain.TierOff}, map[string]bool{"meter-only": true}},
		{[]domain.Tier{domain.TierStandard, domain.TierFull}, map[string]bool{"demo-app": true}},
		{nil, nil},
	} {
		gate, err := NewGate(in, tc.tiers)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{"meter-only", "lab", "acme-api", "quiet", "_other", "demo-app", "../elsewhere"} {
			if _, tier, ok := gate(filepath.Join(root, d)); ok != tc.want[d] || ok && tier == "" {
				t.Errorf("tiers %v: gate(%s) = %v at %q, want %v", tc.tiers, d, ok, tier, tc.want[d])
			}
		}
	}
}
