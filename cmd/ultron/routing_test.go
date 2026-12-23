package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// routingHome writes a config whose local provider has harness h and whose
// summarise role falls back to fallback.
func routingHome(t *testing.T, h, fallback string) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "u")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "providers":{"claude":{"harness":"claude-code","backend":"anthropic","meter":"anthropic-plan"},
  "local":{"harness":"` + h + `","backend":"ollama","meter":"none"}},
 "routing":{"default":"claude","roles":{"summarise":{"class":"read","provider":"local","fallback":` + fallback + `}}}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// `ultron doctor --config` and brain start refuse an unknown harness and a
// fallback that raises the class; a valid routing passes doctor and lets
// serve go on to its next check.
func TestDoctorAndServeRejectBadRouting(t *testing.T) {
	bin := buildUltron(t)
	cases := []struct {
		name, harness, fallback, want string
	}{
		{"ok", "claude-code", `[]`, ""},
		{"unknown harness", "gemini-cli", `[]`, `providers.local.harness: "gemini-cli"`},
		{"fallback raises", "claude-code", `["claude"]`, "routing.roles.summarise.fallback: claude raises the grant from read to write"},
		// The harness value smuggles an unknown key into the provider.
		{"unknown key", `claude-code","modle":"x`, `[]`, `unknown field "modle"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := routingHome(t, c.harness, c.fallback)
			env := baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home)

			cmd := exec.Command(bin, "doctor", "--config")
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(string(out), c.want)) {
				t.Errorf("doctor: err=%v\n%s", err, out)
			}
			if c.want == "" && !strings.Contains(string(out), "routing: 2 providers, 1 roles") {
				t.Errorf("doctor: no routing summary\n%s", out)
			}

			cmd = exec.Command(bin, "serve")
			cmd.Env = append(env, "ULTRON_DATABASE_URL=postgres://nobody@127.0.0.1:1/none",
				"ULTRON_TOKEN_HASHES_FILE="+filepath.Join(home, "absent"))
			out, err = cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("serve exited 0\n%s", out)
			}
			if c.want != "" && !strings.Contains(string(out), c.want) {
				t.Errorf("serve started past bad routing\n%s", out)
			}
			if c.want == "" && !strings.Contains(string(out), "token hashes") {
				t.Errorf("serve did not reach the token check\n%s", out)
			}
		})
	}
}

// doctor --config checks the routing file serve would read: with
// ULTRON_CONFIG_FILE set, that file, not $ULTRON_HOME/config.json.
func TestDoctorReadsRoutingFromConfigFile(t *testing.T) {
	bin := buildUltron(t)
	home := routingHome(t, "claude-code", `[]`)
	bad := routingHome(t, "gemini-cli", `[]`)
	cmd := exec.Command(bin, "doctor", "--config")
	cmd.Env = baseEnv("HOME="+t.TempDir(), "ULTRON_HOME="+home, "ULTRON_CONFIG_FILE="+filepath.Join(bad, "config.json"))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), `providers.local.harness: "gemini-cli"`) {
		t.Fatalf("doctor ignored ULTRON_CONFIG_FILE: err=%v\n%s", err, out)
	}
}
