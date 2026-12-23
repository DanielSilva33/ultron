package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

const governorBase = `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"`

func ptr[T any](v T) *T { return &v }

// The hook reads the same governor block from the cache as from the JSON.
func TestGovernorBlockThroughJSONAndCache(t *testing.T) {
	for _, c := range []struct {
		name, block string
		want        *Governor
	}{
		{"no block", ``, nil},
		{"empty block", `,"governor":{}`, &Governor{}},
		{"numbers", `,"governor":{"max_agents":4,"hold_5h":92.5,"hold_7d":60}`,
			&Governor{MaxAgents: ptr(4), Hold5h: ptr(92.5), Hold7d: ptr(60.0)}},
		{"zero is a value, not an absence", `,"governor":{"max_agents":0,"hold_7d":0}`,
			&Governor{MaxAgents: ptr(0), Hold7d: ptr(0.0)}},
		{"modes, a typo kept as written", `,"governor":{"hold_5h":85,"rules":{"halt":"deny","item":"off","agents":"denny","five_hours":"deny"}}`,
			&Governor{Hold5h: ptr(85.0), Rules: map[string]string{"halt": "deny", "item": "off", "agents": "denny", "five_hours": "deny"}}},
	} {
		home := t.TempDir()
		if err := os.WriteFile(ConfigPath(home), []byte(governorBase+c.block+"}"), 0o600); err != nil {
			t.Fatal(err)
		}
		fromJSON, err := LoadHook(home)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(fromJSON.Governor, c.want) {
			t.Errorf("%s: json %+v, want %+v", c.name, fromJSON.Governor, c.want)
		}
		u, err := LoadUser(home)
		if err != nil {
			t.Fatal(err)
		}
		if err := CompileHook(home, u); err != nil {
			t.Fatal(err)
		}
		if !HookCacheFresh(home) {
			t.Fatalf("%s: the cache is not fresh", c.name)
		}
		cached, _, err := readHookCache(HookCachePath(home))
		if err != nil {
			t.Fatalf("%s: cache: %v", c.name, err)
		}
		if !reflect.DeepEqual(cached.Governor, c.want) {
			t.Errorf("%s: cache %+v, want %+v", c.name, cached.Governor, c.want)
		}
	}
}

func TestGovernorBlockValidation(t *testing.T) {
	for block, want := range map[string]string{
		`{"max_agents":-1}`:           "governor.max_agents",
		`{"max_agents":1001}`:         "governor.max_agents",
		`{"hold_5h":-0.1}`:            "governor.hold_5h",
		`{"hold_7d":100.5}`:           "governor.hold_7d",
		`{"rules":{"halt":"de\tny"}}`: "governor.rules",
		`{"rules":{"":"deny"}}`:       "governor.rules",
		`{"rules":{"ha\nlt":"deny"}}`: "governor.rules",
		`{"max_agent":3}`:             "unknown field",
		`{"rules":{"halt":true}}`:     "cannot unmarshal",
		`{"hold_5h":"95"}`:            "cannot unmarshal",
		`{"max_agents":2.5}`:          "cannot unmarshal",
		`{"rules":{"halt":"` + strings.Repeat("x", 33) + `"}}`: "governor.rules",
	} {
		_, err := decodeCapture([]byte(governorBase + `,"governor":` + block + "}"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", block, err, want)
		}
	}
	if _, err := decodeCapture([]byte(governorBase + `,"governor":{"max_agents":0,"hold_5h":0,"hold_7d":100,"rules":{"anything":"goes"}}}`)); err != nil {
		t.Errorf("a typo in a name or a mode must not break the config: %v", err)
	}
}

// A cache from before the governor records is not trusted, even when it
// was compiled from the same bytes: it would silently drop the block.
func TestHookCacheVersionAndGovernorRecords(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(ConfigPath(home), []byte(governorBase+`,"governor":{"rules":{"halt":"deny"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompileHook(home, u); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(HookCachePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(good), "\ngov\t-\t-\t-\ngovmode\thalt\tdeny\nend\n") {
		t.Fatalf("cache records: %q", good)
	}
	for name, body := range map[string]string{
		"the version before": strings.Replace(string(good), cacheMagic, "ultron-hook-cache 2", 1),
		"mode with no block": strings.Replace(string(good), "gov\t-\t-\t-\n", "", 1),
		"a bad number":       strings.Replace(string(good), "gov\t-\t-\t-\n", "gov\tx\t-\t-\n", 1),
		"a bad percentage":   strings.Replace(string(good), "gov\t-\t-\t-\n", "gov\t-\t9x\t-\n", 1),
	} {
		if body == string(good) {
			t.Fatalf("%s: the control changed nothing", name)
		}
		if err := os.WriteFile(HookCachePath(home), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if HookCacheFresh(home) {
			t.Errorf("%s: the cache passed as fresh", name)
		}
		// The hook falls back to the JSON and still sees the block.
		if h, err := LoadHook(home); err != nil || h.Governor == nil || h.Governor.Rules["halt"] != "deny" {
			t.Errorf("%s: fallback %+v %v", name, h.Governor, err)
		}
	}
}
