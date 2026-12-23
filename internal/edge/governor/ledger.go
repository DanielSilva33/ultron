package governor

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// Grace is how long a spawn the hook let through counts as live before
// the state lists its run: hook, spool, shipper, brain and the writer's
// pass take a few seconds. A call that never became a run frees its place
// after it.
const Grace = 30 * time.Second

// WokenFor is how long a woken agent is taken for a working one with no
// word from the brain: it may think for minutes before its first event.
const WokenFor = 30 * time.Minute

// Started is a spawn the hook let through. To is the agent it woke.
type Started struct {
	TS time.Time `json:"ts"`
	To string    `json:"to,omitempty"`
}

const ledgerName = "governor-spawns.jsonl"

func LedgerPath(home string) string { return filepath.Join(home, "state", ledgerName) }

// ledger is the short list of the last spawns. Its lock is held from the
// read to the append, so parallel hooks of one turn count each other. It
// is trimmed in place, never renamed: the lock is on the file itself.
type ledger struct{ f *os.File }

func openLedger(path string) (*ledger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	// Blocking: the caller's budget bounds it.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return &ledger{f}, nil
}

func (l *ledger) close() { l.f.Close() } // drops the lock

// recent returns the spawns that still count at now, and how many lines
// the file holds.
func (l *ledger) recent(now time.Time) (out []Started, lines int, err error) {
	b, err := io.ReadAll(io.NewSectionReader(l.f, 0, maxStateBytes))
	for line := range bytes.Lines(b) {
		lines++
		var s Started
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		if age := now.Sub(s.TS); (age <= Grace || s.To != "" && age <= WokenFor) && age >= -maxSkew {
			out = append(out, s)
		}
	}
	return out, lines, err
}

func (l *ledger) add(ss ...Started) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, s := range ss {
		if err := enc.Encode(s); err != nil {
			return err
		}
	}
	_, err := l.f.Write(b.Bytes())
	return err
}

// RecentSpawns reads the spawns that still count, for `governor status`.
func RecentSpawns(home string, now time.Time) []Started {
	l, err := openLedger(LedgerPath(home))
	if err != nil {
		return nil
	}
	defer l.close()
	out, _, _ := l.recent(now)
	return out
}

// trimLedger drops the spawns that no longer count.
func trimLedger(path string, now time.Time) error {
	if _, err := os.Stat(path); err != nil {
		return nil // nothing was let through yet
	}
	l, err := openLedger(path)
	if err != nil {
		return err
	}
	defer l.close()
	keep, lines, err := l.recent(now)
	if err != nil || len(keep) == lines {
		return err
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	return l.add(keep...)
}

// working: the hook let a message wake id, and no end since is known.
func (s *State) working(id string) bool {
	return slices.ContainsFunc(s.Recent, func(r Started) bool {
		return r.To == id && (s.Board == nil || !slices.ContainsFunc(s.Board.Done, func(a Agent) bool {
			return a.ID == id && a.EndedAt != nil && a.EndedAt.After(r.TS)
		}))
	})
}

// Starting counts the recent spawns the board does not show yet. Each is
// paired with the earliest run that started after it; a woken agent with
// its own id, live or ended since.
func (b *Board) Starting(recent []Started, now time.Time) int {
	runs := slices.Concat(b.Agents, b.Done)
	slices.SortStableFunc(runs, func(a, z Agent) int { return a.StartedAt.Compare(z.StartedAt) })
	used := make([]bool, len(runs))
	n := 0
	for _, s := range recent {
		if now.Sub(s.TS) > Grace {
			continue
		}
		i := 0
		for ; i < len(runs); i++ {
			r := runs[i]
			seen := !r.StartedAt.Before(s.TS.Truncate(time.Millisecond)) // the brain's clock step
			if s.To != "" {
				seen = r.ID == s.To && (r.EndedAt == nil || r.EndedAt.After(s.TS))
			}
			if seen && !used[i] {
				used[i] = true
				break
			}
		}
		if i == len(runs) {
			n++
		}
	}
	return n
}
