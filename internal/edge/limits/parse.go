// Package limits reads plan-limit files (a status-line dump) and ships one
// sample per meter reading. Only the meter, the windows and the sample time
// leave the host: never the file path or any other key of the file.
package limits

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Reading is what one file said. No windows is a valid reading that ships
// nothing: right at a reset the status line can omit a window, or all.
type Reading struct {
	SampledAt time.Time
	Windows   []api.LimitWindowIn
}

// A parser reads one shape; mtime stands in for a missing sample time.
// Adding a shape (Codex primary/secondary) is one entry here.
type parser func(b []byte, mtime time.Time) (Reading, error)

var parsers = map[string]parser{
	domain.ShapePixel:            parsePixel,
	domain.ShapeClaudeStatusline: parseStatusline,
}

// Parse fails only on a file that is not the shape at all; a bad window is
// dropped alone.
func Parse(shape string, b []byte, mtime time.Time) (Reading, error) {
	p, ok := parsers[shape]
	if !ok {
		return Reading{}, fmt.Errorf("unknown shape %q", shape)
	}
	return p(b, mtime)
}

// The brain refuses samples before 2020; past 1e13 ms is year 2286.
const (
	minUpdatedAtMS = 1577836800000
	maxUpdatedAtMS = 1e13
)

// pixel: {"claude":{"fiveHour":{"usedPercentage","resetsAt"},"sevenDay":…,"updatedAt":epoch_ms}}
func parsePixel(b []byte, mtime time.Time) (Reading, error) {
	var f struct {
		Claude map[string]json.RawMessage `json:"claude"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return Reading{}, err
	}
	r := Reading{SampledAt: mtime}
	// updatedAt comes from another writer's clock: never later than the file
	// itself, and an absurd value is ignored like any bad field.
	var ms float64
	if raw, ok := f.Claude["updatedAt"]; ok && json.Unmarshal(raw, &ms) == nil && ms >= minUpdatedAtMS && ms < maxUpdatedAtMS {
		if at := time.UnixMilli(int64(ms)); at.Before(mtime) {
			r.SampledAt = at
		}
	}
	r.Windows = windows(f.Claude, map[string]int{"fiveHour": 300, "sevenDay": 10080}, "usedPercentage", "resetsAt")
	return r, nil
}

// claude-statusline: Claude Code's status-line stdin, {"rate_limits":{"five_hour":{"used_percentage","resets_at"},…}}.
func parseStatusline(b []byte, mtime time.Time) (Reading, error) {
	var f struct {
		RateLimits map[string]json.RawMessage `json:"rate_limits"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return Reading{}, err
	}
	return Reading{SampledAt: mtime,
		Windows: windows(f.RateLimits, statuslineWindows, "used_percentage", "resets_at")}, nil
}

var statuslineWindows = map[string]int{"five_hour": 300, "seven_day": 10080}

// windows keeps every known window whose utilization is finite and
// non-negative. An absent window is no sample, never zero.
func windows(m map[string]json.RawMessage, known map[string]int, utilKey, resetKey string) []api.LimitWindowIn {
	out := []api.LimitWindowIn{}
	for name, minutes := range known {
		raw, ok := m[name]
		if !ok {
			continue
		}
		var w map[string]json.RawMessage
		if json.Unmarshal(raw, &w) != nil || w == nil {
			continue
		}
		var util float64
		if u, ok := w[utilKey]; !ok || json.Unmarshal(u, &util) != nil || !domain.ValidUtilization(util) {
			continue
		}
		win := api.LimitWindowIn{Minutes: minutes, Utilization: util}
		if at, err := epochSeconds(w[resetKey]); err == nil {
			win.ResetsAt = at.UTC().Format(time.RFC3339)
		}
		out = append(out, win)
	}
	slices.SortFunc(out, func(a, b api.LimitWindowIn) int { return a.Minutes - b.Minutes })
	return out
}

func epochSeconds(raw json.RawMessage) (time.Time, error) {
	var s float64
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil || s <= 0 || s > 1e11 {
		return time.Time{}, errors.New("no reset time")
	}
	return time.Unix(int64(s), 0), nil
}
