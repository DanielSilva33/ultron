package host

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func calm() Sample {
	return Sample{Pressure: 1, Swap: 2 * gib, Load5: 5, Cores: 10, Speed: 100, DiskFree: 100e9}
}

func TestChecks(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*Sample)
		over []string
	}{
		"calm":                         {func(*Sample) {}, nil},
		"a warning alone is normal":    {func(s *Sample) { s.Pressure = 2 }, nil},
		"a warning with swap":          {func(s *Sample) { s.Pressure, s.Swap = 2, 4*gib }, []string{"memory and swap"}},
		"swap without a warning":       {func(s *Sample) { s.Swap = 4 * gib }, nil},
		"critical":                     {func(s *Sample) { s.Pressure = 4 }, []string{"memory"}},
		"much swap":                    {func(s *Sample) { s.Swap = 7 * gib }, []string{"swap"}},
		"load at the bound":            {func(s *Sample) { s.Load5 = 14 }, []string{"load"}},
		"the same load on 20 cores":    {func(s *Sample) { s.Load5, s.Cores = 14, 20 }, nil},
		"load under the bound":         {func(s *Sample) { s.Load5 = 13.9 }, nil},
		"heat":                         {func(s *Sample) { s.Speed = 99 }, []string{"heat"}},
		"disk":                         {func(s *Sample) { s.DiskFree = 24.9e9 }, []string{"disk"}},
		"a disk not read is not empty": {func(s *Sample) { s.DiskFree, s.Errs = 0, map[string]error{Disk: errors.New("x")} }, nil},
		"nor is a swap not read none":  {func(s *Sample) { s.Pressure, s.Swap, s.Errs = 2, 9*gib, map[string]error{Swap: errors.New("x")} }, nil},
	} {
		s := calm()
		c.set(&s)
		var over []string
		for _, k := range Checks(s, DefaultBounds()) {
			if k.Over {
				over = append(over, k.Name)
			}
			if k.Err != nil && k.Value != "not known: x" {
				t.Errorf("%s: %s says %q", name, k.Name, k.Value)
			}
		}
		if !slices.Equal(over, c.over) {
			t.Errorf("%s: over %v, want %v", name, over, c.over)
		}
	}
}

func TestHoldsNeedTheirTime(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	b := DefaultBounds()
	busy, blind := calm(), calm()
	busy.Load5 = 20
	blind.Load5, blind.Errs = 20, map[string]error{Load: errors.New("x")}
	full := calm()
	full.DiskFree = 1e9
	type look struct {
		at time.Duration
		s  Sample
	}
	for name, c := range map[string]struct {
		looks []look
		hit   string
	}{
		"not yet":           {[]look{{0, busy}, {299 * time.Second, busy}}, ""},
		"long enough":       {[]look{{0, busy}, {5 * time.Minute, busy}}, "load"},
		"a break starts it": {[]look{{0, busy}, {4 * time.Minute, calm()}, {5 * time.Minute, busy}, {9 * time.Minute, busy}}, ""},
		"so does not seen":  {[]look{{0, busy}, {4 * time.Minute, blind}, {5 * time.Minute, busy}, {9 * time.Minute, busy}}, ""},
		"a full disk now":   {[]look{{0, full}}, "disk"},
	} {
		var h Holds
		got := ""
		for _, l := range c.looks {
			if k, ok := h.Look(Checks(l.s, b), start.Add(l.at)); ok {
				got = k.Name
			}
		}
		if got != c.hit {
			t.Errorf("%s: %q, want %q", name, got, c.hit)
		}
	}
}
