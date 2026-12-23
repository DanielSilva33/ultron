package backup

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// State is what the runs leave for `ultron doctor` and the edge agent.
type State struct {
	Started time.Time            `json:"started"`
	Ended   time.Time            `json:"ended,omitzero"`  // zero: it still runs, or it was cut
	Error   string               `json:"error,omitempty"` // of the last run that ended; no secret
	Good    map[string]time.Time `json:"good,omitempty"`  // the last good copy of each set
}

const (
	errorMax = 400
	cutRun   = "it was cut before its end"
)

// StatePath is the file of the State, 0600.
func StatePath(home string) string { return filepath.Join(home, "state", "backup.json") }

// ReadState is the zero State before the first run.
func ReadState(home string) (s State, err error) {
	b, err := os.ReadFile(StatePath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

// ReadRun is the State, and whether the run it speaks of is at work, by
// running. One that ends between the two looks was not cut, so what was read
// first counts only if it is still there after the second.
func ReadRun(home string, running func() bool) (s State, atWork bool, err error) {
	was, err := ReadState(home)
	if err != nil || !was.Unended() || running() {
		return was, was.Unended(), err
	}
	s, err = ReadState(home)
	return s, s.Unended() && !s.Started.Equal(was.Started), err
}

func (s State) write(home string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return config.WriteSecret(StatePath(home), append(b, '\n'))
}

// Record writes the State of one run as it goes. Its caller holds the Lock.
type Record struct {
	home string
	now  func() time.Time
	s    State
	err  error // the first write that failed
}

// Begin says that a run started. Until End the verdict of the run before
// stands, and one that never got to End was cut.
func Begin(home string, now func() time.Time) *Record {
	r := &Record{home: home, now: now}
	r.s, _ = ReadState(home) // one that cannot be read is written anew
	if !r.s.Started.IsZero() && r.s.Ended.IsZero() {
		r.s.Error = cutRun
	}
	if r.s.Good == nil {
		r.s.Good = map[string]time.Time{}
	}
	r.s.Started, r.s.Ended = now(), time.Time{}
	r.keep()
	return r
}

func (r *Record) keep() { r.err = errors.Join(r.err, r.s.write(r.home)) }

// Good is for Plan.Good: a run cut later keeps what it did.
func (r *Record) Good(set string) {
	r.s.Good[set] = r.now()
	r.keep()
}

// End takes the result of the run. Whatever a tool printed, none of secrets
// gets into the file.
func (r *Record) End(run error, secrets ...string) error {
	r.s.Ended, r.s.Error = r.now(), ""
	if run != nil {
		text := strings.Join(strings.FieldsFunc(run.Error(), func(c rune) bool { return c == '\n' || c == '\r' }), "; ")
		for _, x := range secrets {
			if x != "" {
				text = strings.ReplaceAll(text, x, "[secret]")
			}
		}
		r.s.Error = scanner.OneLine(text, errorMax)
		if r.s.Error == "" {
			r.s.Error = "it failed and gave no reason"
		}
	}
	r.keep()
	return r.err
}

// Unended says that a run began and left no end: it is at work, or was cut.
func (s State) Unended() bool { return !s.Started.IsZero() && s.Ended.IsZero() }

// lateAfter is the age at which a copy is late, in hours of the wall: a Mac
// that was off or asleep has an old copy all the same.
func lateAfter(every time.Duration) time.Duration { return max(24*time.Hour, 4*every) }

// clockSlack is how far a clock may be set back and its stamps still count.
const clockSlack = time.Hour

// older has a moment of the future, from a clock set back since, as old: its
// true age is not known.
func older(now, at time.Time, than time.Duration) bool {
	age := now.Sub(at)
	return age > than || age < -clockSlack
}

// Verdict is what a State says of the sets a home asks for.
type Verdict struct {
	Failed string   // the last run failed or was cut
	Late   []string // sets whose last good copy is too old
	Never  []string // sets with none yet
	None   bool     // no set has one, and the job is there for too long
	Since  time.Time
	Oldest time.Time
}

// Judge takes every as the job's interval, 0 when it has none that is known,
// and since as the install of the job. A set with no copy beside others that
// have one was added after the last run, so it is not late before they are.
func (s State) Judge(sets []string, every time.Duration, since, now time.Time, running bool) Verdict {
	v := Verdict{Since: since}
	switch {
	case s.Unended() && !running:
		v.Failed = cutRun
	case s.Error != "":
		v.Failed = s.Error
	}
	all := withDump(sets)
	for _, set := range all {
		good, ok := s.Good[set]
		if !ok {
			v.Never = append(v.Never, set)
			continue
		}
		if older(now, good, lateAfter(every)) {
			v.Late = append(v.Late, set)
		}
		if v.Oldest.IsZero() || good.Before(v.Oldest) {
			v.Oldest = good
		}
	}
	v.None = len(v.Never) == len(all) && older(now, since, lateAfter(every))
	return v
}

func withDump(sets []string) []string { return append([]string{config.DumpSet}, sets...) }

// Due says whether the job has something to do: a run that is no good, or a
// set whose copy is not younger than every. launchd starts it every so long
// after the last start and a copy is made later than that, hence the sixth.
func (s State) Due(sets []string, every time.Duration, now time.Time) bool {
	if s.Unended() || s.Error != "" {
		return true
	}
	for _, set := range withDump(sets) {
		if good, ok := s.Good[set]; !ok || older(now, good, every-every/6) {
			return true
		}
	}
	return false
}

// Overdue says that a copy is late or missing for too long. launchd may still
// make up for it, unlike for a run that failed.
func (v Verdict) Overdue() bool { return v.None || len(v.Late) > 0 }

// Fault is one line, "" when nothing is wrong. at shows a moment.
func (v Verdict) Fault(s State, at func(time.Time) string) string {
	var all []string
	if v.Failed != "" {
		all = append(all, "the last backup run, of "+at(s.Started)+", is no good: "+v.Failed)
	}
	if len(v.Late) > 0 {
		all = append(all, "late is the copy of "+strings.Join(v.Late, ", ")+", the oldest of "+at(v.Oldest))
	}
	switch {
	case v.None && v.Failed == "":
		all = append(all, "no set has a good copy on record, and the job is there since "+at(v.Since))
	case v.Failed != "":
		for _, set := range v.Never {
			all = append(all, "set "+set+" has no good copy at all")
		}
	}
	return strings.Join(all, "; ")
}
