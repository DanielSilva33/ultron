package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// User is ~/.config/ultron/config.json: everything that differs per person
// and machine. The repo ships deploy/config.example.json, never real values.
type User struct {
	Version     int                    `json:"version"`
	Roots       []string               `json:"roots"`
	Host        Host                   `json:"host"`
	DefaultTier domain.Tier            `json:"default_tier"`
	Tiers       map[string]domain.Tier `json:"tiers,omitempty"`
	Aliases     map[string]string      `json:"aliases,omitempty"`
	// Dispatch config, kept raw so the hook never parses it; LoadUser and
	// Dispatch decode it strictly, ValidateRouting checks it.
	Providers json.RawMessage `json:"providers,omitempty"`
	Routing   json.RawMessage `json:"routing,omitempty"`
	// Plan-limit files the agent reads; raw for the same reason.
	Limits json.RawMessage `json:"limits,omitempty"`
	// What `ultron backup` sends off-device; raw for the same reason.
	Backup json.RawMessage `json:"backup,omitempty"`
	// The doc indexer's allowlist (IndexConfig); raw for the same reason.
	Index json.RawMessage `json:"index,omitempty"`
	// The checks `ultron gate` runs (GateConfig); raw for the same reason.
	Gate json.RawMessage `json:"gate,omitempty"`
	// The turn capture switch (TurnsConfig); raw for the same reason.
	Turns json.RawMessage `json:"turns,omitempty"`
	// The memory harvest switch (HarvestConfig).
	Harvest json.RawMessage `json:"harvest,omitempty"`
	// Projects whose main session `ultron hook` feeds the session brief,
	// by project name (orchestrator.go). Typed: the hook reads it.
	Orchestrator map[string]Orchestrator `json:"orchestrator,omitempty"`
	// The spawn governor's numbers and switches (governor.go). Typed: the
	// hook reads it.
	Governor *Governor `json:"governor,omitempty"`

	// The GitHub owners no landing is ever published to: the company's. Raw,
	// so a mistake in it stops publishing (Lane.Publish) and no capture.
	NeverPublish json.RawMessage `json:"never_publish,omitempty"`

	// The names and ports of this home's brain (Place); raw, the hook does
	// not parse it.
	Brain json.RawMessage `json:"brain,omitempty"`

	src string // digest of the bytes it was decoded from or saved as
}

type Host struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// HostKinds are the brain's host.kind values.
var HostKinds = []string{"mac", "homelab", "cloud"}

const userVersion = 1

func ConfigPath(home string) string { return filepath.Join(home, "config.json") }

// HookCachePath is the compiled form the hook reads instead of the JSON.
func HookCachePath(home string) string { return filepath.Join(home, "hook.cache") }

// Policy is the part of the config that resolves projects and tiers.
func (u User) Policy() domain.Policy {
	return domain.Policy{Default: u.DefaultTier, Tiers: u.Tiers, Aliases: u.Aliases}
}

// Validate checks every value; the error names the offending key.
func (u User) Validate() error {
	var errs []error
	if u.Version != userVersion {
		errs = append(errs, fmt.Errorf("version: %d, want %d", u.Version, userVersion))
	}
	if len(u.Roots) == 0 {
		errs = append(errs, errors.New("roots: at least one projects root is required"))
	}
	for _, r := range u.Roots {
		if !filepath.IsAbs(r) || !cacheSafe(r, 4096) {
			errs = append(errs, fmt.Errorf("roots: %q is not an absolute path", r))
		}
	}
	if !hostName(u.Host.Name) {
		errs = append(errs, fmt.Errorf("host.name: %q, want 1-64 of [A-Za-z0-9._-]", u.Host.Name))
	}
	if !slices.Contains(HostKinds, u.Host.Kind) {
		errs = append(errs, fmt.Errorf("host.kind: %q, want one of %s", u.Host.Kind, strings.Join(HostKinds, ", ")))
	}
	if !u.DefaultTier.Valid() {
		errs = append(errs, fmt.Errorf("default_tier: %q, want off, telemetry, standard or full", u.DefaultTier))
	}
	for slug, t := range u.Tiers {
		if !ValidSlug(slug) {
			errs = append(errs, fmt.Errorf("tiers: bad project name %q", slug))
		}
		if !t.Valid() {
			errs = append(errs, fmt.Errorf("tiers.%s: %q, want off, telemetry, standard or full", slug, t))
		}
	}
	for from, to := range u.Aliases {
		if !ValidSlug(from) || !ValidSlug(to) {
			errs = append(errs, fmt.Errorf("aliases: bad mapping %q → %q", from, to))
		}
	}
	errs = append(errs, validOrchestrators(u.Orchestrator)...)
	errs = append(errs, u.Governor.validate()...)
	errs = append(errs, foldDuplicates("tiers", sortedKeys(u.Tiers))...)
	errs = append(errs, foldDuplicates("aliases", sortedKeys(u.Aliases))...)
	return errors.Join(errs...)
}

// foldDuplicates names keys that differ only in case: on a case-insensitive
// disk they are one folder with two settings.
func foldDuplicates(field string, keys []string) []error {
	var errs []error
	for i, a := range keys {
		for _, b := range keys[i+1:] {
			if strings.EqualFold(a, b) {
				errs = append(errs, fmt.Errorf("%s: %q and %q differ only in case", field, a, b))
			}
		}
	}
	return errs
}

// ValidSlug is a folder name: one path segment, printable, no separator.
func ValidSlug(s string) bool {
	return cacheSafe(s, 128) && !strings.ContainsAny(s, `/\`) && s != "." && s != ".."
}

func cacheSafe(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && !scanner.HasControl(s)
}

func hostName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// LoadUser reads and validates config.json. Unknown keys are an error, so a
// typo never silently falls back to a default tier.
func LoadUser(home string) (User, error) {
	b, err := readPrivate(ConfigPath(home))
	if err != nil {
		return User{}, err
	}
	u, err := decodeUser(b)
	if err != nil {
		return u, fmt.Errorf("%s: %w", ConfigPath(home), err)
	}
	u.src = digest(b)
	return u, nil
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// decodeUser is decodeCapture plus a strict decode of providers and routing.
func decodeUser(b []byte) (User, error) {
	u, err := decodeCapture(b)
	if err != nil {
		return u, err
	}
	_, err = u.Dispatch()
	return u, err
}

// decodeCapture is what the hook needs: a routing typo must not stop it.
func decodeCapture(b []byte) (User, error) {
	var u User
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		return u, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return u, errors.New("trailing data after the config object")
	}
	return u, u.Validate()
}

// SaveUser writes config.json, then the hook cache compiled from those bytes.
func SaveUser(home string, u User) error {
	if err := u.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := WriteSecret(ConfigPath(home), b); err != nil {
		return err
	}
	u.src = digest(b)
	return CompileHook(home, u)
}
