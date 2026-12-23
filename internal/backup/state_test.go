package backup

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

type clock struct{ at time.Time }

func newClock() *clock                 { return &clock{time.Date(2026, 12, 21, 3, 20, 0, 0, time.UTC)} }
func (c *clock) now() time.Time        { return c.at }
func (c *clock) after(d time.Duration) { c.at = c.at.Add(d) }

func judge(t *testing.T, home string, c *clock, running bool) (Verdict, string) {
	t.Helper()
	s, err := ReadState(home)
	if err != nil {
		t.Fatal(err)
	}
	v := s.Judge([]string{"notes"}, 6*time.Hour, c.now(), c.now(), running)
	return v, v.Fault(s, func(at time.Time) string { return at.UTC().Format("01-02 15:04") })
}

func TestStateOfTheBackupRuns(t *testing.T) {
	home, c := t.TempDir(), newClock()
	want := func(step, fault string, running bool) {
		t.Helper()
		if _, got := judge(t, home, c, running); got != fault {
			t.Errorf("%s: %q, want %q", step, got, fault)
		}
	}
	good := func() {
		r := Begin(home, c.now)
		r.Good("db")
		r.Good("notes")
		if err := r.End(nil); err != nil {
			t.Fatal(err)
		}
	}
	if v, fault := judge(t, home, c, false); fault != "" || !slices.Equal(v.Never, []string{"db", "notes"}) {
		t.Errorf("before the first run: %+v %q", v, fault)
	}
	good()
	want("after a good run", "", false)
	if fi, err := os.Stat(StatePath(home)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v, want 0600", fi, err)
	}

	c.after(6 * time.Hour)
	r := Begin(home, c.now)
	want("while it runs", "", true)
	r.Good("notes")
	want("killed", "the last backup run, of 12-21 09:20, is no good: it was cut before its end", false)
	r = Begin(home, c.now)
	want("the run after a killed one, still at work", "the last backup run, of 12-21 09:20, is no good: it was cut before its end", true)
	r.Good("notes")
	if err := r.End(errors.Join(errors.New("dump: connection refused"), errors.New("prune dumps: no"))); err != nil {
		t.Fatal(err)
	}
	failed := "the last backup run, of 12-21 09:20, is no good: dump: connection refused; prune dumps: no"
	want("a failed run", failed, false)
	Begin(home, c.now)
	want("a failure stands while the next run works", failed, true)
	c.after(18*time.Hour + time.Minute)
	want("and the set it left out grows old",
		"the last backup run, of 12-21 09:20, is no good: it was cut before its end; late is the copy of db, the oldest of 12-21 03:20", false)
	good()
	want("a good run clears it", "", false)
}

// A copy is late by the wall alone, in days or in four intervals of the job.
func TestWhenACopyIsLate(t *testing.T) {
	now := newClock().now()
	at := func(ages ...time.Duration) (s State) {
		s.Good = map[string]time.Time{}
		for i, a := range ages {
			s.Good[[]string{"db", "notes"}[i]] = now.Add(-a)
		}
		return s
	}
	const day, month = 24 * time.Hour, 30 * 24 * time.Hour
	for name, c := range map[string]struct {
		s            State
		every, since time.Duration
		late, never  []string
		none         bool
	}{
		"a day":                 {at(day, day), 6 * time.Hour, month, nil, nil, false},
		"over a day":            {at(day+time.Second, day), 6 * time.Hour, month, []string{"db"}, nil, false},
		"a daily job":           {at(4*day, 4*day), day, month, nil, nil, false},
		"a daily job, stopped":  {at(4*day+time.Second, day), day, month, []string{"db"}, nil, false},
		"an hourly job":         {at(23*time.Hour, day), time.Hour, month, nil, nil, false},
		"no interval":           {at(day+time.Second, day), 0, month, []string{"db"}, nil, false},
		"a set added since":     {at(day), 6 * time.Hour, month, nil, []string{"notes"}, false},
		"none, a new job":       {State{}, 6 * time.Hour, day, nil, []string{"db", "notes"}, false},
		"none, an old job":      {State{}, 6 * time.Hour, day + time.Second, nil, []string{"db", "notes"}, true},
		"none, a daily job":     {State{}, day, 4 * day, nil, []string{"db", "notes"}, false},
		"the clock corrected":   {at(-time.Hour, 0), 6 * time.Hour, month, nil, nil, false},
		"the clock set back":    {at(-time.Hour-time.Second, 0), 6 * time.Hour, month, []string{"db"}, nil, false},
		"set back, no copy yet": {State{}, 6 * time.Hour, -day, nil, []string{"db", "notes"}, true},
	} {
		v := c.s.Judge([]string{"notes"}, c.every, now.Add(-c.since), now, false)
		if !slices.Equal(v.Late, c.late) || !slices.Equal(v.Never, c.never) || v.None != c.none || v.Failed != "" {
			t.Errorf("%s: %+v", name, v)
		}
		if fault := v.Fault(c.s, time.Time.String); (fault != "") != (c.late != nil || c.none) {
			t.Errorf("%s: %q", name, fault)
		}
	}
}

// The job runs at every login too, and does nothing then with young copies.
func TestWhenTheJobIsDue(t *testing.T) {
	now := newClock().now()
	good := func(age time.Duration) State {
		at := now.Add(-age)
		return State{Started: at, Ended: at, Good: map[string]time.Time{"db": at, "notes": at}}
	}
	with := func(s State, f func(*State)) State { f(&s); return s }
	for name, c := range map[string]struct {
		s     State
		every time.Duration
		want  bool
	}{
		"no state":                        {State{}, 6 * time.Hour, true},
		"a login two hours after":         {good(2 * time.Hour), 6 * time.Hour, false},
		"launchd's next start":            {good(6*time.Hour - 20*time.Minute), 6 * time.Hour, true},
		"the next morning":                {good(19 * time.Hour), 6 * time.Hour, true},
		"a month off":                     {good(30 * 24 * time.Hour), 6 * time.Hour, true},
		"the clock set back":              {good(-3 * time.Hour), 6 * time.Hour, true},
		"a daily job":                     {good(19 * time.Hour), 24 * time.Hour, false},
		"a job with no interval":          {good(time.Minute), 0, true},
		"one set with no copy":            {with(good(time.Hour), func(s *State) { delete(s.Good, "notes") }), 6 * time.Hour, true},
		"one set with an old one":         {with(good(time.Hour), func(s *State) { s.Good["notes"] = now.Add(-7 * time.Hour) }), 6 * time.Hour, true},
		"a failed run with all sets good": {with(good(time.Hour), func(s *State) { s.Error = "prune dumps: no" }), 6 * time.Hour, true},
		"a cut one":                       {with(good(time.Hour), func(s *State) { s.Ended = time.Time{} }), 6 * time.Hour, true},
	} {
		if got := c.s.Due([]string{"notes"}, c.every, now); got != c.want {
			t.Errorf("%s: due %v, want %v", name, got, c.want)
		}
	}
}

// A run that ends between the look at its state and the one at its lock was
// not cut, nor is the one after it.
func TestARunThatEndsWhileLookedAt(t *testing.T) {
	home, c := t.TempDir(), newClock()
	for name, x := range map[string]struct {
		meanwhile func(*Record) bool // what the lock says
		failed    string
		atWork    bool
	}{
		"still at work": {func(*Record) bool { return true }, "", true},
		"cut":           {func(*Record) bool { return false }, cutRun, false},
		"ended":         {func(r *Record) bool { _ = r.End(nil); return false }, "", false},
		"the next one at work": {func(r *Record) bool {
			_ = r.End(nil)
			c.after(time.Second)
			Begin(home, c.now)
			return false
		}, "", true},
	} {
		_ = Begin(home, c.now).End(nil)
		c.after(time.Minute)
		r := Begin(home, c.now)
		s, atWork, err := ReadRun(home, func() bool { return x.meanwhile(r) })
		if v := s.Judge(nil, 0, c.now(), c.now(), atWork); err != nil || v.Failed != x.failed || atWork != x.atWork {
			t.Errorf("%s: %q, at work %v, %v", name, v.Failed, atWork, err)
		}
	}
}

func TestTheStateHoldsNoSecret(t *testing.T) {
	home, c := t.TempDir(), newClock()
	const typed, key = "plain horse words", "AKIA" + "IOSFODNN7EXAMPLE"
	for _, text := range []string{"restic: wrong password " + typed, "restic: key " + key, "first\nsecond " + key} {
		if err := Begin(home, c.now).End(errors.New(text), "", typed); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(StatePath(home))
		if strings.Contains(string(b), typed) || strings.Contains(string(b), key) {
			t.Errorf("%q left %s", text, b)
		}
		if _, fault := judge(t, home, c, false); fault == "" {
			t.Errorf("%q: the failure is gone with its words", text)
		}
	}
	// A file that cannot be read is an error, and the next run mends it.
	if err := os.WriteFile(StatePath(home), []byte(`{"started":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(home); err == nil {
		t.Error("half a file was read as a state")
	}
	_ = Begin(home, c.now).End(nil)
	if s, err := ReadState(home); err != nil || s.Ended.IsZero() {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestRunningSeesTheLock(t *testing.T) {
	dir := t.TempDir()
	if Running(dir) {
		t.Error("running without a lock file")
	}
	l, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !Running(dir) {
		t.Error("a held lock is not seen")
	}
	l.Close()
	if Running(dir) {
		t.Error("a lock let go is still seen")
	}
	if l, err = Lock(dir); err != nil {
		t.Fatalf("the look kept the lock: %v", err)
	}
	l.Close()
}

// The set that was copied is good, the ones that failed are not.
func TestARunNamesTheSetsItCopied(t *testing.T) {
	bin, notes := filepath.Join(t.TempDir(), "restic"), t.TempDir()
	write(t, bin, "#!/bin/sh\necho '{\"message_type\":\"summary\",\"snapshot_id\":\"abcdef0123\"}'\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	var good []string
	p := Plan{Repo: Repo{Bin: bin, Repository: t.TempDir(), Host: "mac-1", Home: t.TempDir(), CacheDir: t.TempDir(), Secrets: Secrets{Password: "x"}},
		DB: DB{URL: "postgres://nobody@127.0.0.1:1/none"}, DumpDir: t.TempDir(), KeepDumps: 1, Log: slog.New(slog.DiscardHandler), Now: time.Now,
		Sets: []config.BackupSet{{Name: "gone", Paths: []string{filepath.Join(notes, "none")}}, {Name: "notes", Paths: []string{notes}}},
		Good: func(set string) { good = append(good, set) }}
	if err := p.Run(context.Background()); err == nil || !slices.Equal(good, []string{"notes"}) {
		t.Errorf("%v, good %q; want an error and only notes", err, good)
	}
}
