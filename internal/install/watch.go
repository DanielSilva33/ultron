package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"time"
)

const (
	watchSample = 20 // live hook times that make one p95
	// The previous binary's hook errors in this long before the swap are what
	// the new one's are measured against.
	baselineSpan = 30 * time.Minute
)

// Watch follows a fresh install and goes back when the new version is red.
// The previous binary runs it. A check that fails with the previous binary
// too is the host's trouble: it goes back for nothing, and only keeps the
// watch from ending green.
type Watch struct {
	Layout
	Expect     string // the version just installed
	For, Every time.Duration
	Since      time.Time // the swap: older spool lines are not the new binary's
	Spool      string    // the live spool folder
	Checker    Checker   // its Current is the previous binary
	// Cursor is the byte of a spool file the brain holds, when asked at
	// size; nil when no agent daemon ships this spool.
	Cursor  func(ctx context.Context, file string, size int64) (int64, error)
	Restart func(ctx context.Context) error // the agent daemon, after a rollback
	Out     io.Writer
}

// CanWatch reports why the binary that becomes previous when sha is
// installed cannot run the watch.
func (l Layout) CanWatch(ctx context.Context, sha string) error {
	plain, err := l.binPlain()
	if err != nil {
		return err
	}
	bin := l.Bin
	if !plain {
		id, err := l.Current()
		if err == nil && id == sha {
			id, err = l.Previous()
		}
		if err != nil {
			return err
		}
		if id == "" {
			return errors.New("no previous version to run the watch: install without --watch")
		}
		bin = l.Binary(id)
	}
	ctx, cancel := context.WithTimeout(ctx, childTimeout)
	defer cancel()
	if _, err := output(command(ctx, bin, "watch", "--probe")); err != nil {
		return fmt.Errorf("the installed binary cannot run the watch, install without --watch: %w", err)
	}
	return nil
}

// Run returns nil only when the last check of the watch was green.
func (w Watch) Run(ctx context.Context) error {
	base, err := w.baseline()
	if err != nil {
		return err
	}
	from, err := w.unread(w.Since)
	if err != nil {
		return err
	}
	st := &watchState{base: base, start: maps.Clone(from), from: from, held: map[string]int64{}}
	fmt.Fprintf(w.Out, "watching %s for %s with %s\n", w.Expect, w.For, w.Checker.Current)
	begun, last := time.Now(), ""
	for {
		if err := w.stillCurrent(); err != nil {
			return err
		}
		red, doubt := w.tick(ctx, st)
		left := w.For - time.Since(begun)
		if left <= 0 && st.seen.good() == 0 {
			doubt = or(doubt, "no hook wrote to the live spool since the swap")
		}
		if ctx.Err() != nil {
			return fmt.Errorf("the watch was stopped after %s: %s stays current, not proven", time.Since(begun).Round(time.Second), w.Expect)
		}
		if red != "" {
			return w.goBack(ctx, red)
		}
		if doubt != last {
			fmt.Fprintf(w.Out, "%s %s\n", time.Now().Format(time.TimeOnly), or(doubt, "clear again"))
			last = doubt
		}
		if left <= 0 {
			if doubt != "" {
				return fmt.Errorf("%s stays current, not proven: %s", w.Expect, doubt)
			}
			fmt.Fprintf(w.Out, "green: %s held for %s\n", w.Expect, w.For)
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(min(left, w.Every)):
		}
	}
}

func (w Watch) stillCurrent() error {
	plain, err := w.binPlain()
	if err != nil {
		return err
	}
	cur, err := w.Current()
	if err == nil && (plain || cur != w.Expect) {
		err = fmt.Errorf("the watch of %s ends without a verdict: %w", w.Expect, ErrMoved)
	}
	return err
}

func (w Watch) goBack(ctx context.Context, red string) error {
	ctx = context.WithoutCancel(ctx) // a Ctrl-C now must not keep the red version
	_, to, err := w.Rollback(ctx, Back{Expect: w.Expect, Red: red})
	if errors.Is(err, ErrMoved) {
		return fmt.Errorf("%s was red (%s): %w", w.Expect, red, err)
	}
	if err != nil {
		return fmt.Errorf("%s is red (%s) AND STILL CURRENT, the rollback failed: %w", w.Expect, red, err)
	}
	err = fmt.Errorf("%s was red, %s is current again: %s", w.Expect, to, red)
	if w.Restart != nil {
		if rerr := w.Restart(ctx); rerr != nil {
			err = fmt.Errorf("%w\nthe agent daemon still runs %s: %w", err, w.Expect, rerr)
		}
	}
	return err
}

type watchState struct {
	start, from map[string]int64 // per day file: where the watch began, what it has read
	us          []time.Duration  // live hook times since the last p95
	base, seen  tally            // before the swap, and since
	held        map[string]int64 // per day file the brain is behind on: the byte it held
}

// tally counts spool lines. own are the errors only the binary's code makes
// (panic, encode); other ones come from a cut stdin or the host's config,
// which any session can cause.
type tally struct {
	lines, own, other int
	last              string // the last error's kind
}

func (t *tally) add(l spoolLine) {
	t.lines++
	if l.Event != "hook_error" {
		return
	}
	t.last = l.Err
	if l.Err == "panic" || l.Err == "encode" {
		t.own++
	} else {
		t.other++
	}
}

func (t tally) good() int { return t.lines - t.own - t.other }

// against is red when the binary's own errors are more than base has, both
// in number and per line: a few lines after a swap make any share look high.
func (t tally) against(base tally) (red, doubt string) {
	over := func(n, b int) bool { return n*max(base.lines, 1) > b*max(t.lines, 1) }
	if !over(t.own, base.own) && !over(t.other, base.other) {
		return "", ""
	}
	said := fmt.Sprintf("%d hook errors in %d lines, the last one %q (before the swap %d in %d)",
		t.own+t.other, t.lines, t.last, base.own+base.other, base.lines)
	if t.own > base.own && over(t.own, base.own) {
		return said, ""
	}
	return "", said
}

func (w Watch) baseline() (t tally, err error) {
	begin := w.Since.Add(-baselineSpan)
	from, err := w.unread(begin)
	if err != nil {
		return t, err
	}
	lines, _, err := spoolLines(w.Spool, from)
	for _, l := range lines {
		if !l.TS.Before(begin) && l.TS.Before(w.Since) {
			t.add(l)
		}
	}
	return t, err
}

// unread skips the day files nobody wrote to since then.
func (w Watch) unread(since time.Time) (map[string]int64, error) {
	files, err := filepath.Glob(filepath.Join(w.Spool, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	from := map[string]int64{}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			return nil, err
		}
		if st.ModTime().Before(since) {
			from[filepath.Base(f)] = st.Size()
		}
	}
	return from, nil
}

// tick returns why the new version must go, or why this check proves
// nothing about it.
func (w Watch) tick(ctx context.Context, st *watchState) (red, doubt string) {
	for _, c := range []struct {
		name string
		run  func(ctx context.Context, bin string) error
	}{{"doctor --config", liveDoctor}, {"the hook contract", w.quietHooks}} {
		r, d := w.against(ctx, c.name, c.run)
		if r != "" {
			return r, ""
		}
		doubt = or(doubt, d)
	}
	lines, _, err := spoolLines(w.Spool, st.from)
	if err != nil {
		return "", or(doubt, "the spool cannot be read: "+err.Error())
	}
	for _, l := range lines {
		if l.TS.Before(w.Since) {
			continue
		}
		st.seen.add(l)
		st.us = append(st.us, time.Duration(l.HookUS)*time.Microsecond)
	}
	r, d := st.seen.against(st.base)
	if r != "" && doubt == "" {
		return r, ""
	}
	doubt = or(doubt, or(r, d))
	r, d = w.speed(ctx, st)
	if r != "" {
		return r, ""
	}
	doubt = or(doubt, d)
	return "", or(doubt, w.drain(ctx, st))
}

// against runs a check on the new binary and, when it fails, on the previous
// one; a red needs a second failure, so one lost timeout is none.
func (w Watch) against(ctx context.Context, name string, check func(context.Context, string) error) (red, doubt string) {
	bin := w.Binary(w.Expect)
	if check(ctx, bin) == nil {
		return "", ""
	}
	if err := check(ctx, w.Checker.Current); err != nil {
		return "", fmt.Sprintf("%s fails with the previous binary too: %v", name, err)
	}
	if err := check(ctx, bin); err != nil {
		return fmt.Sprintf("%s fails: %v", name, err), ""
	}
	return "", ""
}

func liveDoctor(ctx context.Context, bin string) error {
	ctx, cancel := context.WithTimeout(ctx, childTimeout)
	defer cancel()
	_, err := output(command(ctx, bin, "doctor", "--config"))
	return err
}

func (w Watch) quietHooks(ctx context.Context, bin string) error {
	c := w.Checker
	c.Out = io.Discard
	return c.Hooks(ctx, bin)
}

// speed takes the live p95 as a reason to measure, never as the verdict:
// the install's own comparison decides.
func (w Watch) speed(ctx context.Context, st *watchState) (red, doubt string) {
	if len(st.us) < watchSample {
		return "", ""
	}
	live := p95Of(st.us)
	st.us = nil
	if live <= HookP95Budget {
		return "", ""
	}
	_, slow, said, err := w.Checker.bench(ctx, w.Binary(w.Expect), w.Checker.Current, "")
	switch {
	case err != nil:
		return "", "the hook's time cannot be measured: " + err.Error()
	case slow:
		return fmt.Sprintf("too slow: live p95 %s, %s", live, said), ""
	}
	fmt.Fprintf(w.Out, "live hook p95 %s, the host's load: %s\n", live, said)
	return "", ""
}

// drain compares what the watch has read of the spool with what the brain
// holds. A brain that refuses the lines looks the same as a daemon that does
// not send them, so it is never the verdict on the new binary.
func (w Watch) drain(ctx context.Context, st *watchState) (doubt string) {
	if w.Cursor == nil {
		return ""
	}
	for file, read := range st.from {
		if read == st.start[file] {
			continue
		}
		cur, err := w.Cursor(ctx, file, read)
		if err != nil {
			clear(st.held)
			return "the brain does not say what it holds: " + err.Error()
		}
		if cur >= read {
			delete(st.held, file)
			continue
		}
		if held, seen := st.held[file]; seen && cur <= held {
			doubt = fmt.Sprintf("the spool does not drain: %s is at byte %d of %d", file, cur, read)
		}
		st.held[file] = cur
	}
	return doubt
}
