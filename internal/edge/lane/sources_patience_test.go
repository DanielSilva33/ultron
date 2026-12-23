package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/research"
)

// TestStepsOfTheLinksHavePatience: a research session that cannot start and
// links that cannot be opened wait longer after each failure, as a writer's
// start does. Every look at the project is a minute of this clock.
func TestStepsOfTheLinksHavePatience(t *testing.T) {
	t.Parallel()
	five := []int{5, 10, 20, 40, 60}
	for _, c := range []struct {
		name     string
		set      func(r *Runner, w *web)
		kind     string // of the journal's failures
		asks     string
		failures [2]int // least and most
		sessions int
	}{
		{"no session starts", func(r *Runner, _ *web) {
			r.Fence = func(string, string, bool, ...string) []string { return []string{"/nowhere/claude"} }
		}, EntryNotStarted, "needs_input 6 starts in a row failed before their session", [2]int{6, 6}, 0},
		{"the list cannot be kept", func(r *Runner, _ *web) {
			if err := os.MkdirAll(r.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.Dir, research.Dir), nil, 0o600); err != nil { // its folder's place
				t.Fatal(err)
			}
		}, EntryNotStarted, "needs_input 6 starts in a row failed before their session", [2]int{6, 6}, 1},
		{"no network", func(_ *Runner, w *web) { w.down, w.offline = true, true }, EntryLinks,
			"needs_input this Mac has had no network for 2", [2]int{25, 30}, 1},
	} {
		r, b, out, _, w := contentLooper(t, "DEMO-1")
		c.set(&r, w)
		base, looks := time.Now(), atomic.Int64{}
		far := base.Add(5000 * time.Hour)
		b.its[0].LaneUntil, b.lease = &far, 4000*time.Hour
		r.Now = func() time.Time { return base.Add(time.Duration(looks.Load()) * time.Minute) }
		plan := r.Plan
		r.Plan = func(now time.Time) Plan { looks.Add(1); p := plan(now); p.Meter.At = now; return p }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- r.Loop(ctx, time.Millisecond) }()
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end) && b.state("DEMO-1") != "blocked"; {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if n := strings.Count(b.said(), " needs_input "); n != 1 || !strings.Contains(b.said(), c.asks) {
			t.Errorf("%s: %d questions, want one of %q:\n%s\n%s", c.name, n, c.asks, b.said(), end(out.String(), 900))
		}
		var gaps []int
		last := time.Time{}
		for _, e := range entries(t, r) {
			if e.Kind == c.kind {
				if !last.IsZero() {
					gaps = append(gaps, int(e.At.Sub(last).Minutes()))
				}
				last = e.At
			}
		}
		if n := len(gaps) + 1; n < c.failures[0] || n > c.failures[1] {
			t.Errorf("%s: %d tries, want %v", c.name, n, c.failures)
		}
		for i, got := range gaps {
			if want := five[min(i, len(five)-1)]; got < want || got > want+6 {
				t.Errorf("%s: %v minutes in between, want about %v, then an hour", c.name, gaps, five)
				break
			}
		}
		if n := sessions(t, r, dlane.RoleResearch); n != c.sessions {
			t.Errorf("%s: %d research sessions, want %d", c.name, n, c.sessions)
		}
		if it := Fold(entries(t, r), r.Now()).Items["DEMO-1"]; it.Attempts != 0 || it.Sources.Fails != 0 {
			t.Errorf("%s: %d attempts, %d failed searches: neither is the item's doing", c.name, it.Attempts, it.Sources.Fails)
		}
	}
}

// TestAnOpenedListEndsTheRow: links that were opened, or are gone, are a step
// that came to its end. One that found no network is not.
func TestAnOpenedListEndsTheRow(t *testing.T) {
	t.Parallel()
	failed := Entry{Kind: EntryNotStarted, Item: "DEMO-1", Why: "w"}
	links := func(exit dlane.Exit) Entry { return Entry{Kind: EntryLinks, Item: "DEMO-1", Exit: exit} }
	for exit, want := range map[dlane.Exit]int{"": 1, dlane.ExitNoLinks: 1, dlane.ExitUnavailable: 3} {
		if got := Fold([]Entry{failed, failed, links(exit), failed}, time.Now()).Items["DEMO-1"].NotStarts; got != want {
			t.Errorf("after links %q: %d in a row, want %d", exit, got, want)
		}
	}
}
