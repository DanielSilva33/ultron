// Package sessionfile is the session lifecycle state `ultron hook` keeps on
// the host: the halt switch, and per orchestrator project the session that
// holds the role and the last brief it was given. It needs no brain.
package sessionfile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const (
	maxEnded  = 8
	maxReason = 200
	maxFile   = 64 << 10
)

// Store is rooted at the Ultron home.
type Store struct{ Home string }

// State is one project's record.
type State struct {
	Gen      int       `json:"gen"`
	Holder   string    `json:"holder,omitempty"` // the session the last brief went to
	Rendered time.Time `json:"rendered,omitempty"`
	// Ended are the last sessions whose SessionEnd this host saw: the brain
	// learns of an end later than the next SessionStart does.
	Ended   []string `json:"ended,omitempty"`
	Summary *Summary `json:"summary,omitempty"`
}

// Summary is the verdict on a session's last compaction summary.
type Summary struct {
	Session string    `json:"session"`
	At      time.Time `json:"at"`
	Reason  string    `json:"reason"`
}

// HasEnded reports a session this host saw end.
func (s State) HasEnded(session string) bool { return slices.Contains(s.Ended, session) }

// End records session as ended, keeping the newest few.
func (s *State) End(session string) {
	if session == "" || s.HasEnded(session) {
		return
	}
	s.Ended = append(s.Ended, session)
	if n := len(s.Ended); n > maxEnded {
		s.Ended = s.Ended[n-maxEnded:]
	}
}

// Revive forgets an end: the session started again (a resume).
func (s *State) Revive(session string) {
	s.Ended = slices.DeleteFunc(s.Ended, func(e string) bool { return e == session })
}

func (s Store) dir() string { return filepath.Join(s.Home, "session") }

func (s Store) base(slug string) string {
	return filepath.Join(s.dir(), url.PathEscape(strings.ToLower(slug)))
}

// BriefPath is where the last brief given to slug's session is kept.
func (s Store) BriefPath(slug string) string { return s.base(slug) + ".brief" }

// RecordPath is where slug's record is kept.
func (s Store) RecordPath(slug string) string { return s.base(slug) + ".json" }

// Load returns the zero State when none was written yet.
func (s Store) Load(slug string) (State, error) {
	var st State
	b, err := readSmall(s.RecordPath(slug))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func (s Store) Save(slug string, st State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	return config.WriteSecret(s.RecordPath(slug), append(b, '\n'))
}

// ErrBusy is Update giving up on a lock somebody keeps.
var ErrBusy = errors.New("session record: locked by another process")

// lockWait bounds the wait for the lock: a hook must never hang.
var lockWait = time.Second

// Update changes slug's record under a lock: it loads the record, lets fn
// change it and saves it. An error from fn leaves the record as it was.
// Every change goes through here, so two hooks cannot lose each other's.
func (s Store) Update(slug string, fn func(*State) error) error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	// Never through a symlink, and never waiting on a FIFO's writer.
	lock, err := os.OpenFile(s.base(slug)+".lock", os.O_RDONLY|os.O_CREATE|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // closing releases the lock
	if fi, err := lock.Stat(); err != nil || !fi.Mode().IsRegular() {
		return errors.New("session record: the lock is not a regular file")
	}
	for deadline := time.Now().Add(lockWait); ; time.Sleep(5 * time.Millisecond) {
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return ErrBusy
		}
	}
	st, err := s.Load(slug)
	if err != nil {
		return err
	}
	if err := fn(&st); err != nil {
		return err
	}
	return s.Save(slug, st)
}

func (s Store) SaveBrief(slug, text string) error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	return config.WriteSecret(s.BriefPath(slug), []byte(text))
}

// Halt is the halt switch: a file, so it works with the brain down.
type Halt struct {
	At     time.Time
	Reason string
}

func (s Store) haltPath() string { return filepath.Join(s.Home, "halt") }

// Halted reads the switch. An unreadable or malformed file still halts:
// the switch fails closed.
func (s Store) Halted() (Halt, bool) {
	b, err := readSmall(s.haltPath())
	if errors.Is(err, fs.ErrNotExist) {
		return Halt{}, false
	}
	var h Halt
	ts, reason, _ := strings.Cut(strings.TrimSpace(string(b)), "\t")
	if err == nil {
		h.At, _ = time.Parse(time.RFC3339, ts)
		h.Reason = cleanReason(reason)
	}
	return h, true
}

// SetHalt writes the switch; the reason is one scanned line.
func (s Store) SetHalt(now time.Time, reason string) (Halt, error) {
	h := Halt{At: now.UTC().Truncate(time.Second), Reason: cleanReason(reason)}
	return h, config.WriteSecret(s.haltPath(), []byte(h.At.Format(time.RFC3339)+"\t"+h.Reason+"\n"))
}

// ClearHalt reports whether a switch was set.
func (s Store) ClearHalt() (bool, error) {
	err := os.Remove(s.haltPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if scanner.Bidi(r) {
			return -1
		}
		return r
	}, s)
	return scanner.OneLine(s, maxReason)
}

func readSmall(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxFile {
		return nil, errors.New(path + ": not a small regular file")
	}
	return os.ReadFile(path)
}
