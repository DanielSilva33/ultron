package domain

import (
	"reflect"
	"strings"
	"testing"
)

func exampleProviders() map[string]Provider {
	return map[string]Provider{
		"claude": {Harness: HarnessClaudeCode, Backend: BackendAnthropic, Meter: MeterAnthropicPlan},
		"codex":  {Harness: HarnessCodex, Backend: BackendOpenAI, Meter: MeterOpenAIPlan},
		"local":  {Harness: HarnessClaudeCode, Backend: BackendOllama, BaseURL: "http://127.0.0.1:11434", Model: "demo-model", Meter: MeterNone},
	}
}

func exampleRouting() Routing {
	return Routing{Default: "claude", Roles: map[string]Role{
		"implement": {Class: RoleWrite, Provider: "claude", Model: "opus", Effort: "high"},
		"review":    {Class: RoleRead, Provider: "claude", Fallback: []string{"local"}},
		"summarise": {Class: RoleRead, Provider: "local"},
	}}
}

func TestRouting(t *testing.T) {
	p, r := exampleProviders(), exampleRouting()
	if err := ValidateRouting(p, r); err != nil {
		t.Fatalf("the plan's example must validate: %v", err)
	}
	cases := []struct {
		role  string
		class RoleClass
		chain []Step
	}{
		{"implement", RoleWrite, []Step{{Provider: "claude", Harness: HarnessClaudeCode, Backend: BackendAnthropic, Meter: MeterAnthropicPlan, Model: "opus", Effort: "high"}}},
		{"review", RoleRead, []Step{
			{Provider: "claude", Harness: HarnessClaudeCode, Backend: BackendAnthropic, Meter: MeterAnthropicPlan},
			{Provider: "local", Harness: HarnessClaudeCode, Backend: BackendOllama, Meter: MeterNone, Model: "demo-model"},
		}},
		{"summarise", RoleRead, []Step{{Provider: "local", Harness: HarnessClaudeCode, Backend: BackendOllama, Meter: MeterNone, Model: "demo-model"}}},
		// An unrouted role goes to the default provider at the least class.
		{"triage", RoleRead, []Step{{Provider: "claude", Harness: HarnessClaudeCode, Backend: BackendAnthropic, Meter: MeterAnthropicPlan}}},
	}
	for _, c := range cases {
		for range 3 { // deterministic: the same config always routes the same way
			got := Route(p, r, c.role)
			if got.Role != c.role || got.Class != c.class || !reflect.DeepEqual(got.Chain, c.chain) {
				t.Fatalf("%s: got %+v, want class %s chain %+v", c.role, got, c.class, c.chain)
			}
		}
	}
}

func TestValidateRoutingRejects(t *testing.T) {
	cases := []struct {
		name string
		edit func(p map[string]Provider, r *Routing)
		want string
	}{
		{"unknown harness", func(p map[string]Provider, _ *Routing) {
			p["claude"] = Provider{Harness: "gemini-cli", Backend: BackendAnthropic, Meter: MeterAnthropicPlan}
		}, `providers.claude.harness: "gemini-cli"`},
		{"unknown backend", func(p map[string]Provider, _ *Routing) {
			c := p["codex"]
			c.Backend = "vllm"
			p["codex"] = c
		}, `providers.codex.backend: "vllm"`},
		{"unknown meter", func(p map[string]Provider, _ *Routing) {
			c := p["codex"]
			c.Meter = "per-token"
			p["codex"] = c
		}, `providers.codex.meter: "per-token"`},
		{"class above grant", func(_ map[string]Provider, r *Routing) {
			r.Roles["summarise"] = Role{Class: RoleWrite, Provider: "local"}
		}, "routing.roles.summarise: class write exceeds provider local's grant read"},
		{"publish has no static grant", func(_ map[string]Provider, r *Routing) {
			r.Roles["ship"] = Role{Class: RolePublish, Provider: "claude"}
		}, "routing.roles.ship: class publish exceeds provider claude's grant write"},
		{"fallback raises the class", func(_ map[string]Provider, r *Routing) {
			r.Roles["summarise"] = Role{Class: RoleRead, Provider: "local", Fallback: []string{"claude"}}
		}, "routing.roles.summarise.fallback: claude raises the grant from read to write"},
		{"fallback below the class", func(_ map[string]Provider, r *Routing) {
			r.Roles["implement"] = Role{Class: RoleWrite, Provider: "claude", Fallback: []string{"local"}}
		}, "routing.roles.implement.fallback: class write exceeds provider local's grant read"},
		{"unknown class", func(_ map[string]Provider, r *Routing) {
			r.Roles["deploy"] = Role{Class: "production", Provider: "claude"}
		}, `routing.roles.deploy.class: "production"`},
		{"unknown provider", func(_ map[string]Provider, r *Routing) {
			r.Roles["review"] = Role{Class: RoleRead, Provider: "gpt"}
		}, `routing.roles.review.provider: "gpt" is not a provider`},
		{"unknown default", func(_ map[string]Provider, r *Routing) { r.Default = "nope" }, `routing.default: "nope" is not a provider`},
		{"repeated fallback", func(_ map[string]Provider, r *Routing) {
			r.Roles["review"] = Role{Class: RoleRead, Provider: "claude", Fallback: []string{"local", "local"}}
		}, "routing.roles.review.fallback: local repeats"},
		// Codex has no conformance proof yet: no role may run on it.
		{"codex has no grant", func(_ map[string]Provider, r *Routing) {
			r.Roles["review"] = Role{Class: RoleRead, Provider: "codex"}
		}, "routing.roles.review: class read exceeds provider codex's grant none"},
		{"codex fallback has no grant", func(_ map[string]Provider, r *Routing) {
			r.Roles["review"] = Role{Class: RoleRead, Provider: "claude", Fallback: []string{"codex"}}
		}, "routing.roles.review.fallback: class read exceeds provider codex's grant none"},
		{"default without a grant", func(_ map[string]Provider, r *Routing) { r.Default = "codex" },
			"routing.default: unrouted roles run at read, above provider codex's grant none"},
		{"base url not http", func(p map[string]Provider, _ *Routing) {
			l := p["local"]
			l.BaseURL = "file:///tmp/sock"
			p["local"] = l
		}, "providers.local.base_url: want an http(s) URL with a host"},
		// The base URL decides the backend: a vendor label on a local server
		// would otherwise buy it the vendor's write grant.
		{"vendor label on a loopback base url", func(p map[string]Provider, _ *Routing) {
			p["local"] = Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic, BaseURL: "http://127.0.0.1:11434", Meter: MeterNone}
		}, `providers.local.backend: "anthropic", but base_url labels "ollama"`},
		{"label on an unrecognised base url", func(p map[string]Provider, _ *Routing) {
			p["local"] = Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic, BaseURL: "https://proxy.example.invalid", Meter: MeterNone}
		}, `providers.local.backend: "anthropic", but base_url labels none`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, r := exampleProviders(), exampleRouting()
			c.edit(p, &r)
			err := ValidateRouting(p, r)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// The base URL is a credential-adjacent value: no error may echo it.
func TestValidateRoutingNeverEchoesTheBaseURL(t *testing.T) {
	p, r := exampleProviders(), exampleRouting()
	l := p["local"]
	l.BaseURL = "ftp://user:hunter2@example.invalid/"
	p["local"] = l
	err := ValidateRouting(p, r)
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "example.invalid") {
		t.Fatalf("got %v", err)
	}
}

func TestEmptyRoutingIsValid(t *testing.T) {
	if err := ValidateRouting(nil, Routing{}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRouting(nil, Routing{Default: "claude"}); err == nil {
		t.Fatal("a default with no providers must fail")
	}
}

func TestStaticGrant(t *testing.T) {
	cases := []struct {
		p    Provider
		want RoleClass
	}{
		{Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic}, RoleWrite},
		{Provider{Harness: HarnessCodex, Backend: BackendOpenAI}, ""},
		{Provider{Harness: HarnessClaudeCode, Backend: BackendOllama}, RoleRead},
		{Provider{Harness: HarnessCodex, Backend: BackendLMStudio}, ""},
		{Provider{Harness: HarnessClaudeCode, Backend: BackendLlamaCpp}, RoleRead},
		{Provider{Harness: "aider", Backend: BackendAnthropic}, ""},
		{Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic, BaseURL: "http://127.0.0.1:11434"}, RoleRead},
		{Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic, BaseURL: "https://proxy.example.invalid"}, ""},
		{Provider{Harness: HarnessClaudeCode, Backend: BackendAnthropic, BaseURL: "https://api.anthropic.com"}, RoleWrite},
	}
	for _, c := range cases {
		if got := StaticGrant(c.p); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}

func TestBackendFromBaseURL(t *testing.T) {
	cases := map[string]Backend{
		"":                                   BackendAnthropic,
		"https://api.anthropic.com":          BackendAnthropic,
		"https://API.Anthropic.com/v1":       BackendAnthropic,
		"https://api.openai.com/v1":          BackendOpenAI,
		"http://127.0.0.1:11434":             BackendOllama,
		"http://localhost:11434/v1":          BackendOllama,
		"http://127.0.0.1:1234":              BackendLMStudio,
		"http://127.0.0.1:8080":              BackendLlamaCpp,
		"https://proxy.example.invalid":      "",
		"https://anthropic.com.example.test": "",
		"not a url":                          "",
	}
	for in, want := range cases {
		if got := BackendFromBaseURL(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestHarnessAndBackendSets(t *testing.T) {
	for _, h := range []Harness{HarnessClaudeCode, HarnessCodex} {
		if !h.Valid() {
			t.Errorf("%s invalid", h)
		}
	}
	if Harness("").Valid() || Harness("other").Valid() || Backend("").Valid() || Backend("vllm").Valid() {
		t.Error("open set")
	}
}
