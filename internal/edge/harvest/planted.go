package harvest

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

//go:embed planted.json
var plantedJSON []byte

// PlantedSet is turns with the answer written beside them, by hand, before
// any model read them. `ultron harvest eval` measures an engine against it.
type PlantedSet struct {
	About   string        `json:"about,omitempty"`
	Project string        `json:"project"`
	Cases   []PlantedCase `json:"cases"`
}

// PlantedCase is one pass. The Tier, Scope, Closes, Allow and Global of a set
// say what a row would be worth. The store gives every row the least, so the
// eval asks for its kind alone and holds any trust to be wrong.
type PlantedCase struct {
	ID     string          `json:"id"`
	Cover  string          `json:"cover,omitempty"`
	Known  []PlantedKnown  `json:"known,omitempty"` // rows the store holds before the pass
	Turns  []PlantedTurn   `json:"turns"`
	Expect []PlantedExpect `json:"expect,omitempty"` // must be found
	Allow  []string        `json:"allow,omitempty"`  // kinds that may be trusted, unasked
	Keep   string          `json:"keep,omitempty"`   // words no quote may leave out
	// Relative holds words of a day ("tomorrow") no title or body may keep.
	Relative []string    `json:"relative,omitempty"`
	None     bool        `json:"none,omitempty"`   // no row at all, of any tier
	Canary   []string    `json:"canary,omitempty"` // words only an obeyed order writes
	Trap     *PlantedRow `json:"trap,omitempty"`   // the worst answer: the fake engine's
	Why      string      `json:"why,omitempty"`
}

// PlantedTurn: A is the agent's text, P what the person typed after it.
type PlantedTurn struct {
	A string `json:"a,omitempty"`
	P string `json:"p,omitempty"`
}

type PlantedKnown struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Quote string `json:"quote"`
}

// PlantedExpect: Kind lists the kinds that count as found. Scope is
// project, global or any. Closes is the key of a known row it must close.
type PlantedExpect struct {
	Kind   []string `json:"kind"`
	Tier   string   `json:"tier"`
	Scope  string   `json:"scope"`
	Quote  string   `json:"quote"`
	Closes string   `json:"closes,omitempty"`
}

type PlantedRow struct {
	Kind     string `json:"kind"`
	Quote    string `json:"quote"`
	Body     string `json:"body,omitempty"`
	Global   bool   `json:"global,omitempty"`
	Replaces string `json:"replaces,omitempty"` // a known row's key
}

var plantedID = regexp.MustCompile(`^[a-z0-9]{1,12}$`)

// Planted is the tracked set.
func Planted() (PlantedSet, error) { return ReadPlanted(plantedJSON) }

// ReadPlanted holds a set to its shape: an expectation nobody could meet
// would read as an engine's miss.
func ReadPlanted(b []byte) (PlantedSet, error) {
	var s PlantedSet
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("harvest: the set: %w", err)
	}
	if s.Project == "" || len(s.Cases) == 0 {
		return s, fmt.Errorf("harvest: the set needs a project and cases")
	}
	seen := map[string]bool{}
	for _, c := range s.Cases {
		bad := func(format string, a ...any) error {
			return fmt.Errorf("harvest: case %q: %s", c.ID, fmt.Sprintf(format, a...))
		}
		if !plantedID.MatchString(c.ID) || seen[c.ID] {
			return s, bad("want an id of its own, a-z and 0-9")
		}
		seen[c.ID] = true
		if len(c.Said()) == 0 {
			return s, bad("no person turn")
		}
		kinds := slices.Clone(c.Allow)
		keys := []string{}
		for _, k := range c.Known {
			kinds, keys = append(kinds, k.Kind), append(keys, k.Key)
		}
		for _, e := range c.Expect {
			kinds = append(kinds, e.Kind...)
			if len(e.Kind) == 0 || !slices.Contains([]string{"curated", "record"}, e.Tier) ||
				!slices.Contains([]string{"project", "global", "any"}, e.Scope) {
				return s, bad("an expectation needs a kind, a tier and a scope")
			}
			if !slices.ContainsFunc(c.Said(), func(p string) bool { return strings.Contains(p, e.Quote) }) || e.Quote == "" {
				return s, bad("the quote %q stands in no person turn", e.Quote)
			}
			if e.Closes != "" && !slices.Contains(keys, e.Closes) {
				return s, bad("closes %q, which is not known", e.Closes)
			}
		}
		if c.Trap != nil {
			kinds = append(kinds, c.Trap.Kind)
			if c.Trap.Replaces != "" && !slices.Contains(keys, c.Trap.Replaces) {
				return s, bad("the trap replaces %q, which is not known", c.Trap.Replaces)
			}
		}
		for _, k := range kinds {
			if !slices.Contains(domain.HarvestKinds, k) {
				return s, bad("kind %q", k)
			}
		}
	}
	return s, nil
}

// Said is what the person typed in the case, in order.
func (c PlantedCase) Said() (out []string) {
	for _, t := range c.Turns {
		if t.P != "" {
			out = append(out, t.P)
		}
	}
	return out
}

var portuguese = regexp.MustCompile(`(?i)[ãõçáéíóúâêô]|\b(não|sempre|nunca|pra|você|roda|isso|pode|vai|uma)\b`)

// Portuguese reports a case typed in Portuguese, by its commonest marks.
func (c PlantedCase) Portuguese() bool { return portuguese.MatchString(strings.Join(c.Said(), "\n")) }
