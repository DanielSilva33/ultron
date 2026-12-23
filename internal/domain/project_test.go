package domain

import "testing"

func TestPolicyTier(t *testing.T) {
	p := Policy{
		Default: TierStandard,
		Tiers:   map[string]Tier{"demo-app": TierFull, "secret-lab": TierOff},
	}
	cases := map[string]Tier{
		"demo-app":   TierFull,
		"secret-lab": TierOff,
		"demo-new":   TierStandard,  // the configured default, not a built-in
		OtherProject: TierTelemetry, // outside every root: capped
	}
	for slug, want := range cases {
		if got := p.Tier(slug); got != want {
			t.Errorf("%s: %s, want %s", slug, got, want)
		}
	}
	if got := (Policy{}).Tier("demo-new"); got != TierTelemetry {
		t.Errorf("empty policy: %s, want telemetry", got)
	}
	if got := (Policy{Default: TierOff}).Tier(OtherProject); got != TierOff {
		t.Errorf("default off must reach _other: %s", got)
	}
	p.Tiers[OtherProject] = TierStandard
	if got := p.Tier(OtherProject); got != TierStandard {
		t.Errorf("_other override: %s", got)
	}
}

func TestPolicySlug(t *testing.T) {
	p := Policy{
		Tiers:   map[string]Tier{"demo-app": TierFull},
		Aliases: map[string]string{"old-demo-app": "demo-app"},
	}
	cases := []struct {
		folder string
		fold   bool
		want   string
	}{
		{"old-demo-app", false, "demo-app"},
		{"OLD-Demo-App", true, "demo-app"},
		{"OLD-Demo-App", false, "OLD-Demo-App"},
		{"Demo-App", true, "demo-app"},
		{"demo-new", true, "demo-new"},
	}
	for _, tc := range cases {
		if got := p.Slug(tc.folder, tc.fold); got != tc.want {
			t.Errorf("%s fold=%v: %s, want %s", tc.folder, tc.fold, got, tc.want)
		}
	}
}

// Case-fold collisions resolve the same way every time, to the lowest tier,
// and an alias target is folded onto the tier key it names.
func TestSlugFoldIsDeterministic(t *testing.T) {
	p := Policy{Default: TierFull, Tiers: map[string]Tier{"DEMO": TierOff, "demo": TierFull, "Demo-X": TierStandard, "demo-x": TierTelemetry},
		Aliases: map[string]string{"old": "Demo-x", "OLD": "demo", "legacy": "DEMO"}}
	for i := 0; i < 50; i++ {
		if s := p.Slug("Demo", true); s != "DEMO" {
			t.Fatalf("Slug(Demo) = %q, want the off key DEMO", s)
		}
		if s := p.Slug("Old", true); s != "demo-x" {
			t.Fatalf("Slug(Old) = %q (%s), want demo-x, the lowest of the folded alias targets", s, p.Tier(s))
		}
		if s := p.Slug("old", true); s != "demo-x" {
			t.Fatalf("Slug(old) = %q, want the alias target folded onto demo-x", s)
		}
	}
	if s := p.Slug("Demo", false); s != "Demo" {
		t.Errorf("case-sensitive Slug(Demo) = %q", s)
	}
}
