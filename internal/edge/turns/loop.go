package turns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Status is what doctor shows: counts and times, never text or a path.
type Status struct {
	Since time.Time `json:"since"` // capture was switched on; zero is off
	At    time.Time `json:"at"`    // end of the last pass
	MS    int64     `json:"ms"`
	Err   string    `json:"error,omitempty"`
	Last  Stats     `json:"last"`
	Total Stats     `json:"total"` // since Since
}

// ErrStatus: nobody knows any more since when the capture is on.
var ErrStatus = errors.New("turns: status.json cannot be read; turn the capture off and, after a pass, on again to start over from then")

func statusPath(dir string) string { return filepath.Join(dir, "status.json") }

func ReadStatus(dir string) (s Status, err error) {
	b, err := os.ReadFile(statusPath(dir))
	if err != nil {
		return s, pathless(err)
	}
	return s, json.Unmarshal(b, &s)
}

// saveStatus survives a power loss: Since is nowhere else.
func saveStatus(dir string, s Status) error {
	if err := saveJSON(statusPath(dir), s, true); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Loop runs the pass inside the edge daemon: soon after a hook touched the
// wake file, and on a slow tick that closes the last answer of an idle
// session. It takes only turns said after the switch went on; older ones are
// the backfill's.
type Loop struct {
	Pass    Pass
	Enabled func() (bool, error) // read before every pass
	Log     *slog.Logger
	Poll    time.Duration // between looks at the wake file; zero is 2 s
	Gap     time.Duration // least time between passes; zero is 15 s
	Tick    time.Duration // most time between passes; zero is 2 min

	last   time.Time
	wake   time.Time
	failed string
}

// Run ends only with ctx: a failed pass never takes the daemon down.
func (l *Loop) Run(ctx context.Context) error {
	poll := orDur(l.Poll, 2*time.Second)
	for {
		l.step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

func orDur(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

func (l *Loop) now() time.Time {
	if l.Pass.Now != nil {
		return l.Pass.Now()
	}
	return time.Now()
}

// step runs a pass when one is due and reports whether it did.
func (l *Loop) step(ctx context.Context) bool {
	now := l.now()
	wakeFile := edge.TurnWakePath(l.Pass.Dir)
	var wake time.Time
	if fi, err := os.Stat(wakeFile); err == nil {
		wake = fi.ModTime()
	}
	since := now.Sub(l.last)
	if since < orDur(l.Gap, 15*time.Second) || wake.Equal(l.wake) && since < orDur(l.Tick, 2*time.Minute) {
		return false
	}
	l.last, l.wake = now, wake
	on, err := l.Enabled()
	if err != nil {
		l.report(err) // a config nobody can read may say off
		return false
	}
	st, readErr := ReadStatus(l.Pass.Dir)
	if errors.Is(readErr, fs.ErrNotExist) {
		readErr = nil
	}
	if !on {
		_ = os.Remove(wakeFile)
		if readErr != nil || !st.Since.IsZero() {
			l.report(saveStatus(l.Pass.Dir, Status{At: st.At, MS: st.MS, Last: st.Last, Total: st.Total}))
		}
		return false
	}
	if readErr != nil {
		// A new Since would skip what was said since the last pass, silently.
		l.report(fmt.Errorf("%w: %w", ErrStatus, readErr))
		return false
	}
	if err := os.MkdirAll(l.Pass.Dir, 0o700); err != nil {
		l.report(pathless(err))
		return false
	}
	if st.Since.IsZero() {
		st = Status{Since: now}
		if err := saveStatus(l.Pass.Dir, st); err != nil { // before the pass: a crash in it keeps Since
			l.report(pathless(err))
			return false
		}
	}
	if wake.IsZero() { // the hook only touches a file that is there
		if f, err := os.OpenFile(wakeFile, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			f.Close()
			if fi, err := os.Stat(wakeFile); err == nil {
				l.wake = fi.ModTime()
			}
		}
	}
	l.Pass.Since = st.Since
	start := time.Now()
	res, err := l.Pass.Run(ctx)
	if errors.Is(err, ErrBusy) || ctx.Err() != nil {
		return false
	}
	st.At, st.MS, st.Last, st.Err = now, time.Since(start).Milliseconds(), res, ""
	st.Total.add(res)
	st.Total.Files, st.Total.Unread, st.Total.Refused = res.Files, res.Unread, res.Refused
	if err != nil {
		st.Err = scanner.OneLine(err.Error(), 160)
	}
	l.report(err)
	if err := saveStatus(l.Pass.Dir, st); err != nil {
		l.report(pathless(err))
	}
	return true
}

// report logs a failure once, and its end.
func (l *Loop) report(err error) {
	msg := errText(err)
	if msg == l.failed {
		return
	}
	if err != nil {
		l.Log.Warn("turns_pass_failed", "error", msg)
	} else {
		l.Log.Info("turns_pass_recovered")
	}
	l.failed = msg
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return scanner.OneLine(err.Error(), 160)
}
