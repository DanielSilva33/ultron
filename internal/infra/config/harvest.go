package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
)

// Harvest is the switch of the pass that reads memories out of what a person
// typed. An absent block is off.
type Harvest struct {
	Enabled     bool     `json:"enabled"`
	Engine      string   `json:"engine,omitempty"`        // claude
	Model       string   `json:"model,omitempty"`         // as the engine names it: haiku
	CallsPerDay int      `json:"calls_per_day,omitempty"` // a UTC day
	Tools       []string `json:"tools,omitempty"`         // folders the engine reads and runs: where claude is
}

// EngineClaude is the one engine there is.
const EngineClaude = "claude"

// MaxHarvestCalls bounds calls_per_day: a pass runs every 15 minutes and may
// make two calls.
const MaxHarvestCalls = 200

var harvestModel = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// HarvestTries are the files in HarvestDir a try leaves for its owner: whole
// typed turns, so they are pruned and in no backup.
const HarvestTries = "try-*.json"

// HarvestDir holds the pass's watermarks, ledger and lock, and no text but
// that of HarvestTries.
func HarvestDir(home string) string { return filepath.Join(home, "harvest") }

// HarvestHome is where the fenced engine works: outside the Ultron home,
// which the fence closes. userHome is the account's.
func HarvestHome(userHome string) string {
	return filepath.Join(userHome, "Library", "Caches", "ultron", "harvest")
}

// HarvestConfig decodes the harvest block strictly: a mistyped one is an
// error and nothing is harvested.
func (u User) HarvestConfig() (h Harvest, err error) {
	if len(u.Harvest) == 0 {
		return h, nil
	}
	dec := json.NewDecoder(bytes.NewReader(u.Harvest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return Harvest{}, fmt.Errorf("harvest: %w", err)
	}
	if err := h.check(); err != nil {
		return Harvest{}, fmt.Errorf("harvest: %w", err)
	}
	return h, nil
}

// check holds what is there to its shape, and a block that is on to all of it.
func (h Harvest) check() error {
	switch {
	case h.Engine != EngineClaude && (h.Enabled || h.Engine != ""):
		return fmt.Errorf("engine: want %q, got %q", EngineClaude, h.Engine)
	case !harvestModel.MatchString(h.Model) && (h.Enabled || h.Model != ""):
		return fmt.Errorf("model: %q is not a model's name", h.Model)
	case (h.CallsPerDay < 1 || h.CallsPerDay > MaxHarvestCalls) && (h.Enabled || h.CallsPerDay != 0):
		return fmt.Errorf("calls_per_day: want 1 to %d, got %d", MaxHarvestCalls, h.CallsPerDay)
	case h.Enabled && len(h.Tools) == 0:
		return errors.New("tools: name the folders claude is in")
	case slices.ContainsFunc(h.Tools, func(p string) bool { return !absClean(p) }):
		return errors.New("tools: want clean absolute paths")
	}
	return nil
}
