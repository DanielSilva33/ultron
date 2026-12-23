package limits

import (
	"encoding/json"
	"maps"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const (
	// sameReset: two reset times this near are one window's.
	sameReset = 10 * time.Minute
	// lowerAfter is how long a higher reading holds against a lower one of
	// the same window. Use only grows, so the lower one is a quiet session
	// repeating itself; when nobody says the higher again, the plan changed.
	lowerAfter = 30 * time.Minute
)

// kept is one window in the file. SaidAt is ours; the shape's readers skip it.
type kept struct {
	Used     float64 `json:"used_percentage"`
	ResetsAt int64   `json:"resets_at,omitempty"`
	SaidAt   int64   `json:"said_at"`
}

func (k kept) reset() time.Time { return time.Unix(k.ResetsAt, 0) }

// Keep lays the rate_limits of one status line over the file at path, which
// every session writes, and returns the windows open at now. Only the meters
// are kept, by rename, mode 0600; a session with no reading writes nothing.
// With an error the windows are still good to show.
func Keep(path string, rate map[string]json.RawMessage, now time.Time) ([]api.LimitWindowIn, error) {
	old, all := load(path), map[string]kept{}
	said := false
	for name, minutes := range statuslineWindows {
		was, open := old[name]
		open = open && was.ResetsAt != 0 && was.reset().After(now) &&
			was.reset().Sub(now) <= time.Duration(minutes)*time.Minute+sameReset
		is, ok := reading(rate, name, now)
		switch {
		case ok && !(open && behind(is, was, now)):
			all[name], said = is, true
		case open:
			all[name], said = was, said || ok
		}
	}
	b, err := json.Marshal(map[string]any{"ts": now.Unix(), "rate_limits": all})
	if err != nil {
		return nil, err
	}
	raw := map[string]json.RawMessage{}
	for name, k := range all {
		raw[name], _ = json.Marshal(k)
	}
	ws := windows(raw, statuslineWindows, "used_percentage", "resets_at")
	if !said || path == "" {
		return ws, nil
	}
	return ws, config.WriteSecret(path, append(b, '\n'))
}

// behind: is comes from a session that has not heard what was says.
func behind(is, was kept, now time.Time) bool {
	if now.Sub(time.Unix(was.SaidAt, 0)) >= lowerAfter {
		return false
	}
	if is.ResetsAt != 0 {
		if d := is.reset().Sub(was.reset()); d > sameReset || d < -sameReset {
			return d < 0
		}
	}
	return is.Used < was.Used
}

// reading is one window of a status line. One past its reset is no reading:
// the session last heard of it before.
func reading(rate map[string]json.RawMessage, name string, now time.Time) (kept, bool) {
	ws := windows(rate, map[string]int{name: 0}, "used_percentage", "resets_at")
	if len(ws) == 0 {
		return kept{}, false
	}
	k := kept{Used: ws[0].Utilization, SaidAt: now.Unix()}
	if at, err := time.Parse(time.RFC3339, ws[0].ResetsAt); err == nil {
		if !at.After(now) {
			return kept{}, false
		}
		k.ResetsAt = at.Unix()
	}
	return k, true
}

// load reads what is there; a file that cannot be read says nothing, and one
// another program wrote was said when it was written.
func load(path string) map[string]kept {
	out := map[string]kept{}
	_, mtime, err := stat(path)
	if err != nil {
		return out
	}
	b, err := readCapped(path)
	if err != nil {
		return out
	}
	var f struct {
		RateLimits map[string]json.RawMessage `json:"rate_limits"`
	}
	if json.Unmarshal(b, &f) != nil {
		return out
	}
	for name := range maps.Keys(statuslineWindows) {
		k, ok := reading(f.RateLimits, name, time.Time{})
		if !ok {
			continue
		}
		var s struct {
			SaidAt int64 `json:"said_at"`
		}
		if k.SaidAt = mtime.Unix(); json.Unmarshal(f.RateLimits[name], &s) == nil && s.SaidAt > 0 {
			k.SaidAt = s.SaidAt
		}
		out[name] = k
	}
	return out
}
