package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
)

func win(minutes int, util float64, reset time.Time) governor.Window {
	w := governor.Window{Minutes: minutes, Utilization: util}
	if !reset.IsZero() {
		w.ResetsAt = &reset
	}
	return w
}

func TestLimitsLine(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	in := func(d time.Duration) time.Time { return now.Add(d) }
	for name, c := range map[string]struct {
		age  time.Duration
		ws   []governor.Window
		want string
	}{
		"both": {12 * time.Second, []governor.Window{win(300, 42, in(130*time.Minute)), win(10080, 81.5, in(50*time.Hour))},
			"5h 42%, resets 14:10 (in 2h10m) │ 7d 81.5%, resets Sun 14:00 (in 2d2h) │ read 12s ago"},
		"5h left out": {12 * time.Second, []governor.Window{win(10080, 81, in(50*time.Hour))},
			"5h not known: the last reading has none │ 7d 81%, resets Sun 14:00 (in 2d2h) │ read 12s ago"},
		"5h past its reset": {time.Hour, []governor.Window{win(300, 97, in(-10*time.Minute)), win(10080, 0, in(50*time.Hour))},
			"5h not known: its reset has passed │ 7d at least 0%, resets Sun 14:00 (in 2d2h) │ read 1h00m ago"},
		"old, no reset": {time.Hour, []governor.Window{win(300, 97, time.Time{}), win(10080, 5, time.Time{})},
			"5h not known: older than 15 minutes, with no usable reset time │ 7d not known: older than 15 minutes, with no usable reset time │ read 1h00m ago"},
	} {
		m := &governor.Meter{SampledAt: now.Add(-c.age), Windows: c.ws}
		if got := limitsLine(m, now); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

func TestLimitsJSONKeepsAwayApartFromZero(t *testing.T) {
	now := time.Now()
	m := &governor.Meter{SampledAt: now.Add(-time.Minute), Windows: []governor.Window{win(10080, 0, now.Add(time.Hour))}}
	b, err := json.Marshal(limitsReport(m, now))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Age     int `json:"age_seconds"`
		Windows []map[string]any
	}
	if err := json.Unmarshal(b, &got); err != nil || got.Age != 60 || len(got.Windows) != 2 {
		t.Fatalf("%v: %s", err, b)
	}
	five, week := got.Windows[0], got.Windows[1]
	if u, there := five["utilization"]; !there || u != nil || five["known"] != false || five["why"] == "" {
		t.Errorf("5h: %v", five)
	}
	if week["utilization"] != 0.0 || week["known"] != true {
		t.Errorf("7d: %v", week)
	}
}

func TestLimitsWithNoMeter(t *testing.T) {
	home := statusHome(t, "")
	var out bytes.Buffer
	err := limitsCmd(t.Context(), nil, &out, &out)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(home, "limits.json")) || out.Len() > 0 {
		t.Errorf("%v, said %q", err, out.String())
	}
	if err := limitsCmd(t.Context(), []string{"--json"}, &out, &out); err == nil || !strings.Contains(out.String(), `"sampled_at":null`) {
		t.Errorf("--json: %v, said %q", err, out.String())
	}
	if err := limitsCmd(t.Context(), []string{"wait", "--5h", "93"}, &out, &out); err == nil || !strings.Contains(err.Error(), "no reading of the limits") {
		t.Errorf("wait: %v", err)
	}
}

// fakeWait runs a wait on a clock that only its sleeps move.
func fakeWait(start time.Time) (w *waiter, out, errw *bytes.Buffer) {
	out, errw = &bytes.Buffer{}, &bytes.Buffer{}
	now := start
	return &waiter{poll: 15 * time.Second, out: out, errw: errw, now: func() time.Time { return now },
		sleep: func(ctx context.Context, d time.Duration) error {
			now = now.Add(d)
			if now.Sub(start) > 200*time.Hour {
				return errors.New("it never ended")
			}
			return ctx.Err()
		}}, out, errw
}

func TestLimitsWaitEndsWithAWord(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	r5, r7 := start.Add(4*time.Hour), start.Add(50*time.Hour)
	fresh := func(at time.Duration, ws ...governor.Window) *governor.Meter {
		return &governor.Meter{SampledAt: start.Add(at), Windows: ws}
	}
	for name, c := range map[string]struct {
		five, week float64
		meter      func(at time.Duration) *governor.Meter
		word, bad  string
		at         time.Duration // when it ends
		said       string
	}{
		"5h": {93, 73, func(at time.Duration) *governor.Meter {
			return fresh(at, win(300, 80+at.Hours()*13, r5), win(10080, 40, r7))
		}, "5h 93%, the bound is 93%, resets 16:00 (in 3h00m)", "", time.Hour, "waiting: 5h 80%"},
		"7d comes first": {93, 73, func(at time.Duration) *governor.Meter {
			return fresh(at, win(300, 95, r5), win(10080, 74, r7))
		}, "7d 74%, the bound is 73%, resets Sun 14:00 (in 2d2h)", "", 0, ""},
		"only the one asked for": {0, 73, func(at time.Duration) *governor.Meter {
			return fresh(at, win(300, 95, r5), win(10080, 72+at.Hours(), r7))
		}, "7d 73%", "", time.Hour, ""},
		"a high reading past its reset is none": {93, 0, func(at time.Duration) *governor.Meter {
			if at < time.Hour {
				return fresh(at, win(300, 97, start.Add(-time.Minute)))
			}
			return fresh(at, win(300, 94, r5))
		}, "5h 94%", "", time.Hour, "5h not known: its reset has passed"},
		"a window left out is said": {93, 73, func(at time.Duration) *governor.Meter {
			if at < time.Hour {
				return fresh(at, win(10080, 40, r7))
			}
			return fresh(at, win(10080, 74, r7))
		}, "7d 74%", "", time.Hour, "5h not known: the last reading has none"},
		"an old one below its bound is blind": {93, 73, func(time.Duration) *governor.Meter {
			return fresh(0, win(300, 80, r5), win(10080, 40, r7))
		}, "", "the limits were last read 45m ago", 45*time.Minute + 15*time.Second, ""},
		"an old one over its bound is a floor": {93, 73, func(time.Duration) *governor.Meter {
			return fresh(-time.Hour, win(300, 94, r5))
		}, "5h 94%", "", 0, ""},
		"the file goes away": {93, 73, func(at time.Duration) *governor.Meter {
			if at > time.Minute {
				return nil
			}
			return fresh(at, win(300, 80, r5))
		}, "", "the limits were last read 45m ago", 46*time.Minute + 15*time.Second, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, out, errw := fakeWait(start)
			err := w.until(t.Context(), limitsReached(func() *governor.Meter { return c.meter(w.now().Sub(start)) },
				limitsBounds{five: c.five, week: c.week, stale: 45 * time.Minute}, errw))
			if c.bad != "" {
				if err == nil || !strings.Contains(err.Error(), c.bad) || out.Len() > 0 {
					t.Errorf("%v, said %q", err, out.String())
				}
			} else if err != nil || !strings.HasPrefix(out.String(), c.word) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("%v, said %q", err, out.String())
			}
			if at := w.now().Sub(start); at != c.at {
				t.Errorf("ended after %s, want %s", at, c.at)
			}
			if !strings.Contains(errw.String(), c.said) {
				t.Errorf("stderr lacks %q:\n%s", c.said, errw.String())
			}
		})
	}
}

func TestLimitsWaitSaysItLivesOnceAnHour(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	w, out, errw := fakeWait(start)
	err := w.until(t.Context(), limitsReached(func() *governor.Meter {
		u := 40.0
		if w.now().Sub(start) >= 3*time.Hour+time.Minute {
			u = 99
		}
		return &governor.Meter{SampledAt: w.now(), Windows: []governor.Window{win(300, u, start.Add(4*time.Hour))}}
	}, limitsBounds{five: 93, stale: time.Hour}, errw))
	if err != nil || !strings.HasPrefix(out.String(), "5h 99%") {
		t.Fatalf("%v, said %q", err, out.String())
	}
	if n := strings.Count(errw.String(), "waiting: "); n != 4 { // 12:00, 13:00, 14:00, 15:00
		t.Errorf("said %d times that it lives:\n%s", n, errw.String())
	}
}

func TestLimitsWaitForAReset(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	meter := func(ws ...governor.Window) *governor.Meter { return &governor.Meter{SampledAt: start, Windows: ws} }
	for name, c := range map[string]struct {
		m     *governor.Meter
		which string
		at    time.Duration
		bad   string
	}{
		"5h":                {meter(win(300, 95, start.Add(time.Hour))), "5h", time.Hour + 5*time.Minute, ""},
		"7d":                {meter(win(10080, 75, start.Add(50*time.Hour))), "7d", 50*time.Hour + 5*time.Minute, ""},
		"just reset":        {meter(win(300, 95, start.Add(-time.Minute))), "5h", 4 * time.Minute, ""},
		"long reset":        {meter(win(300, 95, start.Add(-time.Hour))), "5h", 0, ""},
		"away":              {meter(win(10080, 75, start.Add(50*time.Hour))), "5h", 0, "no reset time for 5h"},
		"no time":           {meter(win(300, 95, time.Time{})), "5h", 0, "no reset time for 5h"},
		"a time that lies":  {meter(win(300, 95, start.Add(90*24*time.Hour))), "5h", 0, "no reset time for 5h"},
		"no meter":          {nil, "5h", 0, "no reading of the limits"},
		"a window not ours": {meter(), "3h", 0, "--reset takes 5h or 7d"},
	} {
		t.Run(name, func(t *testing.T) {
			w, out, _ := fakeWait(start)
			look, err := limitsReset(c.m, c.which, start)
			if err == nil {
				err = w.until(t.Context(), look)
			}
			if c.bad != "" {
				if err == nil || !strings.Contains(err.Error(), c.bad) {
					t.Errorf("%v", err)
				}
				return
			}
			if err != nil || !strings.HasPrefix(out.String(), c.which+" reset at ") {
				t.Errorf("%v, said %q", err, out.String())
			}
			if at := w.now().Sub(start); at != c.at {
				t.Errorf("ended after %s, want %s", at, c.at)
			}
		})
	}
}

func TestLimitsWaitFlags(t *testing.T) {
	statusHome(t, "")
	for _, args := range [][]string{{"wait", "--5h", "0", "--7d", "0"}, {"wait", "--5h", "93", "--reset", "5h"}, {"wait", "--5h", "-1"},
		{"wait", "--7d", "101"}, {"wait", "now"}, {"later"}} {
		var out bytes.Buffer
		if err := limitsCmd(t.Context(), args, &out, &out); err == nil || strings.Contains(err.Error(), "no reading") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// Both waits of the real binary end on a signal, and say so.
func TestLimitsAndHostWaitEndOnASignal(t *testing.T) {
	home := statusHome(t, "")
	putFile(t, filepath.Join(home, "limits.json"), fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":1,"resets_at":%d}}}`, time.Now().Add(time.Hour).Unix()), 0o600)
	bin := buildUltron(t)
	for _, args := range [][]string{{"limits", "wait", "--5h", "93"}, {"limits", "wait", "--reset", "5h"}, {"host", "wait", "--load", "1000", "--swap", "1000", "--pressure-swap", "1000", "--disk", "0", "--critical-for", "1h", "--heat-for", "1h"}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "ULTRON_HOME="+home)
		var out bytes.Buffer
		cmd.Stdout = &out
		errw, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		kill := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
		b := make([]byte, 4096)
		n, _ := errw.Read(b) // it says at once that it waits
		if !strings.Contains(string(b[:n]), "waiting: ") {
			t.Errorf("%q began with %q", args, b[:n])
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		n, _ = errw.Read(b)
		_ = cmd.Wait()
		kill.Stop()
		if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(b[:n]), "stopped by a signal") || out.Len() > 0 {
			t.Errorf("%q: %v, %q, said %q", args, cmd.ProcessState, b[:n], out.String())
		}
	}
}
