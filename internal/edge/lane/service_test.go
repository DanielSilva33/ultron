package lane

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// noModules makes every npm ci of r fail.
func noModules(t *testing.T, r *Runner) {
	t.Helper()
	commit(t, r.Repo.Path, packageLock, "{}\n", "Lock")
	plain := r.Fence
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			return []string{"/bin/sh", "-c", "echo ENOTFOUND >&2; exit 1"}
		}
		return plain(role, dir, npmCI, argv...)
	}
}

// ticks runs r's loop for n looks at the project.
func ticks(t *testing.T, r Runner, n int64) {
	t.Helper()
	plan, looks := r.Plan, atomic.Int64{}
	r.Plan = func(now time.Time) Plan { looks.Add(1); return plan(now) }
	loop(t, r, func() bool { return looks.Load() >= n })
}

// TestAPauseOutlivesTheExecutor: a crash, a reboot or a new binary in an
// outage is no reason to try again at once: six of them would be a question.
func TestAPauseOutlivesTheExecutor(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{EntryNotStarted, EntryNotRun} {
		r, b, out, _ := looper(t, "DEMO-1")
		at := atomic.Int64{}
		base := time.Now()
		r.Now = func() time.Time { return base.Add(time.Duration(at.Load())) }
		plan := r.Plan
		r.Plan = func(now time.Time) Plan { p := plan(now); p.Meter.At = now; return p }
		if kind == EntryNotStarted {
			noModules(t, &r)
		} else {
			r.Gate = func(_ context.Context, _, sha string) (string, error) {
				return "", &NotRunError{SHA: sha, Why: "ENOTFOUND"}
			}
		}
		fails := func() (n int) {
			for _, e := range entries(t, r) {
				if e.Kind == kind {
					n++
				}
			}
			return n
		}
		loop(t, r, func() bool { return fails() == 1 })
		for i := range 3 {
			if ticks(t, r, 4); fails() != 1 {
				t.Fatalf("%s: restart %d: %d tries within one pause\n%s", kind, i, fails(), out)
			}
		}
		at.Store(int64(dlane.Backoff(1) + time.Second))
		loop(t, r, func() bool { return fails() == 2 })
		at.Add(int64(dlane.Backoff(2) - time.Minute))
		if ticks(t, r, 4); fails() != 2 {
			t.Errorf("%s: the second pause is not longer: %d tries", kind, fails())
		}
		// His answer ends the pause too.
		if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryReset, Item: "DEMO-1"}); err != nil {
			t.Fatal(err)
		}
		loop(t, r, func() bool { return fails() == 3 })
		if b.said() != "" && strings.Contains(b.said(), "block") {
			t.Errorf("%s: he is asked: %s", kind, b.said())
		}
	}
}

// TestLoopEndsBetweenTwoSteps: what makes the executor stale comes in the
// middle of a gate: that one is written down, and nothing starts after it.
func TestLoopEndsBetweenTwoSteps(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1")
	stale := atomic.Bool{}
	r.Stale = func() string {
		if stale.Load() {
			return "a new binary"
		}
		return ""
	}
	r.Gate = func(ctx context.Context, id, sha string) (string, error) {
		stale.Store(true)
		return b.gate(ctx, id, sha)
	}
	done := make(chan error, 1)
	go func() { done <- r.Loop(context.Background(), 20*time.Millisecond) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("it ended with %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("it goes on:\n%s", out)
	}
	es := entries(t, r)
	if last := es[len(es)-1]; last.Kind != EntryGate || last.Exit != "" || sessions(t, r, dlane.RoleWriter) != 1 || sessions(t, r, dlane.RoleReviewer) != 0 {
		t.Errorf("the last line is %+v\n%s", last, out)
	}
	if !strings.Contains(out.String(), "a new binary") {
		t.Errorf("it does not say why:\n%s", out)
	}
	// By hand nothing starts it again: one session is one session.
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleReviewer) != 1 {
		t.Errorf("--once: %v, %d reviews", err, sessions(t, r, dlane.RoleReviewer))
	}
}

func TestKeepsAwake(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, c := range []struct {
		in   time.Duration
		want string
	}{{-time.Minute, ""}, {0, ""}, {time.Minute, awakeSoon}, {64 * time.Minute, awakeSoon}, {66 * time.Minute, awakeOnPower}, {5 * time.Hour, awakeOnPower}, {6 * time.Hour, ""}, {90 * time.Hour, ""}} {
		if got := keepsAwake(now, now.Add(c.in)); got != c.want {
			t.Errorf("a pause of %s: %q, want %q", c.in, got, c.want)
		}
	}
	if got := keepsAwake(now, time.Time{}); got != "" {
		t.Errorf("no known end: %q", got)
	}
}

// TestLoopKeepsAwakeInAPause: while a failed step waits for its next try the
// Mac may not sleep; with nothing to do it may.
func TestLoopKeepsAwakeInAPause(t *testing.T) {
	t.Parallel()
	r, _, out, play := looper(t, "DEMO-1")
	noModules(t, &r)
	pids := filepath.Join(play, "awake")
	r.Awake = []string{"/bin/sh", "-c", `echo $$ >>"` + pids + `"; exec sleep 60`}
	lives := func() (n int) {
		b, _ := os.ReadFile(pids)
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil && syscall.Kill(pid, 0) == nil {
				n++
			}
		}
		return n
	}
	steady := func() bool {
		for range 10 {
			if lives() != 1 {
				return false
			}
			time.Sleep(20 * time.Millisecond)
		}
		return true
	}
	loop(t, r, func() bool { return strings.Contains(out.String(), "npm ci ended with 1") && steady() })
	if n := lives(); n != 0 {
		t.Errorf("%d are left when the executor ended", n)
	}
	r, _, _, _ = looper(t)
	r.Awake = []string{"/bin/sh", "-c", `echo $$ >>"` + pids + `"; exec sleep 60`}
	was, _ := os.ReadFile(pids)
	ticks(t, r, 4)
	if now, _ := os.ReadFile(pids); len(now) != len(was) {
		t.Error("an idle lane keeps the Mac awake")
	}
}

// TestAPauseWithNoEndMaySleep: an outage of the API has no last try, so only
// its first pauses keep a Mac on battery awake; a stop and a halt keep none.
func TestAPauseWithNoEndMaySleep(t *testing.T) {
	t.Parallel()
	r, _, out, play := looper(t, "DEMO-1")
	soon, power := filepath.Join(play, "soon"), filepath.Join(play, "power")
	r.Awake = []string{"/bin/sh", "-c", `echo x >>"` + soon + `"; exec sleep 60`}
	r.OnPower = []string{"/bin/sh", "-c", `echo x >>"` + power + `"; exec sleep 60`}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outage := func() {
		t.Helper()
		if err := r.journal().Append(Entry{At: time.Now(), Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: dlane.ExitUnavailable, Why: "529"}); err != nil {
			t.Fatal(err)
		}
	}
	// after a few looks, which of the two were started.
	is := func(name, want string) {
		t.Helper()
		_, _ = os.Remove(soon), os.Remove(power)
		ticks(t, r, 6)
		got := ""
		if exists(soon) {
			got += "soon"
		}
		if exists(power) {
			got += "power"
		}
		if got != want {
			t.Errorf("%s: awake %q, want %q\n%s", name, got, want, out)
		}
	}
	for range outagesAwake {
		outage()
	}
	is("the last bounded pause", "soon")
	outage()
	is("an outage that goes on", "power")
	plan := r.Plan
	r.Plan = func(now time.Time) Plan { p := plan(now); p.Halt = true; return p }
	if err := r.journal().Append(Entry{At: time.Now(), Kind: EntryNotRun, Item: "DEMO-1", Why: "x"}); err != nil {
		t.Fatal(err)
	}
	is("halted, with a failed step", "")
	r.Plan = plan
	is("a failed step", "soon")
	if err := WriteStop(r.Dir, "by hand"); err != nil {
		t.Fatal(err)
	}
	is("stopped, with a failed step", "")
	if _, err := Resume(r.Dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Links with no network are tried for a day: a count no other step reaches.
	r.pause = &pause{}
	for n, want := range map[int]string{outagesAwake: awakeSoon, outagesAwake + 1: awakeOnPower} {
		r.waits = map[string]wait{"DEMO-1": failedWait(r.Now(), n, "x")}
		if got := r.restHow(); got != want {
			t.Errorf("%d failures in a row: awake %q, want %q", n, got, want)
		}
	}
}

// TestALinkCheckEndsAPause: a new executor opens links again at once, network
// or not: no count of tries runs out.
func TestALinkCheckEndsAPause(t *testing.T) {
	t.Parallel()
	now := time.Now()
	failed := Entry{At: now, Kind: EntryNotStarted, Item: "DEMO-1"}
	if w := pauses([]Entry{failed}, now); len(w) != 1 {
		t.Errorf("a failed start: %+v", w)
	}
	for _, exit := range []dlane.Exit{"", dlane.ExitNoLinks, dlane.ExitUnavailable} {
		if w := pauses([]Entry{failed, {At: now, Kind: EntryLinks, Item: "DEMO-1", Exit: exit}}, now); len(w) != 0 {
			t.Errorf("after a check that ended %q: %+v", exit, w)
		}
	}
}

// TestOwnStop: only the lane's own stop is told to him; his is his.
func TestOwnStop(t *testing.T) {
	t.Parallel()
	r, _, _, _ := looper(t, "DEMO-1")
	own := func(want string) {
		t.Helper()
		if code, why, err := OwnStop(r.Dir); err != nil || code != want || (why == "") != (want == "") {
			t.Errorf("%q %q %v, want %q", code, why, err, want)
		}
	}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	own("")
	for range 3 {
		if err := r.journal().Append(Entry{At: time.Now(), Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: dlane.ExitInterrupted, Why: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "stopped itself") {
		t.Fatal(err)
	}
	own(dlane.StopInterrupted)
	if err := WriteStop(r.Dir, "by hand"); err != nil {
		t.Fatal(err)
	}
	own("")
	if _, err := Resume(r.Dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	own("")
	// A long reason is cut where a space is, which the next reading drops.
	if err := r.stopItself(dlane.Action{Stops: dlane.StopLogin, Why: strings.Repeat("x", 193) + " " + strings.Repeat("y", 40)}); err != nil {
		t.Fatal(err)
	}
	own(dlane.StopLogin)
}
