package config

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// Governor is the governor block of config.json, as written. An absent
// number keeps the default, and 0 turns its rule off; hold_7d has no
// default, so absent is off. Rules maps a rule to off, observe or deny;
// the hook ignores a name or a value it does not know there, and `ultron
// doctor --config` names it. A misspelt key or a bad number is another
// matter: it breaks the whole config.json, so the hook captures nothing
// and holds on a halt alone.
type Governor struct {
	MaxAgents *int              `json:"max_agents,omitempty"`
	Hold5h    *float64          `json:"hold_5h,omitempty"`
	Hold7d    *float64          `json:"hold_7d,omitempty"`
	Rules     map[string]string `json:"rules,omitempty"`
}

// Set overrides one number of the block from "hold_5h=80", under the rules
// the config file has. The rules' modes are not numbers.
func (g *Governor) Set(kv string) error {
	key, val, _ := strings.Cut(kv, "=")
	bad := func(want string) error { return fmt.Errorf("%q: want %s", kv, want) }
	var one Governor
	switch key {
	case "max_agents":
		n, err := strconv.Atoi(val)
		if err != nil {
			return bad("max_agents=N")
		}
		one.MaxAgents = &n
	case "hold_5h", "hold_7d":
		v, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return bad(key + "=PERCENT")
		}
		if one.Hold5h = &v; key == "hold_7d" {
			one.Hold5h, one.Hold7d = nil, &v
		}
	default:
		return bad("hold_5h=, hold_7d= or max_agents=")
	}
	if errs := one.validate(); len(errs) > 0 {
		return errs[0]
	}
	g.MaxAgents = cmp.Or(one.MaxAgents, g.MaxAgents)
	g.Hold5h = cmp.Or(one.Hold5h, g.Hold5h)
	g.Hold7d = cmp.Or(one.Hold7d, g.Hold7d)
	return nil
}

func (g *Governor) validate() []error {
	if g == nil {
		return nil
	}
	var errs []error
	if g.MaxAgents != nil && (*g.MaxAgents < 0 || *g.MaxAgents > 1000) {
		errs = append(errs, fmt.Errorf("governor.max_agents: %d, want 0-1000", *g.MaxAgents))
	}
	for _, h := range []struct {
		key string
		v   *float64
	}{{"hold_5h", g.Hold5h}, {"hold_7d", g.Hold7d}} {
		// The negated form also refuses NaN.
		if h.v != nil && !(*h.v >= 0 && *h.v <= 100) {
			errs = append(errs, fmt.Errorf("governor.%s: %v, want a percentage, 0-100", h.key, *h.v))
		}
	}
	for rule, mode := range g.Rules {
		if rule == "" || !cacheSafe(rule, 32) || !cacheSafe(mode, 32) {
			errs = append(errs, fmt.Errorf("governor.rules: bad entry %q: %q", rule, mode))
		}
	}
	return errs
}

// The hook cache holds the block as "gov" (three numbers, "-" for an
// absent one) and one "govmode" record per rule.
func (g *Governor) cacheRecords() string {
	if g == nil {
		return ""
	}
	num := func(set bool, s string) string {
		if !set {
			return "-"
		}
		return s
	}
	var agents, h5, h7 string
	if g.MaxAgents != nil {
		agents = strconv.Itoa(*g.MaxAgents)
	}
	if g.Hold5h != nil {
		h5 = strconv.FormatFloat(*g.Hold5h, 'g', -1, 64)
	}
	if g.Hold7d != nil {
		h7 = strconv.FormatFloat(*g.Hold7d, 'g', -1, 64)
	}
	s := fmt.Sprintf("gov\t%s\t%s\t%s\n", num(g.MaxAgents != nil, agents), num(g.Hold5h != nil, h5), num(g.Hold7d != nil, h7))
	for _, rule := range sortedKeys(g.Rules) {
		s += fmt.Sprintf("govmode\t%s\t%s\n", rule, g.Rules[rule])
	}
	return s
}

func governorFromCache(agents, h5, h7 string) (*Governor, error) {
	g := &Governor{}
	if agents != "-" {
		n, err := strconv.Atoi(agents)
		if err != nil {
			return nil, err
		}
		g.MaxAgents = &n
	}
	for _, f := range []struct {
		s   string
		dst **float64
	}{{h5, &g.Hold5h}, {h7, &g.Hold7d}} {
		if f.s == "-" {
			continue
		}
		v, err := strconv.ParseFloat(f.s, 64)
		if err != nil {
			return nil, err
		}
		*f.dst = &v
	}
	return g, nil
}
