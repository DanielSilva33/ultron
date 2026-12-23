package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const routingConfig = `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "providers":{
  "claude":{"harness":"claude-code","backend":"anthropic","meter":"anthropic-plan"},
  "local":{"harness":%q,"backend":"ollama","base_url":"http://127.0.0.1:11434","model":"demo-model","meter":"none"}},
 "routing":{"default":"claude","roles":{"summarise":{"class":"read","provider":"local","fallback":%s}}}}`

func writeConfig(t *testing.T, harness, fallback string) string {
	t.Helper()
	home := t.TempDir()
	b := []byte(strings.Replace(strings.Replace(routingConfig, "%q", `"`+harness+`"`, 1), "%s", fallback, 1))
	if err := os.WriteFile(ConfigPath(home), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// Routing is checked apart from the rest: a routing mistake must not stop
// the hook from reading its tiers.
func TestRoutingValidatedApartFromCapture(t *testing.T) {
	cases := map[string]struct{ harness, fallback, want string }{
		"ok":              {"claude-code", `[]`, ""},
		"unknown harness": {"gemini-cli", `[]`, `providers.local.harness: "gemini-cli"`},
		"fallback raises": {"claude-code", `["claude"]`, "raises the grant from read to write"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			home := writeConfig(t, c.harness, c.fallback)
			u, err := LoadUser(home)
			if err != nil {
				t.Fatalf("capture config rejected: %v", err)
			}
			if _, err := LoadHook(home); err != nil {
				t.Fatalf("hook: %v", err)
			}
			for what, err := range map[string]error{"user": u.ValidateRouting(), "file": loadRoutingErr(ConfigPath(home))} {
				if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
					t.Errorf("%s: got %v, want %q", what, err, c.want)
				}
			}
		})
	}
}

func loadRoutingErr(path string) error {
	_, err := LoadRouting(path)
	return err
}

// The brain starts without a config file (the container has none) and
// ignores the capture keys it does not own.
func TestLoadRoutingWithoutFile(t *testing.T) {
	r, err := LoadRouting(filepath.Join(t.TempDir(), "config.json"))
	if err != nil || len(r.Providers) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	home := writeConfig(t, "claude-code", `[]`)
	r, err = LoadRouting(ConfigPath(home))
	if err != nil || len(r.Providers) != 2 || r.Routing.Roles["summarise"].Provider != "local" {
		t.Fatalf("%+v %v", r, err)
	}
}

// An unknown key or a wrong type under providers or routing is a typo:
// LoadUser, LoadRouting and so doctor and serve reject it, but the hook
// still captures, since routing is not its business.
func TestRoutingRejectsUnknownKeys(t *testing.T) {
	cases := map[string]struct{ dispatch, want string }{
		"unknown key": {`"providers":{"claude":{"harness":"claude-code","backend":"anthropic","meter":"anthropic-plan","modle":"x"}}`, "modle"},
		"wrong type":  {`"routing":{"default":5}`, "routing"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			b := `{"version":1,"roots":["/a"],"host":{"name":"h","kind":"mac"},"default_tier":"telemetry",` + c.dispatch + `}`
			if err := os.WriteFile(ConfigPath(home), []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadUser(home); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("user: %v", err)
			}
			if _, err := LoadRouting(ConfigPath(home)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("routing: %v", err)
			}
			h, err := LoadHook(home)
			if err != nil || len(h.Roots) != 1 || h.Roots[0] != "/a" {
				t.Errorf("hook: %+v %v", h, err)
			}
		})
	}
}
