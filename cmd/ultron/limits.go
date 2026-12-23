package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func limitsMain(args []string) error {
	ctx, stop := signalContext()
	defer stop()
	return limitsCmd(ctx, args, os.Stdout, os.Stderr)
}

// limitsPoll: a stat and a read of two small files.
const limitsPoll = 15 * time.Second

const limitsUsage = "usage: ultron limits [--json] | limits wait [--5h PCT] [--7d PCT] [--stale DUR] | limits wait --reset 5h|7d"

func limitsCmd(ctx context.Context, args []string, out, errw io.Writer) error {
	if len(args) > 0 && args[0] == "wait" {
		return limitsWait(ctx, args[1:], out, errw)
	}
	fl := flag.NewFlagSet("limits", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print the reading as JSON; a window that is not known has a null utilization")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(limitsUsage)
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	m, now := governorMeter(home), time.Now()
	if *asJSON {
		if err := json.NewEncoder(out).Encode(limitsReport(m, now)); err != nil {
			return err
		}
	}
	if m == nil {
		return noMeter(home)
	}
	if !*asJSON {
		fmt.Fprintln(out, limitsLine(m, now))
	}
	return nil
}

// noMeter names the files: which one should be written is the question.
func noMeter(home string) error {
	where := "config.json names no source"
	if u, err := config.LoadUser(home); err != nil {
		where = err.Error()
	} else if srcs, _ := u.LimitSources(home); len(srcs) > 0 {
		var paths []string
		for _, s := range srcs {
			paths = append(paths, s.Path)
		}
		where = "nothing usable in " + strings.Join(paths, ", ")
	}
	return fmt.Errorf("no reading of the limits: %s; `ultron doctor` says what feeds them", where)
}

// limitView is one window as it stands now. Utilization is nil, never zero,
// when nothing is known.
type limitView struct {
	Window      string     `json:"window"`
	Minutes     int        `json:"minutes"`
	Utilization *float64   `json:"utilization"`
	ResetsAt    *time.Time `json:"resets_at"`
	Known       bool       `json:"known"`
	Why         string     `json:"why,omitempty"`
}

type limitReport struct {
	SampledAt *time.Time  `json:"sampled_at"`
	Age       int         `json:"age_seconds"`
	Windows   []limitView `json:"windows"`
}

func limitsReport(m *governor.Meter, now time.Time) limitReport {
	r := limitReport{Windows: []limitView{}}
	if m == nil {
		return r
	}
	r.SampledAt, r.Age = &m.SampledAt, int(now.Sub(m.SampledAt)/time.Second)
	for _, minutes := range []int{governor.FiveHours, governor.SevenDays} {
		r.Windows = append(r.Windows, viewOf(m, minutes, now))
	}
	return r
}

// viewOf judges a reading as the governor does (governor.Meter.Unused).
func viewOf(m *governor.Meter, minutes int, now time.Time) limitView {
	v := limitView{Window: windowName(minutes), Minutes: minutes, Why: "the last reading has none"}
	for _, w := range m.Windows {
		if w.Minutes != minutes {
			continue
		}
		v.ResetsAt = w.ResetsAt
		if v.Why = m.Unused(w, now); v.Why == "" {
			v.Known, v.Utilization = true, &w.Utilization
		}
	}
	return v
}

func percent(p float64) string { return strconv.FormatFloat(p, 'f', -1, 64) + "%" }

func resetText(at *time.Time, now time.Time) string {
	if at == nil {
		return ""
	}
	form, local := "Mon 15:04", at.Local()
	if local.Format(time.DateOnly) == now.Local().Format(time.DateOnly) {
		form = "15:04"
	}
	return fmt.Sprintf(", resets %s (in %s)", local.Format(form), span(at.Sub(now)))
}

func (v limitView) String() string {
	if !v.Known {
		return v.Window + " not known: " + v.Why
	}
	return v.Window + " " + percent(*v.Utilization)
}

func limitsLine(m *governor.Meter, now time.Time) string {
	var parts []string
	for _, v := range limitsReport(m, now).Windows {
		s := v.String()
		if v.Known {
			if m.Old(now) { // use only grows until the reset
				s = v.Window + " at least " + percent(*v.Utilization)
			}
			s += resetText(v.ResetsAt, now)
		}
		parts = append(parts, s)
	}
	return strings.Join(append(parts, "read "+span(now.Sub(m.SampledAt))+" ago"), " │ ")
}

type limitsBounds struct {
	five, week float64 // 0 is not watched
	stale      time.Duration
}

func limitsWait(ctx context.Context, args []string, out, errw io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("limits wait", flag.ContinueOnError)
	var b limitsBounds
	fl.Float64Var(&b.five, "5h", 0, "end when the 5-hour window is this full, in percent")
	fl.Float64Var(&b.week, "7d", 0, "end when the 7-day window is this full, in percent")
	fl.DurationVar(&b.stale, "stale", 45*time.Minute, "give up, with exit 1, when the last reading is older than this")
	reset := fl.String("reset", "", "end five minutes after the reset of this window: 5h or 7d")
	if err := fl.Parse(args); err != nil {
		return err
	}
	set := map[string]bool{}
	fl.Visit(func(f *flag.Flag) { set[f.Name] = true })
	bounds := set["5h"] || set["7d"]
	switch {
	case fl.NArg() > 0 || bounds && set["reset"]:
		return errors.New(limitsUsage)
	case b.five < 0 || b.five > 100 || b.week < 0 || b.week > 100 || b.stale <= 0:
		return errors.New("limits wait: --5h and --7d take 0 to 100, --stale a positive duration")
	}
	w := newWaiter(limitsPoll, out, errw)
	if set["reset"] {
		look, err := limitsReset(governorMeter(home), *reset, w.now())
		if err != nil {
			return err
		}
		return w.until(ctx, look)
	}
	if !bounds { // the governor's own
		u, err := config.LoadUser(home)
		if err != nil {
			return err
		}
		r := governorRules(u.Governor)
		b.five, b.week = r.Hold5h, r.Hold7d
	}
	if b.five == 0 && b.week == 0 {
		return errors.New("limits wait: no bound to wait for; give --5h or --7d")
	}
	if governorMeter(home) == nil {
		return noMeter(home)
	}
	return w.until(ctx, limitsReached(func() *governor.Meter { return governorMeter(home) }, b, errw))
}

// limitsReached ends at a bound, the week first: it is the longer stop. A
// reading too old to trust below its bound is an error: a wait that cannot
// see must not look like one that saw nothing.
func limitsReached(read func() *governor.Meter, b limitsBounds, errw io.Writer) func(time.Time) (string, string, error) {
	var last *governor.Meter
	unknown := map[string]string{}
	return func(now time.Time) (string, string, error) {
		if m := read(); m != nil {
			last = m
		}
		if last == nil {
			return "", "", errors.New("no reading of the limits")
		}
		var state []string
		for _, c := range []struct {
			minutes int
			bound   float64
		}{{governor.SevenDays, b.week}, {governor.FiveHours, b.five}} {
			if c.bound == 0 {
				continue
			}
			v := viewOf(last, c.minutes, now)
			if v.Known && *v.Utilization >= c.bound {
				return fmt.Sprintf("%s, the bound is %s%s", v, percent(c.bound), resetText(v.ResetsAt, now)), "", nil
			}
			if v.Why != "" && v.Why != unknown[v.Window] {
				fmt.Fprintf(errw, "%s %s: not watched until it is back\n", now.Format("15:04"), v)
			}
			unknown[v.Window] = v.Why
			s := v.String()
			if v.Known {
				s += " of " + percent(c.bound)
			}
			state = append([]string{s}, state...)
		}
		if age := now.Sub(last.SampledAt); age > b.stale {
			return "", "", fmt.Errorf("the limits were last read %s ago: this wait is blind (%s)", span(age), strings.Join(state, ", "))
		}
		return "", strings.Join(state, ", "), nil
	}
}

// afterReset is how long the new window gets to show.
const afterReset = 5 * time.Minute

// limitsReset needs one reading: a window's reset does not move, and right
// after it the meter is away.
func limitsReset(m *governor.Meter, which string, now time.Time) (func(time.Time) (string, string, error), error) {
	minutes := map[string]int{"5h": governor.FiveHours, "7d": governor.SevenDays}[which]
	if minutes == 0 {
		return nil, errors.New("limits wait: --reset takes 5h or 7d")
	}
	if m == nil {
		return nil, errors.New("no reading of the limits; `ultron doctor` says what feeds them")
	}
	at := viewOf(m, minutes, now).ResetsAt
	if at == nil || at.Sub(m.SampledAt) > time.Duration(minutes)*time.Minute+time.Minute {
		return nil, fmt.Errorf("no reset time for %s in the last reading: %s", which, limitsLine(m, now))
	}
	return func(now time.Time) (string, string, error) {
		if left := at.Add(afterReset).Sub(now); left > 0 {
			return "", which + resetText(at, now), nil
		}
		return fmt.Sprintf("%s reset at %s", which, at.Local().Format("Mon 15:04")), "", nil
	}, nil
}
