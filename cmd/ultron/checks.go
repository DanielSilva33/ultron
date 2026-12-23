package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// errCheckBusy: the check runs elsewhere, by hand or in the edge agent.
var errCheckBusy = errors.New("this check is already running")

const (
	checkGap   = 30 * time.Minute // least time between two tries of a check
	checkLimit = 5 * time.Minute  // most time one may take
	checkGrace = time.Second      // to end after that, or once the agent stops
	checkPoll  = time.Minute
	lateGrace  = time.Hour // awake, for launchd to run a late backup itself
)

// checkLoop runs doctor checks inside the edge agent. What is due is read
// from the files the checks leave, so a run by hand counts, a restart repeats
// nothing and a machine that was off is caught up by one run.
type checkLoop struct {
	Checks []*agentCheck
	Signal func(ctx context.Context, req api.SignalRequest) error
	// Refused says whether why nobody took a check is news today, "" that
	// somebody did. nil: it always is.
	Refused func(check, why string) bool
	Log     *slog.Logger
	Now     func() time.Time
	// Awake runs on only while the Mac is awake and the agent up.
	Awake func() time.Duration

	Poll, Limit, Grace time.Duration
}

type agentCheck struct {
	name string // the doctor flag, and the fingerprint of its signal
	due  func(now time.Time) bool
	run  func(ctx context.Context, now time.Time) error

	left  <-chan error // the end of a try that did not stop in time
	tried time.Time
	cut   int    // tries in a row that ended without a verdict
	told  string // the UTC day the brain last heard of the failure

	// kind is the signal's when it is not the doctor's: one that passes. open
	// then says that a board may wait for that news, and passed that the last
	// try has it. sure: the check has a verdict at every try.
	kind               string
	open, passed, sure bool
}

// newCheckLoop reports failures as signals of project; "" only logs them.
func newCheckLoop(home, brain, project string, log *slog.Logger) *checkLoop {
	began := time.Now() // its difference to now is on the monotonic clock, which stops in sleep
	l := &checkLoop{Log: log, Now: time.Now, Awake: func() time.Duration { return time.Since(began) }, Poll: checkPoll, Limit: checkLimit, Grace: checkGrace}
	index := &agentCheck{name: "index", kind: domain.SignalSelfCheck}
	index.due = func(now time.Time) bool {
		if noIndex(home) {
			return index.open
		}
		return mirrorDue(home, now)
	}
	index.run = func(ctx context.Context, _ time.Time) error {
		if noIndex(home) {
			return nil
		}
		return mirrorCheck(ctx, home, brain, l.Now, io.Discard)
	}
	l.Checks = []*agentCheck{index}
	// Nobody prompts the probe, so it asks only a brain on this machine, and
	// with the agent token: whoever holds the port gets no curator's.
	if brainclient.Loopback(brain) {
		l.Checks = append(l.Checks, &agentCheck{
			name: "probe", kind: domain.SignalSelfCheck,
			due: func(now time.Time) bool { return probeDue(home, now) },
			run: func(ctx context.Context, now time.Time) error {
				c, err := agentClient(home, brain)
				if err != nil {
					return err
				}
				return probeCheck(ctx, c, home, "", now, io.Discard)
			},
		})
	}
	l.Checks = append(l.Checks, backupAlarm(home, l))
	if project != "" {
		b := &checkBoards{Home: home, Brain: brain, Named: project, Log: log, Now: func() time.Time { return l.Now() }}
		l.Signal, l.Refused = b.Signal, b.refused
		for _, c := range l.Checks {
			c.open = b.waits(c.name)
		}
	}
	return l
}

// backupWatch reads what the backup runs left.
type backupWatch struct {
	home string
	loop *checkLoop
	late atomic.Int64 // when on Awake a copy was first seen late, 0: none is; a run left behind may read it
}

// backupAlarm is due only with news for the board: a failure not told today,
// or its end. A late copy is no news until launchd had its turn, nor while
// a run is at work, and neither is it an end then: an open item stays. Whether a run was cut is left to
// run, which is bounded: its lock may be on a volume that does not answer.
func backupAlarm(home string, l *checkLoop) *agentCheck {
	w := &backupWatch{home: home, loop: l}
	c := &agentCheck{name: "backup", kind: domain.SignalBackup, sure: true}
	c.due = func(now time.Time) bool {
		b, fault, clean := w.look(func(string) bool { return true })
		if fault != "" || b.atWork {
			return c.told != now.UTC().Format(time.DateOnly)
		}
		return clean && c.open
	}
	c.run = func(context.Context, time.Time) error {
		switch _, fault, clean := w.look(backup.Running); {
		case fault != "":
			return errors.New(fault)
		case !clean:
			return errCheckBusy
		}
		return nil
	}
	return c
}

// look has a fault when the board is to hear of one, and clean when nothing
// is wrong for sure, as without a backup block.
func (w *backupWatch) look(running func(dumpDir string) bool) (b backupLook, fault string, clean bool) {
	u, err := config.LoadUser(w.home)
	if err != nil { // the other checks say so
		return b, "", false
	}
	if len(u.Backup) == 0 {
		return b, "", true
	}
	userHome, err := os.UserHomeDir()
	if err == nil {
		b, err = lookAtBackup(w.home, userHome, w.loop.Now(), running)
	}
	switch {
	case err != nil:
		return b, err.Error(), false
	case b.Failed == "" && b.Overdue():
		if !w.turn() || b.atWork {
			return b, "", false
		}
	default:
		w.late.Store(0)
	}
	return b, b.fault, b.fault == "" && !b.atWork && len(b.Never) == 0
}

// turn says that launchd had its turn since the copy was first seen late.
func (w *backupWatch) turn() bool {
	awake := int64(w.loop.Awake()) + 1 // 0 is not late
	w.late.CompareAndSwap(0, awake)
	return awake-w.late.Load() >= int64(lateGrace)
}

// noIndex: the operator took the block out of config.json, so nothing is left to check.
func noIndex(home string) bool {
	u, err := config.LoadUser(home)
	return err == nil && len(u.Index) == 0
}

// probeDue: yesterday has no answer yet. Earlier days are never asked for:
// the index has moved on, and one probe is enough after a pause.
func probeDue(home string, now time.Time) bool {
	ds, err := readProbes(home, "", now)
	return err != nil || len(ds) == 0 || ds[0].Day != now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
}

// mirrorDue: an index run ended since the last check, which is over
// checkGap old. The run's end is kept to the second.
func mirrorDue(home string, now time.Time) bool {
	q, err := config.ReadQuarantines(config.QuarantinesPath(home))
	if err == nil && q.At.IsZero() {
		return false
	}
	m, merr := readMirror(home)
	if err != nil || merr != nil || m.At.After(now) { // the clock was set back
		return true
	}
	return now.Sub(m.At) >= checkGap && !q.At.Before(m.At.Truncate(time.Second))
}

// Run ends only with ctx: a failed check never takes the daemon down.
func (l *checkLoop) Run(ctx context.Context) error {
	for {
		l.step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(l.Poll):
		}
	}
}

func (l *checkLoop) step(ctx context.Context) {
	for _, c := range l.Checks {
		now := l.Now().Round(0) // the wall clock: the other one stops in sleep
		if age := now.Sub(c.tried); age >= 0 && age < checkGap {
			continue
		}
		if !c.due(now) {
			if c.passed && c.open { // no board took that yet
				c.tried = now
				l.over(ctx, c)
			}
			continue
		}
		c.tried = now
		err := l.bounded(ctx, c, now)
		if ctx.Err() != nil {
			return
		}
		if !errors.Is(err, errCheckBusy) {
			l.report(ctx, c, err)
		}
	}
}

// bounded waits no longer than Limit and Grace, also for a file read that
// does not end. A check left behind keeps its lock, which would read as one
// running elsewhere: until it ends no second one starts, and each try fails.
func (l *checkLoop) bounded(ctx context.Context, c *agentCheck, now time.Time) error {
	if c.left != nil {
		select {
		case <-c.left:
			c.left = nil
		default:
			return errors.New("the check did not stop: an earlier try still runs")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, l.Limit)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- c.run(ctx, now)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return err
	case <-time.After(l.Grace):
		c.left = done
		return fmt.Errorf("the check did not stop: %w", ctx.Err())
	}
}

// report signals a failure once a UTC day until the check passes. A try cut
// before its verdict, as by a sleep, tells nothing alone: the second does.
func (l *checkLoop) report(ctx context.Context, c *agentCheck, err error) {
	if err == nil {
		c.cut, c.told, c.passed = 0, "", true
		l.Log.Info("check_passed", "check", c.name)
		if c.open {
			l.over(ctx, c)
		}
		return
	}
	c.passed = false
	l.Log.Warn("check_failed", "check", c.name, "error", scanner.OneLine(err.Error(), 300))
	if c.sure || !c.due(l.Now()) {
		c.cut = 0
	} else if c.cut++; c.cut < 2 {
		return
	}
	day := l.Now().UTC().Format(time.DateOnly)
	if c.told == day {
		return
	}
	c.open = c.kind != "" // whatever comes back: the answer may be lost
	if l.tell(ctx, c, api.SignalRequest{}) {
		c.told = day
	}
}

func (l *checkLoop) over(ctx context.Context, c *agentCheck) {
	c.open = !l.tell(ctx, c, api.SignalRequest{Over: true})
}

// tell is true when there is nothing more to say today.
func (l *checkLoop) tell(ctx context.Context, c *agentCheck, req api.SignalRequest) bool {
	if l.Signal == nil {
		return true
	}
	req.Fingerprint, req.Kind = c.name, or(c.kind, domain.SignalDoctor)
	why := ""
	err := l.Signal(ctx, req)
	if err != nil {
		why = scanner.OneLine(err.Error(), 300)
	}
	if news := l.Refused == nil || l.Refused(c.name, why); news && err != nil {
		l.Log.Warn("check_signal_failed", "check", c.name, "error", why)
	}
	return err == nil
}
