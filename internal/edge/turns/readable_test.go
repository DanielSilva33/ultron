package turns

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
)

func TestAProjectThatSaidNoLaterIsNotReadable(t *testing.T) {
	root := edge.ExpandRoots([]string{t.TempDir()})[0]
	for _, d := range []string{"Demo-App", "old-demo", "web", "quiet", "lab", "acme-api"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	in := discover.Input{Deny: []string{"acme"}, Roots: []string{root}, Policy: domain.Policy{Default: domain.TierStandard,
		Tiers:   map[string]domain.Tier{"lab": domain.TierOff, "gone-lab": domain.TierOff, "meter-only": domain.TierTelemetry},
		Aliases: map[string]string{"old-demo": "demo-app"}}}
	tiers := []domain.Tier{domain.TierStandard, domain.TierFull}
	check := func(when string, want map[string]bool) {
		t.Helper()
		for slug, ok := range want {
			if err := Readable(in, tiers, slug); (err == nil) != ok || err != nil && !errors.Is(err, ErrWithheld) {
				t.Errorf("%s: Readable(%s) = %v, want readable %v", when, slug, err, ok)
			}
		}
	}
	check("at first", map[string]bool{"demo-app": true, "web": true, "gone": true, "quiet": false, "lab": false, "acme-api": false,
		"gone-lab": false, "gone-acme": false, "meter-only": false, "_other": false, "../web": false, "": false})
	// One folder of two that share the slug says no.
	if err := os.WriteFile(filepath.Join(root, "old-demo", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("one folder ignored", map[string]bool{"demo-app": false, "web": true})
	in.Policy.Tiers["web"] = domain.TierTelemetry
	check("tier lowered", map[string]bool{"web": false})
	tiers = append(tiers, domain.TierTelemetry)
	check("telemetry kept", map[string]bool{"web": true, "lab": false})
	in.Deny = nil
	if err := Readable(in, tiers, "web"); err == nil {
		t.Error("readable with no denylist in the config")
	}
	in.Deny, in.Roots = []string{"acme"}, nil
	check("no roots", map[string]bool{"web": false})
}
