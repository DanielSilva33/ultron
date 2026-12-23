package lane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestAnOutageOfTwoHoursAsksNothing: npm or the network is gone and both items
// fail with it. Each waits longer after each failure, goes on by itself when
// it is back, and is a question only after about two hours. Every look at the
// project is a minute of this clock.
func TestAnOutageOfTwoHoursAsksNothing(t *testing.T) {
	t.Parallel()
	notRun := func(sha string) error { return &NotRunError{SHA: sha, Why: "npm ci ended with 1: ENOTFOUND"} }
	for _, c := range []struct {
		name    string
		kind    string // of the journal's failures
		npm     bool   // the install before a session fails, not the gate
		gate    func(sha string) error
		minutes time.Duration
		asks    string
	}{
		{"npm before a session", EntryNotStarted, true, nil, 110 * time.Minute, ""},
		{"npm before a session, for good", EntryNotStarted, true, nil, 1000 * time.Hour, "needs_input 6 starts in a row failed before their session"},
		{"npm in the gate", EntryNotRun, false, notRun, 110 * time.Minute, ""},
		{"npm in the gate, for good", EntryNotRun, false, notRun, 1000 * time.Hour, "needs_input the gate or the landing did not run 6 times on one commit: npm ci ended with 1"},
		{"a gate that fails for another reason", EntryNotRun, false, func(string) error { return errors.New("no space left") }, 1000 * time.Hour,
			"needs_input the gate or the landing did not run 6 times on one commit: no space left"},
	} {
		r, b, out, _ := looper(t, "DEMO-1", "DEMO-2")
		commit(t, r.Repo.Path, packageLock, "{}\n", "Lock")
		base, looks := time.Now(), atomic.Int64{}
		far := base.Add(5000 * time.Hour)
		for _, it := range b.its {
			it.LaneUntil = &far
		}
		b.lease = 4000 * time.Hour
		r.Now = func() time.Time { return base.Add(time.Duration(looks.Load()) * time.Minute) }
		plan := r.Plan
		r.Plan = func(now time.Time) Plan { looks.Add(1); p := plan(now); p.Meter.At = now; return p }
		down := func() bool { return r.Now().Sub(base) < c.minutes }
		plain := r.Fence
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI && c.npm && down() {
				return []string{"/bin/sh", "-c", "echo ENOTFOUND >&2; exit 1"}
			}
			if npmCI {
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		r.Gate = func(ctx context.Context, id, sha string) (string, error) {
			if c.gate != nil && down() {
				return "", c.gate(sha)
			}
			return b.gate(ctx, id, sha)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- r.Loop(ctx, time.Millisecond) }()
		ends := "done"
		if c.asks != "" {
			ends = "blocked"
		}
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end) && (b.state("DEMO-1") != ends || b.state("DEMO-2") != ends); {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if b.state("DEMO-1") != ends || b.state("DEMO-2") != ends || strings.Contains(b.said(), "block ") != (c.asks != "") || !strings.Contains(b.said(), c.asks) {
			t.Errorf("%s: %s and %s, want %s, the board saw\n%s\n%s", c.name, b.state("DEMO-1"), b.state("DEMO-2"), ends, b.said(), end(out.String(), 900))
		}
		for _, id := range []string{"DEMO-1", "DEMO-2"} {
			var gaps []int
			last := time.Time{}
			for _, e := range entries(t, r) {
				if e.Kind == c.kind && e.Item == id {
					if !last.IsZero() {
						gaps = append(gaps, int(e.At.Sub(last).Minutes()))
					}
					last = e.At
				}
			}
			want := []int{5, 10, 20, 40, 60}
			if c.asks == "" {
				want = want[:4] // the sixth try found it back
			}
			if !slices.EqualFunc(gaps, want, func(got, want int) bool { return got >= want && got <= want+6 }) {
				t.Errorf("%s: %s failed with %v minutes in between, want about %v", c.name, id, gaps, want)
			}
		}
	}
}

// TestNotRunsOfOneCommit: a failure that names no commit is one more of the
// same, or two kinds in turn would never be a question.
func TestNotRunsOfOneCommit(t *testing.T) {
	t.Parallel()
	at := func(heads ...string) int {
		var es []Entry
		for _, h := range heads {
			es = append(es, Entry{Kind: EntryNotRun, Item: "DEMO-1", Head: h, Why: "w"})
		}
		return Fold(es, time.Now()).Items["DEMO-1"].NotRuns
	}
	if a, b, c := at("a", "", "a", ""), at("", "a", ""), at("a", "", "b"); a != 4 || b != 3 || c != 1 {
		t.Errorf("one commit counts %d and %d, want 4 and 3; another starts at %d, want 1", a, b, c)
	}
}
