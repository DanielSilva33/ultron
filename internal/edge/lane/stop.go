package lane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// JournalPath is the journal of the project whose folder is dir.
func JournalPath(dir string) string { return filepath.Join(dir, "journal.jsonl") }

func journalOf(dir string) Journal { return Journal{Path: JournalPath(dir)} }

// Resume lets the project whose folder is dir start again. The lane's own
// reasons to stop count anew, or it would stop at once.
func Resume(dir string, now time.Time) (was string, err error) {
	if was, err = Stopped(dir); err != nil || was == "" {
		return was, err
	}
	if err := journalOf(dir).Append(Entry{At: now, Kind: EntryResume}); err != nil {
		return was, err
	}
	return was, os.Remove(stopPath(dir))
}

// Kill ends the project's executor and what it runs, by the journal alone:
// it needs neither the brain nor an executor that answers. The halt or stop
// file must be there first, or a new one starts behind it.
func Kill(ctx context.Context, dir string, grace time.Duration) (killed []string, err error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	es, err := journalOf(dir).Read()
	t := Fold(es, time.Now())
	var (
		wg                     sync.WaitGroup
		session, runners, hand bool
	)
	if o := t.Open; o != nil {
		wg.Go(func() { session = KillGroup(o.PID, o.Born, grace) })
	}
	if x := t.Executor; x != nil && x.PID != os.Getpid() && x.Born != "" && Born(x.PID) == x.Born {
		runners = true
		wg.Go(func() { killExecutor(ctx, x.PID, x.Born, grace) })
	}
	if s := byHand(es); s != nil && s.PID != os.Getpid() && s.Born != "" && Born(s.PID) == s.Born {
		hand = true
		wg.Go(func() { killExecutor(ctx, s.PID, s.Born, grace) })
	}
	wg.Wait()
	// One it was starting has a line by now, or a folder in dir.
	if again, _ := journalOf(dir).Read(); len(again) > len(es) {
		if o := Fold(again, time.Now()).Open; o != nil && (t.Open == nil || o.Session != t.Open.Session) {
			session = KillGroup(o.PID, o.Born, 0) || session
		}
	}
	n, serr := Sweep(ctx, dir)
	if session {
		killed = append(killed, "its session")
	}
	if runners {
		killed = append(killed, "its executor")
	}
	if hand {
		killed = append(killed, "a send by hand")
	}
	if n > 0 {
		killed = append(killed, fmt.Sprintf("%d processes left behind", n))
	}
	return killed, errors.Join(err, serr)
}

// killExecutor stops pid and its children. A gate is one, and an executor
// that hangs would not pass the signal on.
func killExecutor(ctx context.Context, pid int, born string, grace time.Duration) {
	kids, _ := exec.CommandContext(ctx, "/usr/bin/pgrep", "-P", strconv.Itoa(pid)).Output()
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for _, f := range strings.Fields(string(kids)) {
		if kid, err := strconv.Atoi(f); err == nil && kid > 1 {
			_ = syscall.Kill(kid, syscall.SIGTERM)
		}
	}
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if Born(pid) != born {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// statusMost bounds the items a status names, the newest first.
const statusMost = 8

// last is when the journal last had something of the item to show.
func (it ItemTally) last() time.Time {
	if it.Asked.After(it.At) {
		return it.Asked
	}
	return it.At
}

// Status is the project as its journal has it, one line and one per item.
func Status(project, dir string, now time.Time) ([]string, error) {
	es, err := journalOf(dir).Read()
	if err != nil {
		return nil, err
	}
	t := Fold(es, now)
	why, err := Stopped(dir)
	if err != nil {
		return nil, err
	}
	head := "lane " + project + " · "
	if x := t.Executor; x != nil && x.Born != "" && Born(x.PID) == x.Born {
		head += "running"
	} else {
		head += "no executor"
	}
	if why != "" {
		head += " · stopped: " + why
	}
	if m := t.Meter; !m.At.IsZero() {
		head += fmt.Sprintf(" · 5h %.0f%% 7d %.0f%%, %s ago", m.FiveHour, m.SevenDay, now.Sub(m.At).Round(time.Second))
	}
	out := []string{head}
	if o := t.Open; o != nil {
		out = append(out, fmt.Sprintf("  %s %s session for %s, pid %d", o.Item, o.Role, now.Sub(o.At).Round(time.Second), o.PID))
	}
	ids := slices.SortedFunc(maps.Keys(t.Items), func(a, b string) int { return t.Items[b].last().Compare(t.Items[a].last()) })
	for i, id := range ids {
		if i == statusMost {
			out = append(out, fmt.Sprintf("  and %d older items", len(ids)-i))
			break
		}
		it := t.Items[id]
		s := fmt.Sprintf("%s · %d attempts · %d tokens", id, it.Attempts, it.Tokens)
		if !it.Asked.IsZero() {
			s += fmt.Sprintf(" · asked you at %s: ultron item show %s", it.Asked.UTC().Format("2006-01-02 15:04Z"), id)
		}
		switch { // beside a question too: the brain may not have taken its reason
		case it.Landed:
			s += " · landed"
		case it.NotRuns > 0:
			s += fmt.Sprintf(" · the gate did not run %d times: %s", it.NotRuns, it.NotRunWhy)
		case it.NotStarts > 0:
			s += fmt.Sprintf(" · %d starts failed before their session: %s", it.NotStarts, it.NotStartWhy)
		case it.Pending:
			s += " · its head waits for the gate"
		case it.Last != "":
			s += fmt.Sprintf(" · last %s: %s", it.Last, it.LastWhy)
		}
		out = append(out, "  "+told(s))
		for _, l := range it.Sources.status(id) {
			out = append(out, "  "+l)
		}
	}
	return out, nil
}
