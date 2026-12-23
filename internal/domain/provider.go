package domain

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// Harness is the agent program that produced a row. Closed set: a new one
// ships with fixtures and a conformance suite.
type Harness string

const (
	HarnessClaudeCode Harness = "claude-code"
	HarnessCodex      Harness = "codex"
)

// Harnesses is the closed set, mirrored by the harness CHECK in migration 0007.
var Harnesses = []Harness{HarnessClaudeCode, HarnessCodex}

func (h Harness) Valid() bool { return slices.Contains(Harnesses, h) }

// Backend labels the model server a harness talked to. A label, never a URL.
type Backend string

const (
	BackendAnthropic Backend = "anthropic"
	BackendOpenAI    Backend = "openai"
	BackendOllama    Backend = "ollama"
	BackendLMStudio  Backend = "lmstudio"
	BackendLlamaCpp  Backend = "llamacpp"
)

var Backends = []Backend{BackendAnthropic, BackendOpenAI, BackendOllama, BackendLMStudio, BackendLlamaCpp}

func (b Backend) Valid() bool { return slices.Contains(Backends, b) }

// Local reports a backend running on the operator's machine.
func (b Backend) Local() bool {
	return b == BackendOllama || b == BackendLMStudio || b == BackendLlamaCpp
}

// localPorts are the servers' default ports, the only cheap signal a base
// URL on loopback carries.
var localPorts = map[string]Backend{"11434": BackendOllama, "1234": BackendLMStudio, "8080": BackendLlamaCpp}

// BackendFromBaseURL labels a harness's base URL; empty means the vendor
// default (Anthropic for Claude Code). Unrecognised URLs label nothing.
func BackendFromBaseURL(raw string) Backend {
	if raw == "" {
		return BackendAnthropic
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "anthropic.com" || strings.HasSuffix(host, ".anthropic.com"):
		return BackendAnthropic
	case host == "openai.com" || strings.HasSuffix(host, ".openai.com"):
		return BackendOpenAI
	}
	if ip := net.ParseIP(host); host == "localhost" || ip != nil && ip.IsLoopback() {
		return localPorts[u.Port()]
	}
	return ""
}

// Meter is the quota a provider draws on; limits and the governor key on it.
type Meter string

const (
	MeterAnthropicPlan Meter = "anthropic-plan"
	MeterOpenAIPlan    Meter = "openai-plan"
	MeterNone          Meter = "none"
)

var Meters = []Meter{MeterAnthropicPlan, MeterOpenAIPlan, MeterNone}

func (m Meter) Valid() bool { return slices.Contains(Meters, m) }

// RoleClass is what a routed role may do. C3 (production, destructive,
// money) has no class: it is absent by construction.
type RoleClass string

const (
	RoleRead    RoleClass = "read"
	RoleWrite   RoleClass = "write"
	RolePublish RoleClass = "publish"
)

func (c RoleClass) rank() int {
	return map[RoleClass]int{RoleRead: 1, RoleWrite: 2, RolePublish: 3}[c]
}

func (c RoleClass) Valid() bool { return c.rank() > 0 }

// Provider is a named config profile. Observed rows carry its harness and
// backend, never its name, so editing config cannot orphan history.
type Provider struct {
	Harness Harness `json:"harness"`
	Backend Backend `json:"backend"`
	Meter   Meter   `json:"meter"`
	BaseURL string  `json:"base_url,omitempty"`
	Model   string  `json:"model,omitempty"`
	Effort  string  `json:"effort,omitempty"`
}

// StaticGrant is the highest class a provider can hold before any
// conformance proof: write for a vendor backend, read for a local one (a
// small model is more injectable). Publish needs a project policy, which
// does not exist yet, so nothing holds it. Codex holds nothing until its
// conformance suite exists.
func StaticGrant(p Provider) RoleClass {
	b := p.trustedBackend()
	if p.Harness != HarnessClaudeCode || !b.Valid() {
		return ""
	}
	if b.Local() {
		return RoleRead
	}
	return RoleWrite
}

// trustedBackend is what the base URL says when one is set: a label alone
// must not buy a local server the vendor's grant.
func (p Provider) trustedBackend() Backend {
	if p.BaseURL == "" {
		return p.Backend
	}
	return BackendFromBaseURL(p.BaseURL)
}

type Role struct {
	Class    RoleClass `json:"class"`
	Provider string    `json:"provider"`
	Model    string    `json:"model,omitempty"`
	Effort   string    `json:"effort,omitempty"`
	Fallback []string  `json:"fallback,omitempty"`
}

// Routing maps roles to providers. It is config, never a model's choice.
type Routing struct {
	Default string          `json:"default,omitempty"`
	Roles   map[string]Role `json:"roles,omitempty"`
}

// Step is one provider in a resolved route, in try order.
type Step struct {
	Provider string
	Harness  Harness
	Backend  Backend
	Meter    Meter
	Model    string
	Effort   string
}

type Resolved struct {
	Role  string
	Class RoleClass
	Chain []Step
}

// Route resolves a role on a validated config. An unrouted role runs on the
// default provider at the read class.
func Route(providers map[string]Provider, r Routing, role string) Resolved {
	ro, ok := r.Roles[role]
	if !ok {
		ro = Role{Class: RoleRead, Provider: r.Default}
	}
	out := Resolved{Role: role, Class: ro.Class}
	for i, name := range append([]string{ro.Provider}, ro.Fallback...) {
		p, ok := providers[name]
		if !ok {
			continue
		}
		s := Step{Provider: name, Harness: p.Harness, Backend: p.Backend, Meter: p.Meter, Model: p.Model, Effort: p.Effort}
		if i == 0 {
			s.Model, s.Effort = or(ro.Model, s.Model), or(ro.Effort, s.Effort)
		}
		out.Chain = append(out.Chain, s)
	}
	return out
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ValidateRouting rejects a config the gate could not honour; the error
// names every offending key and never echoes a base URL.
func ValidateRouting(providers map[string]Provider, r Routing) error {
	var errs []error
	for _, name := range sortedNames(providers) {
		p := providers[name]
		at := "providers." + name
		if !configIdent(name, 64) {
			errs = append(errs, fmt.Errorf("providers: bad name %q", name))
		}
		if !p.Harness.Valid() {
			errs = append(errs, fmt.Errorf("%s.harness: %q, want one of %s", at, p.Harness, join(Harnesses)))
		}
		if !p.Backend.Valid() {
			errs = append(errs, fmt.Errorf("%s.backend: %q, want one of %s", at, p.Backend, join(Backends)))
		}
		if !p.Meter.Valid() {
			errs = append(errs, fmt.Errorf("%s.meter: %q, want one of %s", at, p.Meter, join(Meters)))
		}
		if p.BaseURL != "" {
			if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("%s.base_url: want an http(s) URL with a host", at))
			} else if b := p.trustedBackend(); p.Backend.Valid() && b != p.Backend {
				errs = append(errs, fmt.Errorf("%s.backend: %q, but base_url labels %s", at, p.Backend, labelName(b)))
			}
		}
		if p.Model != "" && !configIdent(p.Model, 128) || p.Effort != "" && !configIdent(p.Effort, 16) {
			errs = append(errs, fmt.Errorf("%s: model or effort is not a short identifier", at))
		}
	}
	if r.Default != "" {
		if p, ok := providers[r.Default]; !ok {
			errs = append(errs, fmt.Errorf("routing.default: %q is not a provider", r.Default))
		} else if g := StaticGrant(p); g.rank() < RoleRead.rank() {
			errs = append(errs, fmt.Errorf("routing.default: unrouted roles run at read, above provider %s's grant %s", r.Default, grantName(g)))
		}
	}
	roles := make([]string, 0, len(r.Roles))
	for k := range r.Roles {
		roles = append(roles, k)
	}
	sort.Strings(roles)
	for _, name := range roles {
		errs = append(errs, validateRole(providers, name, r.Roles[name])...)
	}
	return errors.Join(errs...)
}

func validateRole(providers map[string]Provider, name string, ro Role) []error {
	at := "routing.roles." + name
	var errs []error
	if !configIdent(name, 64) {
		errs = append(errs, fmt.Errorf("routing.roles: bad name %q", name))
	}
	if !ro.Class.Valid() {
		return append(errs, fmt.Errorf("%s.class: %q, want read, write or publish", at, ro.Class))
	}
	if ro.Model != "" && !configIdent(ro.Model, 128) || ro.Effort != "" && !configIdent(ro.Effort, 16) {
		errs = append(errs, fmt.Errorf("%s: model or effort is not a short identifier", at))
	}
	p, ok := providers[ro.Provider]
	if !ok {
		return append(errs, fmt.Errorf("%s.provider: %q is not a provider", at, ro.Provider))
	}
	grant := StaticGrant(p)
	if ro.Class.rank() > grant.rank() {
		errs = append(errs, fmt.Errorf("%s: class %s exceeds provider %s's grant %s", at, ro.Class, ro.Provider, grantName(grant)))
	}
	seen := map[string]bool{ro.Provider: true}
	for _, f := range ro.Fallback {
		fp, ok := providers[f]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s.fallback: %q is not a provider", at, f))
			continue
		case seen[f]:
			errs = append(errs, fmt.Errorf("%s.fallback: %s repeats", at, f))
			continue
		}
		seen[f] = true
		fg := StaticGrant(fp)
		if grant != "" && fg.rank() > grant.rank() { // no grant: the provider error says why
			errs = append(errs, fmt.Errorf("%s.fallback: %s raises the grant from %s to %s", at, f, grantName(grant), fg))
		}
		if ro.Class.rank() > fg.rank() {
			errs = append(errs, fmt.Errorf("%s.fallback: class %s exceeds provider %s's grant %s", at, ro.Class, f, grantName(fg)))
		}
	}
	return errs
}

func labelName(b Backend) string {
	if b == "" {
		return "none"
	}
	return fmt.Sprintf("%q", b)
}

func grantName(c RoleClass) string {
	if c == "" {
		return "none"
	}
	return string(c)
}

func sortedNames(m map[string]Provider) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func join[T ~string](vs []T) string {
	s := make([]string, len(vs))
	for i, v := range vs {
		s[i] = string(v)
	}
	return strings.Join(s, ", ")
}

// configIdent is a short name or model tag: [A-Za-z0-9._:/-], no spaces.
func configIdent(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:/-", r)) {
			return false
		}
	}
	return true
}
