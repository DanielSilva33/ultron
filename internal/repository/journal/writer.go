package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// flock is exact on one kernel only. A host `ultron serve` and the container
// brain on one bind mount run on two, and Docker Desktop does not promise to
// carry the lock between them, so the holder also names itself in WRITER and
// keeps its mtime moving. A writer from another host or kind whose WRITER
// moves is live, whatever flock said.
const writerFile = "WRITER"

// ErrLostClaim is the error of every write after WRITER stopped naming this
// journal.
var ErrLostClaim = errors.New("lost the writer claim")

var (
	beatEvery = 10 * time.Second
	// Two missed beats plus scheduling slack. The window is the observer's
	// own elapsed time: the mtime carries the holder's clock, so its age
	// means nothing across a VM boundary.
	staleAfter = 2*beatEvery + 5*time.Second
	pollEvery  = time.Second
	pause      = time.Sleep
	now        = time.Now // the beat's clock
	readWriter = readWriterFile

	flock = func(f *os.File) error {
		return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	self = func() writer {
		w := writer{PID: os.Getpid(), Kind: "host"}
		w.Host, _ = os.Hostname()
		if _, err := os.Stat("/.dockerenv"); err == nil {
			w.Kind = "container"
		}
		return w
	}
)

type writer struct {
	Host string `json:"host"`
	PID  int    `json:"pid"`
	Kind string `json:"kind"` // host | container
}

func (w writer) String() string { return fmt.Sprintf("%s pid %d (%s)", w.Host, w.PID, w.Kind) }

func readWriterFile(dir string) (writer, time.Time, error) {
	path := filepath.Join(dir, writerFile)
	st, err := os.Stat(path)
	if err != nil {
		return writer{}, time.Time{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return writer{}, st.ModTime(), err
	}
	var w writer
	if err := json.Unmarshal(b, &w); err != nil || w.Host == "" {
		return writer{}, st.ModTime(), errors.Join(errors.New("journal: unreadable WRITER"), err)
	}
	return w, st.ModTime(), nil
}

// claim runs under flock. On one kernel flock is the truth, so a WRITER of
// the same host and kind is a crashed holder's and is taken over. Any other
// WRITER is taken over only once it has stood still for staleAfter.
func claim(dir string, me writer) error {
	w, mod, err := readWriter(dir)
	unreadable := err != nil && !errors.Is(err, fs.ErrNotExist)
	if unreadable && beating(dir, w, mod) {
		return fmt.Errorf("journal: %s is held by another writer: %w", dir, err)
	}
	if err == nil && (w.Host != me.Host || w.Kind != me.Kind) && beating(dir, w, mod) {
		return fmt.Errorf("journal: %s is held by another writer: %s", dir, w)
	}
	b, err := json.Marshal(me)
	if err != nil {
		return err
	}
	return replace(filepath.Join(dir, writerFile), append(b, '\n'))
}

// beating watches WRITER for staleAfter and reports whether it changed. A
// removed WRITER is a released claim.
func beating(dir string, w writer, mod time.Time) bool {
	for waited := time.Duration(0); waited < staleAfter; waited += pollEvery {
		pause(pollEvery)
		w2, mod2, err := readWriter(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if !mod2.Equal(mod) || w2 != w {
			return true
		}
	}
	return false
}

// owned is checked before every write: a writer that lost WRITER stops.
func (j *Journal) owned() error {
	w, _, err := readWriter(j.dir)
	if err != nil {
		return fmt.Errorf("journal: %s: %w: %w", j.dir, ErrLostClaim, err)
	}
	if w != j.me {
		return fmt.Errorf("journal: %s is held by another writer: %s: %w", j.dir, w, ErrLostClaim)
	}
	return nil
}

func (j *Journal) beat() {
	defer close(j.done)
	t := time.NewTicker(beatEvery)
	defer t.Stop()
	for {
		select {
		case <-j.stop:
			return
		case <-t.C:
			w, _, err := readWriter(j.dir)
			if err != nil {
				continue // not a lost claim: a missed beat, the next tick reads again
			}
			if w != j.me {
				return // the next write closes the journal
			}
			ts := now()
			_ = os.Chtimes(filepath.Join(j.dir, writerFile), ts, ts)
		}
	}
}

func release(dir string, me writer) {
	if w, _, err := readWriter(dir); err == nil && w == me {
		_ = os.Remove(filepath.Join(dir, writerFile))
	}
}
