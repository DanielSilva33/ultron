// Package governor decides whether a spawn may start. The edge agent
// writes one small state file; the hook reads only that file, so a
// decision costs no network and no database. Everything that goes wrong
// allows the spawn.
package governor

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// StateVersion is the newest file this binary understands. A newer one is
// not used: its fields may mean something else.
const StateVersion = 1

// MaxAge is how old a state may be and still decide.
const MaxAge = 10 * time.Minute

// MeterMaxAge is how old the reading of a window with no reset time may be
// and still decide. An older one may be from before a reset nobody announced.
const MeterMaxAge = 15 * time.Minute

// maxSkew is how far ahead of the reader's clock a state may be written.
const maxSkew = time.Minute

const maxStateBytes = 1 << 20

// State is what the edge agent knew at WrittenAt. A nil section is one it
// could not read: the rules that need it allow.
type State struct {
	V         int       `json:"v"`
	WrittenAt time.Time `json:"written_at"`
	Meter     *Meter    `json:"meter,omitempty"`
	Board     *Board    `json:"board,omitempty"`
	// Halt is not in the file: the hook reads the operator's switch itself,
	// so it holds with the edge agent down.
	Halt *Halt `json:"-"`
	// Recent are the spawns the hook let through lately, from its ledger.
	Recent []Started `json:"-"`
}

// Meter is the plan meter's latest reading.
type Meter struct {
	SampledAt time.Time `json:"sampled_at"`
	Windows   []Window  `json:"windows"`
}

// Why a window's reading is not used. Each is a reason to allow.
const (
	UnusedTime  = "no time, or dated in the future"
	UnusedReset = "its reset has passed"
)

var UnusedOld = "older than " + strconv.Itoa(int(MeterMaxAge/time.Minute)) + " minutes, with no usable reset time"

// Unused says why w tells nothing about now, or "" when it does. Use only
// grows before a reset, so until then a reading of any age is a floor. A
// reset further off than the window is long is wrong, and would hold for
// good: such a reading is held to MeterMaxAge, like one with no reset.
func (m *Meter) Unused(w Window, now time.Time) string {
	age := now.Sub(m.SampledAt)
	switch {
	case m.SampledAt.IsZero() || age < -maxSkew:
		return UnusedTime
	case w.ResetsAt != nil && !w.ResetsAt.After(now):
		return UnusedReset
	case age <= MeterMaxAge:
		return ""
	case m.noReset(w):
		return UnusedOld
	}
	return ""
}

// noReset: w has no reset time, or one that cannot be right.
func (m *Meter) noReset(w Window) bool {
	return w.ResetsAt == nil || w.ResetsAt.Sub(m.SampledAt) > time.Duration(w.Minutes)*time.Minute+maxSkew
}

// Old: past MeterMaxAge, so only a reset ahead lets the reading count.
func (m *Meter) Old(now time.Time) bool { return now.Sub(m.SampledAt) > MeterMaxAge }

// Window.Utilization is a percentage.
type Window struct {
	Minutes     int        `json:"minutes"`
	Utilization float64    `json:"utilization"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// Window lengths the rules read.
const (
	FiveHours = 300
	SevenDays = 10080
)

// Board is what the brain said: the live subagent runs, the items someone
// works on (workedStates), the projects that have items, and the subagent
// runs that ended lately. An agent in neither list is unknown.
type Board struct {
	Agents   []Agent  `json:"agents"`
	Items    []string `json:"items"`
	Projects []string `json:"projects,omitempty"`
	Done     []Agent  `json:"done,omitempty"`
}

// Agent.ID is the harness's agent id, what SendMessage takes as `to`.
type Agent struct {
	ID        string     `json:"id"`
	Item      string     `json:"item,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

type Halt struct {
	At     time.Time // zero when the file does not say
	Reason string
}

// ReadHalt reads the switch `ultron halt` writes; nil when it is not set.
func ReadHalt(home string) *Halt {
	h, ok := sessionfile.Store{Home: home}.Halted()
	if !ok {
		return nil
	}
	return &Halt{At: h.At, Reason: h.Reason}
}

func StatePath(home string) string { return filepath.Join(home, "state", "governor.json") }

// Write replaces the file by rename, mode 0600: a reader sees the old
// state or the new one, never a part of either.
func Write(path string, st State) error {
	st.V = StateVersion
	st.WrittenAt = st.WrittenAt.UTC()
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return config.WriteSecret(path, append(b, '\n'))
}

// Why a state was not used. Each is a reason to allow.
const (
	FailMissing    = "missing"
	FailUnreadable = "unreadable"
	FailMalformed  = "malformed"
	FailNewer      = "newer_version"
	FailStale      = "stale"
	FailPanic      = "panic"
	FailTimeout    = "timeout"
	// The state was used, but does not know the agent a message goes to.
	FailUnknownAgent = "unknown_agent"
	// The state was used, but a meter rule that is on has no usable reading.
	FailNoMeter = "no_meter"
	// The state was used, the list of the last spawns was not.
	FailLedger = "spawn_ledger"
)

// Load reads the state for a decision at now. fail names why there is
// none; the state is still returned when it parsed, for `governor status`.
func Load(path string, now time.Time) (st *State, fail string) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, FailMissing
	}
	if err != nil {
		return nil, FailUnreadable
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil || len(b) > maxStateBytes {
		return nil, FailUnreadable
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, FailMalformed
	}
	switch age := now.Sub(s.WrittenAt); {
	case s.V > StateVersion:
		return &s, FailNewer
	case s.V < 1 || s.WrittenAt.IsZero():
		return nil, FailMalformed
	case age > MaxAge || age < -maxSkew:
		return &s, FailStale
	}
	return &s, ""
}
