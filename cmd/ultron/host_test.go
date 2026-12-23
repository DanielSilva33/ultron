package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/host"
)

func calmHost() host.Sample {
	return host.Sample{Pressure: 1, Swap: 2 << 30, Load5: 5, Cores: 10, Speed: 100, DiskFree: 100e9}
}

func TestHostPrintsEachWithItsBound(t *testing.T) {
	s := calmHost()
	s.Load5, s.Errs = 15, map[string]error{host.Heat: errors.New("no pmset")}
	w, out, _ := fakeWait(time.Now())
	if err := hostCmd(t.Context(), nil, func(context.Context) host.Sample { return s }, w); err != nil {
		t.Fatal(err)
	}
	says(t, out.String(), "ok    memory           normal", "bound: critical for 20s\n", "bound: warning with 4 GB for 1m\n",
		"ok    swap             2.0 GB", "bound: 7 GB for 1m\n", "OVER  load             15.0 on 10 cores (1.50 each)", "bound: 1.4 each for 5m\n",
		"?     heat             not known: no pmset", "ok    disk             100 GB free", "bound: under 25 GB\n")
	if n := strings.Count(out.String(), "\n"); n != 6 {
		t.Errorf("%d lines", n)
	}
	out.Reset()
	if err := hostCmd(t.Context(), []string{"--load", "1.6"}, func(context.Context) host.Sample { return s }, w); err != nil || strings.Contains(out.String(), "OVER") {
		t.Errorf("a flag moves the bound: %v\n%s", err, out)
	}
}

func TestHostWait(t *testing.T) {
	all := map[string]error{}
	for _, n := range []string{host.Pressure, host.Swap, host.Load, host.Heat, host.Disk} {
		all[n] = errors.New("x")
	}
	for name, c := range map[string]struct {
		args            []string
		set             func(*host.Sample, time.Duration)
		at              time.Duration
		word, bad, said string
	}{
		"load for its time": {nil, func(s *host.Sample, at time.Duration) {
			if at >= time.Hour {
				s.Load5 = 14
			}
		}, time.Hour + 5*time.Minute, "load: 14.0 on 10 cores (1.40 each), the bound is 1.4 each for 5m", "", "waiting: memory normal; "},
		"a time from a flag": {[]string{"--load-for", "0s", "--load", "0.5"}, func(*host.Sample, time.Duration) {}, 0, "load: 5.0 on 10 cores", "", ""},
		"the disk at once":   {nil, func(s *host.Sample, _ time.Duration) { s.DiskFree = 1e9 }, 0, "disk: 1 GB free, the bound is under 25 GB", "", ""},
		"one not read is said": {nil, func(s *host.Sample, at time.Duration) {
			if s.Errs = map[string]error{host.Heat: errors.New("no pmset")}; at >= time.Hour {
				s.DiskFree = 1e9
			}
		}, time.Hour, "disk: ", "", "heat not known: no pmset: not watched"},
		"nothing read": {nil, func(s *host.Sample, _ time.Duration) { s.Errs = all }, 0, "", "nothing about this host can be read", ""},
		"a stray word": {[]string{"now"}, func(*host.Sample, time.Duration) {}, 0, "", "usage: ultron host", ""},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
			w, out, errw := fakeWait(start)
			w.poll = hostPoll
			err := hostCmd(t.Context(), append([]string{"wait"}, c.args...), func(context.Context) host.Sample {
				s := calmHost()
				c.set(&s, w.now().Sub(start))
				return s
			}, w)
			if c.bad != "" {
				if err == nil || !strings.Contains(err.Error(), c.bad) {
					t.Errorf("%v", err)
				}
			} else if err != nil || !strings.HasPrefix(out.String(), c.word) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("%v, said %q", err, out.String())
			}
			if at := w.now().Sub(start); at != c.at {
				t.Errorf("ended after %s, want %s", at, c.at)
			}
			if !strings.Contains(errw.String(), c.said) || strings.Count(errw.String(), "heat not known: no pmset: not watched") > 1 {
				t.Errorf("stderr, want %q once:\n%s", c.said, errw.String())
			}
		})
	}
}
