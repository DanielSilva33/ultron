package config

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Hook is what `ultron hook` needs from the config.
type Hook struct {
	Roots         []string
	Host          Host
	Policy        domain.Policy
	Orchestrators map[string]Orchestrator
	Governor      *Governor
}

func (u User) Hook() Hook {
	return Hook{Roots: u.Roots, Host: u.Host, Policy: u.Policy(), Orchestrators: u.Orchestrator, Governor: u.Governor}
}

// A binary that knows fewer records must not trust a newer cache, nor the
// other way round: a new record kind bumps the number.
const cacheMagic = "ultron-hook-cache 3"

// CompileHook writes the hook cache: one tab-separated record per line, so
// the hook splits strings instead of running encoding/json's reflection.
// Values never hold a tab or newline (Validate rejects control characters).
// The src record pins the digest of the config bytes u was decoded from, so
// u must come from LoadUser or SaveUser.
func CompileHook(home string, u User) error {
	if u.src == "" {
		return errors.New("hook cache: config was not loaded from config.json")
	}
	var b strings.Builder
	b.WriteString(cacheMagic + "\n")
	fmt.Fprintf(&b, "src\t%s\n", u.src)
	for _, r := range u.Roots {
		fmt.Fprintf(&b, "root\t%s\n", r)
	}
	fmt.Fprintf(&b, "host\t%s\t%s\n", u.Host.Name, u.Host.Kind)
	fmt.Fprintf(&b, "default\t%s\n", u.DefaultTier)
	for _, s := range sortedKeys(u.Tiers) {
		fmt.Fprintf(&b, "tier\t%s\t%s\n", s, u.Tiers[s])
	}
	for _, a := range sortedKeys(u.Aliases) {
		fmt.Fprintf(&b, "alias\t%s\t%s\n", a, u.Aliases[a])
	}
	for _, s := range sortedKeys(u.Orchestrator) {
		o := u.Orchestrator[s]
		fmt.Fprintf(&b, "orch\t%s\t%s\t%s\n", s, o.StateFile, strings.Join(o.ProductionRepos, ","))
	}
	b.WriteString(u.Governor.cacheRecords())
	b.WriteString("end\n")
	return WriteSecret(HookCachePath(home), []byte(b.String()))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// LoadHook uses the cache only when it was compiled from the exact bytes of
// config.json, else decodes those same bytes: an edit takes effect on the
// next hook run, whatever its mtime. No config.json means no roots, so every
// session is _other at the default tier.
func LoadHook(home string) (Hook, error) {
	b, err := readPrivate(ConfigPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return Hook{}, nil
	}
	if err != nil {
		return Hook{}, err
	}
	if h, src, err := readHookCache(HookCachePath(home)); err == nil && src == digest(b) {
		return h, nil
	}
	u, err := decodeCapture(b)
	if err != nil {
		return Hook{}, fmt.Errorf("%s: %w", ConfigPath(home), err)
	}
	return u.Hook(), nil
}

// HookCacheFresh reports whether the cache was compiled from the current
// config.json.
func HookCacheFresh(home string) bool {
	b, err := readPrivate(ConfigPath(home))
	if err != nil {
		return false
	}
	_, src, err := readHookCache(HookCachePath(home))
	return err == nil && src == digest(b)
}

func readHookCache(path string) (h Hook, src string, err error) {
	b, err := readPrivate(path)
	if err != nil {
		return Hook{}, "", err
	}
	s := string(b)
	if !strings.HasPrefix(s, cacheMagic+"\n") || !strings.HasSuffix(s, "\nend\n") {
		return Hook{}, "", errors.New("hook cache: bad framing")
	}
	h = Hook{Policy: domain.Policy{Tiers: map[string]domain.Tier{}, Aliases: map[string]string{}}}
	for _, line := range strings.Split(s[len(cacheMagic)+1:len(s)-len("end\n")], "\n") {
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "src" && len(f) == 2:
			src = f[1]
		case f[0] == "root" && len(f) == 2:
			h.Roots = append(h.Roots, f[1])
		case f[0] == "host" && len(f) == 3:
			h.Host = Host{Name: f[1], Kind: f[2]}
		case f[0] == "default" && len(f) == 2:
			h.Policy.Default = domain.Tier(f[1])
		case f[0] == "tier" && len(f) == 3:
			h.Policy.Tiers[f[1]] = domain.Tier(f[2])
		case f[0] == "alias" && len(f) == 3:
			h.Policy.Aliases[f[1]] = f[2]
		case f[0] == "orch" && len(f) == 4:
			if h.Orchestrators == nil {
				h.Orchestrators = map[string]Orchestrator{}
			}
			o := Orchestrator{StateFile: f[2]}
			if f[3] != "" {
				o.ProductionRepos = strings.Split(f[3], ",")
			}
			h.Orchestrators[f[1]] = o
		case f[0] == "gov" && len(f) == 4:
			g, err := governorFromCache(f[1], f[2], f[3])
			if err != nil {
				return Hook{}, "", errors.New("hook cache: bad governor record")
			}
			h.Governor = g
		case f[0] == "govmode" && len(f) == 3 && h.Governor != nil:
			if h.Governor.Rules == nil {
				h.Governor.Rules = map[string]string{}
			}
			h.Governor.Rules[f[1]] = f[2]
		case line == "":
		default:
			return Hook{}, "", fmt.Errorf("hook cache: bad record %q", f[0])
		}
	}
	if !h.Policy.Default.Valid() {
		return Hook{}, "", errors.New("hook cache: bad default tier")
	}
	for _, t := range h.Policy.Tiers {
		if !t.Valid() {
			return Hook{}, "", errors.New("hook cache: bad tier")
		}
	}
	if src == "" {
		return Hook{}, "", errors.New("hook cache: no source digest")
	}
	return h, src, nil
}
