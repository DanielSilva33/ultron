package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Turns switches the capture of session turns. No block is off.
type Turns struct {
	Enabled bool `json:"enabled"`
	// Tiers a project may be at to have its turns kept. The off tier, the
	// denylist and the ignore files hold whatever this says.
	Tiers []domain.Tier `json:"-"`
}

// TurnsDir holds the capture's state, lock and wake file, never a turn.
func TurnsDir(home string) string { return filepath.Join(home, "turns") }

// TurnsConfig decodes the turns block strictly: a mistyped block is an
// error and the caller captures nothing.
func (u User) TurnsConfig() (Turns, error) {
	t := Turns{Tiers: []domain.Tier{domain.TierStandard, domain.TierFull}}
	if len(u.Turns) == 0 {
		return t, nil
	}
	var raw struct {
		Turns
		Tiers json.RawMessage `json:"tiers"` // raw: null is not an absent key
	}
	dec := json.NewDecoder(bytes.NewReader(u.Turns))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Turns{}, fmt.Errorf("turns: %w", err)
	}
	t.Enabled = raw.Enabled
	if raw.Tiers == nil {
		return t, nil
	}
	if err := json.Unmarshal(raw.Tiers, &t.Tiers); err != nil {
		return Turns{}, fmt.Errorf("turns: tiers: %w", err)
	}
	if len(t.Tiers) == 0 {
		return Turns{}, errors.New("turns: tiers: name at least one, or take the key out")
	}
	for _, tier := range t.Tiers {
		if tier != domain.TierTelemetry && tier != domain.TierStandard && tier != domain.TierFull {
			return Turns{}, errors.New("turns: tiers: want telemetry, standard or full")
		}
	}
	return t, nil
}
