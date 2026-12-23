package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type watched struct {
	Watch
	old, sha string
	restarts int
	out      strings.Builder
	// asked counts the drain checks of a case that needs two: on a loaded
	// host the first one can outlast For, so wantKept doubles For until then.
	asked *int
}

// newWatch has oldBreak installed, then newBreak, which no check stopped.
func newWatch(t *testing.T, oldBreak, newBreak string) *watched {
	t.Helper()
	t.Setenv("ULTRON_HOME", t.TempDir())
	r := newRepo(t)
	in := installer(r, t.TempDir())
	in.Check = func(context.Context, string, string) (time.Duration, error) { return 0, nil }
	w := &watched{old: r.commit(oldBreak)}
	in.must(t)
	r.write("other", "x")
	w.sha = r.commit(newBreak)
	in.must(t)
	w.Watch = Watch{Layout: in.Layout, Expect: w.sha, For: 300 * time.Millisecond, Every: 20 * time.Millisecond, Since: time.Now(),
		Spool: t.TempDir(), Checker: Checker{Setup: setup, Bench: 3, Current: in.Binary(w.old), Out: io.Discard},
		Restart: func(context.Context) error { w.restarts++; return nil }, Out: &w.out}
	return w
}

// spool appends n live lines stamped at.
func (w *watched) spool(t *testing.T, at time.Time, event string, us, n int) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(w.Spool, "2026-12-22.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	event, kind, _ := strings.Cut(event, ":")
	fmt.Fprint(f, strings.Repeat(fmt.Sprintf(`{"ts":%q,"event":%q,"err":%q,"hook_us":%d}`+"\n", at.Format(time.RFC3339Nano), event, kind, us), n))
}

func (w *watched) wantRed(t *testing.T, want string) {
	t.Helper()
	err := w.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "was red, "+w.old+" is current again") || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v, want a rollback for %q\n%s", err, want, w.out.String())
	}
	wantLinks(t, w.Layout, w.old, w.sha)
	if w.restarts != 1 {
		t.Fatalf("the daemon was restarted %d times", w.restarts)
	}
}

// wantKept is a watch that goes back for nothing; want "" is a green end.
func (w *watched) wantKept(t *testing.T, want string) {
	t.Helper()
	err := w.Run(t.Context())
	for w.asked != nil && *w.asked < 2 {
		*w.asked, w.For = 0, 2*w.For
		w.out.Reset()
		err = w.Run(t.Context())
	}
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), "stays current, not proven") || !strings.Contains(err.Error(), want)) {
		t.Fatalf("err %v, want %q\n%s", err, want, w.out.String())
	}
	wantLinks(t, w.Layout, w.sha, w.old)
	if w.restarts != 0 {
		t.Fatal("the daemon was restarted")
	}
}

func TestWatchGreen(t *testing.T) {
	w := newWatch(t, "", "")
	w.spool(t, w.Since, "tool_post", 300, 50)
	w.wantKept(t, "")
	if !strings.Contains(w.out.String(), "green: "+w.sha) {
		t.Fatal(w.out.String())
	}
}

// ULT-C3 M2: a build whose hook writes nothing exits 0 and leaves no error.
func TestWatchSilentSpoolIsNotGreen(t *testing.T) {
	w := newWatch(t, "", "")
	w.wantKept(t, "no hook wrote to the live spool")
	w.spool(t, w.Since.Add(-time.Second), "tool_post", 300, 5) // the old binary's
	w.wantKept(t, "no hook wrote to the live spool")
	w.spool(t, w.Since, "tool_post", 300, 1)
	w.wantKept(t, "")
}

func TestWatchGoesBack(t *testing.T) {
	for breakAt, want := range map[string]string{
		"doctor --config": "doctor --config fails",
		"hook":            "the hook contract fails: hook SessionStart",
		"print-compact":   "hook PostCompact printed",
	} {
		t.Run(breakAt, func(t *testing.T) { newWatch(t, "", breakAt).wantRed(t, want) })
	}
}

func TestWatchHostTroubleIsNotTheBuilds(t *testing.T) {
	w := newWatch(t, "doctor --config", "doctor --config")
	w.spool(t, w.Since, "hook_error:config", 1, 1) // what a broken config.json does
	w.wantKept(t, "doctor --config fails with the previous binary too")
}

func TestWatchLiveHookErrors(t *testing.T) {
	w := newWatch(t, "", "")
	w.spool(t, w.Since.Add(-time.Second), "hook_error:panic", 1, 1) // the old binary's
	w.spool(t, w.Since.Add(-time.Second), "tool_post", 1, 9)
	w.spool(t, w.Since, "tool_post", 1, 1)
	w.wantKept(t, "")
	w.spool(t, time.Now(), "tool_post", 1, 1)
	time.AfterFunc(100*time.Millisecond, func() { w.spool(t, time.Now(), "hook_error:panic", 1, 2) })
	w.For = time.Minute
	w.wantRed(t, `2 hook errors in 4 lines, the last one "panic" (before the swap 1 in 10)`)
}

// ULT-C3 M3: a cut stdin or a config edit is any session's to cause.
func TestWatchOtherHookErrorsAreADoubt(t *testing.T) {
	for _, kind := range []string{"decode", "read", "config"} {
		w := newWatch(t, "", "")
		w.spool(t, w.Since, "tool_post", 1, 5)
		w.spool(t, w.Since, "hook_error:"+kind, 1, 1)
		w.wantKept(t, `1 hook errors in 6 lines, the last one "`+kind+`"`)
	}
}

func TestHookErrorsAgainstTheBaseline(t *testing.T) {
	base := tally{lines: 1000, own: 2, other: 100}
	for _, c := range []struct {
		seen, base tally
		red, doubt bool
	}{
		{tally{lines: 10, own: 1}, tally{}, true, false},
		{tally{lines: 10, own: 1}, tally{lines: 1000}, true, false},
		{tally{lines: 1000, own: 2, other: 100}, base, false, false},
		{tally{lines: 100, own: 3}, base, true, false},
		{tally{lines: 10, own: 1}, base, false, true}, // too few to tell
		{tally{lines: 5000, own: 3}, base, false, false},
		{tally{lines: 10, other: 1}, base, false, false},
		{tally{lines: 10, other: 2}, base, false, true},
		{tally{lines: 10, other: 10}, tally{}, false, true},
	} {
		if red, doubt := c.seen.against(c.base); (red != "") != c.red || (doubt != "") != c.doubt {
			t.Errorf("%+v against %+v: red %q, doubt %q", c.seen, c.base, red, doubt)
		}
	}
}

// The baseline is the last half hour before the swap, not the day.
func TestWatchBaselineSpan(t *testing.T) {
	w := Watch{Spool: t.TempDir(), Since: time.Now()}
	h := &watched{Watch: w}
	h.spool(t, w.Since.Add(-baselineSpan-time.Second), "hook_error:panic", 1, 7)
	h.spool(t, w.Since.Add(-baselineSpan+time.Second), "hook_error:panic", 1, 1)
	h.spool(t, w.Since.Add(-time.Second), "tool_post", 1, 3)
	h.spool(t, w.Since, "tool_post", 1, 9)
	if got, err := w.baseline(); err != nil || got != (tally{lines: 4, own: 1, last: "panic"}) {
		t.Fatalf("%+v, %v", got, err)
	}
}

// Lines the old binary writes while the swap waits for its lock are not the
// new one's.
func TestSwappedIsAfterTheSwap(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	sha, at := r.commit(""), ""
	in.Swapped = func() { at, _ = in.Current() }
	in.must(t)
	if at != sha {
		t.Fatalf("called with current %q", at)
	}
}

func TestWatchLiveSpeed(t *testing.T) {
	w := newWatch(t, "", "slow")
	w.spool(t, w.Since, "tool_post", 40_000, watchSample)
	w.wantRed(t, "too slow: live p95 40ms, hook p95 3")

	w = newWatch(t, "slow", "slow")
	w.spool(t, w.Since, "tool_post", 40_000, watchSample)
	w.wantKept(t, "")
	if !strings.Contains(w.out.String(), "the host's load") {
		t.Fatal(w.out.String())
	}
}

func TestWatchDrain(t *testing.T) {
	down := errors.New("connection refused")
	cursor := func(f func(call int, size int64) (int64, error)) (*int, func(context.Context, string, int64) (int64, error)) {
		n := 0
		return &n, func(_ context.Context, _ string, size int64) (int64, error) { n++; return f(n, size) }
	}
	t.Run("stuck", func(t *testing.T) {
		w := newWatch(t, "", "")
		w.spool(t, w.Since, "tool_post", 1, 5)
		w.asked, w.Cursor = cursor(func(int, int64) (int64, error) { return 7, nil })
		w.wantKept(t, "the spool does not drain: 2026-12-22.jsonl is at byte 7 of ")
	})
	t.Run("behind but moving", func(t *testing.T) {
		at := int64(0)
		w := Watch{Cursor: func(context.Context, string, int64) (int64, error) { return at, nil }}
		st := &watchState{from: map[string]int64{"a": 100}, held: map[string]int64{}}
		for at = range int64(12) {
			if doubt := w.drain(t.Context(), st); doubt != "" {
				t.Fatalf("byte %d: %q", at, doubt)
			}
		}
		if doubt := w.drain(t.Context(), st); doubt == "" { // no byte moved
			t.Fatal("one check without progress is not told")
		}
	})
	t.Run("brain down", func(t *testing.T) {
		w := newWatch(t, "", "")
		w.For = time.Second
		w.spool(t, w.Since, "tool_post", 1, 5)
		_, w.Cursor = cursor(func(int, int64) (int64, error) { return 0, down })
		w.wantKept(t, "the brain does not say what it holds: connection refused")
	})
	t.Run("brain back", func(t *testing.T) {
		w := newWatch(t, "", "")
		w.spool(t, w.Since, "tool_post", 1, 5)
		w.asked, w.Cursor = cursor(func(n int, size int64) (int64, error) {
			if n == 1 {
				return 0, down
			}
			return size, nil
		})
		w.wantKept(t, "")
	})
	t.Run("untouched files are not asked for", func(t *testing.T) {
		w := newWatch(t, "", "")
		w.spool(t, w.Since, "tool_post", 1, 5)
		old := w.Since.Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(w.Spool, "2026-12-22.jsonl"), old, old); err != nil {
			t.Fatal(err)
		}
		_, w.Cursor = cursor(func(int, int64) (int64, error) { return 0, down })
		w.wantKept(t, "no hook wrote to the live spool")
	})
}

func TestWatchLeavesAnotherVersionAlone(t *testing.T) {
	w := newWatch(t, "", "hook")
	if _, _, err := w.Rollback(t.Context(), Back{}); err != nil {
		t.Fatal(err)
	}
	if err := w.Run(t.Context()); !errors.Is(err, ErrMoved) || !strings.Contains(err.Error(), "without a verdict") {
		t.Fatal(err)
	}
	// Moved between the check and the rollback.
	if err := w.goBack(t.Context(), "planted"); !errors.Is(err, ErrMoved) {
		t.Fatal(err)
	}
	wantLinks(t, w.Layout, w.old, w.sha)
}

func TestOneFailedCheckIsNotRed(t *testing.T) {
	w := Watch{Layout: Layout{Root: "/r"}, Expect: "new", Checker: Checker{Current: "old"}}
	for lost, wantRed := range map[int]bool{1: false, 2: true} {
		n := 0
		red, doubt := w.against(t.Context(), "x", func(_ context.Context, bin string) error {
			if bin != "old" {
				if n++; n <= lost {
					return errors.New("timeout")
				}
			}
			return nil
		})
		if (red != "") != wantRed || doubt != "" {
			t.Errorf("%d failures: red %q, doubt %q", lost, red, doubt)
		}
	}
}

func TestWatchStopped(t *testing.T) {
	w := newWatch(t, "", "hook")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.Run(ctx); err == nil || !strings.Contains(err.Error(), "was stopped") {
		t.Fatal(err)
	}
	wantLinks(t, w.Layout, w.sha, w.old)
}

func TestCanWatch(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	in.BeforeSwap = in.CanWatch
	refused := func(want string) {
		t.Helper()
		if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err %v, want %q", err, want)
		}
	}
	r.commit("")
	refused("no previous version")
	in.BeforeSwap = nil
	first := in.must(t)
	in.BeforeSwap = in.CanWatch
	refused("no previous version") // the same commit again has none either

	// first can watch; the next one lacks the verb and refuses its successor.
	mute := r.commit("watch")
	in.must(t)
	wantLinks(t, in.Layout, mute, first)
	in.must(t) // again: first is still the one that watches
	r.commit("")
	refused("cannot run the watch")
	wantLinks(t, in.Layout, mute, first)

	// A plain file is what becomes previous, whatever the links say.
	if _, _, err := in.Rollback(t.Context(), Back{}); err != nil {
		t.Fatal(err)
	}
	if err := in.CanWatch(t.Context(), "x"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(in.Bin), os.WriteFile(in.Bin, []byte("#!/bin/sh\nexit 2\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	refused("cannot run the watch")
}
