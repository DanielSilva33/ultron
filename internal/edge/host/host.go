// Package host reads how strained this Mac is, and judges it by bounds that
// have to hold for a time: a short peak is normal.
package host

import (
	"fmt"
	"strconv"
	"time"
)

const gib = 1 << 30

// Sample is one look. A part that could not be read has its error in Errs,
// under the name of the reading, and is never taken for a good value.
type Sample struct {
	Pressure int     // the kernel's level: 1 normal, 2 warning, 4 critical
	Swap     uint64  // bytes in use
	Load5    float64 // load average of 5 minutes
	Cores    int
	Speed    int // percent of the CPU's speed that heat leaves; 100 when macOS notes none
	DiskFree uint64
	Errs     map[string]error
}

// Names of the readings, the keys of Errs.
const (
	Pressure = "pressure"
	Swap     = "swap"
	Load     = "load"
	Heat     = "heat"
	Disk     = "disk"
)

// Bounds are where strain begins, and how long each has to hold.
type Bounds struct {
	PressureSwapGB float64 // a warning of the kernel counts with this much swap
	SwapGB         float64
	LoadPerCore    float64
	SpeedPct       int
	DiskGB         float64

	CriticalFor, PressureFor, SwapFor, LoadFor, HeatFor, DiskFor time.Duration
}

// DefaultBounds: with a browser, an editor and Docker open the kernel's
// warning alone is normal, so it counts only once swap grows too.
func DefaultBounds() Bounds {
	return Bounds{PressureSwapGB: 4, SwapGB: 7, LoadPerCore: 1.4, SpeedPct: 100, DiskGB: 25,
		CriticalFor: 20 * time.Second, PressureFor: time.Minute, SwapFor: time.Minute, LoadFor: 5 * time.Minute, HeatFor: 30 * time.Second}
}

// Check is one bound beside what was read.
type Check struct {
	Name  string
	Value string
	Bound string
	Over  bool
	For   time.Duration
	Err   error
}

// Checks judges a sample, the most urgent first.
func Checks(s Sample, b Bounds) []Check {
	level := map[int]string{1: "normal", 2: "warning", 4: "critical"}[s.Pressure]
	if level == "" {
		level = "level " + strconv.Itoa(s.Pressure)
	}
	swap := float64(s.Swap) / gib
	perCore := s.Load5 / float64(max(1, s.Cores))
	free := float64(s.DiskFree) / 1e9
	first := func(names ...string) error {
		for _, n := range names {
			if err := s.Errs[n]; err != nil {
				return err
			}
		}
		return nil
	}
	heat := "not throttled"
	if s.Speed < 100 {
		heat = fmt.Sprintf("CPU at %d%% of its speed", s.Speed)
	}
	out := []Check{
		{"memory", level, "critical", s.Pressure >= 4, b.CriticalFor, first(Pressure)},
		{"memory and swap", fmt.Sprintf("%s, %.1f GB", level, swap), fmt.Sprintf("warning with %s GB", num(b.PressureSwapGB)),
			s.Pressure >= 2 && swap >= b.PressureSwapGB, b.PressureFor, first(Pressure, Swap)},
		{"swap", fmt.Sprintf("%.1f GB", swap), num(b.SwapGB) + " GB", swap >= b.SwapGB, b.SwapFor, first(Swap)},
		{"load", fmt.Sprintf("%.1f on %d cores (%.2f each)", s.Load5, s.Cores, perCore), num(b.LoadPerCore) + " each",
			perCore >= b.LoadPerCore, b.LoadFor, first(Load)},
		{"heat", heat, fmt.Sprintf("under %d%% of the speed", b.SpeedPct), s.Speed < b.SpeedPct, b.HeatFor, first(Heat)},
		{"disk", fmt.Sprintf("%.0f GB free", free), "under " + num(b.DiskGB) + " GB", free < b.DiskGB, b.DiskFor, first(Disk)},
	}
	for i := range out {
		if out[i].Err != nil {
			out[i].Value, out[i].Over = "not known: "+out[i].Err.Error(), false
		}
	}
	return out
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// Holds remembers since when each check is over its bound.
type Holds struct{ since map[string]time.Time }

// Look returns the first check that has been over for its time. A look that
// could not read one starts it again: nobody saw it hold.
func (h *Holds) Look(cs []Check, now time.Time) (Check, bool) {
	if h.since == nil {
		h.since = map[string]time.Time{}
	}
	var hit *Check
	for i, c := range cs {
		if !c.Over {
			delete(h.since, c.Name)
			continue
		}
		at, on := h.since[c.Name]
		if !on {
			at = now
			h.since[c.Name] = now
		}
		if hit == nil && now.Sub(at) >= c.For {
			hit = &cs[i]
		}
	}
	if hit == nil {
		return Check{}, false
	}
	return *hit, true
}
