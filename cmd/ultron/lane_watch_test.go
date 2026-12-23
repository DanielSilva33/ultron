package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// TestLaneDown: which loop is down, and why, from the files and the board.
func TestLaneDown(t *testing.T) {
	now := time.Now()
	until, gone := now.Add(time.Hour), now.Add(-time.Hour)
	ready := []api.Item{{ID: "DEMO-1", State: "ready", LaneUntil: &until}}
	at := func(state string, ok *time.Time) []api.Item {
		return []api.Item{{ID: "DEMO-1", State: state, LaneUntil: ok}}
	}
	alive := lane.Entry{At: now, Kind: lane.EntryExecutor, PID: os.Getpid(), Born: lane.Born(os.Getpid())}
	dead := lane.Entry{At: now, Kind: lane.EntryExecutor, PID: os.Getpid(), Born: "long ago"}
	started := lane.Entry{At: now, Kind: lane.EntryStart, Item: "DEMO-1", Role: dlane.RoleWriter, Session: "s"}
	research := lane.Entry{At: now, Kind: lane.EntryStart, Item: "DEMO-1", Role: dlane.RoleResearch, Session: "s"}
	offline := lane.Entry{At: now, Kind: lane.EntryLinks, Item: "DEMO-1", Session: "s", Exit: dlane.ExitUnavailable}
	for _, c := range []struct {
		name  string
		items []api.Item
		log   []lane.Entry
		do    func(w *serviceWorld)
		want  string
	}{
		{"never installed", ready, nil, func(w *serviceWorld) { _ = os.Remove(w.plist) }, domain.LaneNotInstalled},
		{"dead", ready, []lane.Entry{dead}, nil, domain.LaneNotRunning},
		{"it works", ready, []lane.Entry{alive}, nil, ""},
		{"nothing to do", nil, []lane.Entry{dead}, nil, ""},
		{"no ok of his", at("ready", &gone), []lane.Entry{dead}, nil, ""},
		{"never his ok", at("ready", nil), []lane.Entry{dead}, nil, ""},
		{"it waits for his answer", at("blocked", &until), []lane.Entry{started, dead}, nil, ""},
		{"its item is in review", at("review", &until), []lane.Entry{started, dead}, nil, domain.LaneNotRunning},
		{"its links wait for a network", at("running", &until), []lane.Entry{research, offline, alive}, nil, ""},
		{"dead while its links wait", at("running", &until), []lane.Entry{research, offline, dead}, nil, domain.LaneNotRunning},
		{"somebody else's is", at("review", &until), []lane.Entry{dead}, nil, ""},
		{"a send is owed", nil, []lane.Entry{{At: now, Kind: lane.EntryOwed, Head: "a", Why: "DEMO-1"}, dead}, nil, domain.LaneNotRunning},
		{"he stopped the service", ready, []lane.Entry{dead}, func(w *serviceWorld) { w.write(serviceOff(w.dir), "x", 0o600) }, ""},
		{"he stopped the lane", ready, []lane.Entry{dead}, func(w *serviceWorld) { _ = lane.WriteStop(w.dir, "by hand") }, ""},
		{"halted", ready, []lane.Entry{dead}, func(w *serviceWorld) { _, _ = sessionfile.Store{Home: w.home}.SetHalt(now, "x") }, ""},
		{"it stopped itself, and he the service", nil, []lane.Entry{dead, {At: now, Kind: lane.EntryStopped, By: dlane.StopLogin, Why: "401"}}, func(w *serviceWorld) {
			_ = lane.WriteStop(w.dir, "401")
			w.write(serviceOff(w.dir), "x", 0o600)
		}, ""},
		{"it stopped itself, and he halted", nil, []lane.Entry{dead, {At: now, Kind: lane.EntryStopped, By: dlane.StopLogin, Why: "401"}}, func(w *serviceWorld) {
			_ = lane.WriteStop(w.dir, "401")
			_, _ = sessionfile.Store{Home: w.home}.SetHalt(now, "x")
		}, ""},
		{"it stopped itself", nil, []lane.Entry{alive, {At: now, Kind: lane.EntryStopped, By: dlane.StopLogin, Why: "401"}}, func(w *serviceWorld) { _ = lane.WriteStop(w.dir, "401") }, dlane.StopLogin},
	} {
		w := newServiceWorld(t)
		for _, d := range []string{w.dir, filepath.Dir(w.plist)} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		w.write(w.plist, "x", 0o644)
		for _, e := range c.log {
			if err := (lane.Journal{Path: filepath.Join(w.dir, "journal.jsonl")}).Append(e); err != nil {
				t.Fatal(err)
			}
		}
		if c.do != nil {
			c.do(w)
		}
		looks, err := lookAtLanes(t.Context(), w.home, w.user, func(context.Context, string) ([]api.Item, error) { return c.items, nil }, now)
		if err != nil || len(looks) != 1 || looks[0].Err != nil || looks[0].Code != c.want {
			t.Errorf("%s: %+v, %v; want %q", c.name, looks, err, c.want)
			continue
		}
		if _, command, _ := domain.LaneCure("demo-app", c.want); c.want != "" && !strings.Contains(looks[0].line(), "; "+command) {
			t.Errorf("%s: %s", c.name, looks[0].line())
		}
	}
	w := newServiceWorld(t)
	looks, err := lookAtLanes(t.Context(), w.home, w.user, func(context.Context, string) ([]api.Item, error) { return nil, errors.New("no brain") }, now)
	if err != nil || len(looks) != 1 || looks[0].Err == nil {
		t.Errorf("no brain: %+v, %v", looks, err)
	}
	if looks, err := lookAtLanes(t.Context(), t.TempDir(), w.user, nil, now); err != nil || looks != nil {
		t.Errorf("no lane.json: %+v, %v", looks, err)
	}
}

// TestLaneWatchKnowsAProjectThatLeft: one that left lane.json before this
// agent started is taken back too; doctor does not name it.
func TestLaneWatchKnowsAProjectThatLeft(t *testing.T) {
	w := newServiceWorld(t)
	if err := noteLaneDir(w.home, "demo-old", filepath.Join(filepath.Dir(w.dir), "demo-old")); err != nil {
		t.Fatal(err)
	}
	none := func(context.Context, string) ([]api.Item, error) { return nil, nil }
	var got []string
	looks, err := lookAtAllLanes(t.Context(), w.home, w.user, none, time.Now())
	for _, l := range looks {
		got = append(got, l.Project+l.Code)
	}
	if s := strings.Join(got, " "); err != nil || s != "demo-app demo-old" {
		t.Errorf("the watch looks at %q, %v", s, err)
	}
	if looks, err := lookAtLanes(t.Context(), w.home, w.user, none, time.Now()); err != nil || len(looks) != 1 {
		t.Errorf("doctor looks at %+v, %v", looks, err)
	}
	w.write(config.LanePath(w.home), "{", 0o600)
	if looks, err := lookAtAllLanes(t.Context(), w.home, w.user, none, time.Now()); err == nil {
		t.Errorf("a broken lane.json says nothing of any: %+v", looks)
	}
}

// TestOnlyAFolderWithItsProjectIsALane: the lock of an executor lies beside
// the project's folder, and a stat below a file is not "it does not exist".
func TestOnlyAFolderWithItsProjectIsALane(t *testing.T) {
	w := newServiceWorld(t)
	root := filepath.Dir(w.dir)
	journal := func(name string) {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		w.write(lane.JournalPath(filepath.Join(root, name)), "", 0o600)
	}
	journal("demo-app")
	journal("demo-left")
	journal("demo-app.old")
	w.write(lane.LockPath(w.dir), "", 0o600)
	w.write(filepath.Join(root, "stray"), "", 0o600)
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"demo-app.lock", "stray", "demo-gone"} {
		if err := config.WriteSecret(dirNote(w.home, p), []byte(filepath.Join(root, p)+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	dirs, err := laneDirs(w.home)
	if got := strings.Join(slices.Sorted(maps.Keys(dirs)), " "); err != nil || got != "demo-app demo-app.old demo-gone demo-left" {
		t.Errorf("the lanes are %q, %v", got, err)
	}
	none := func(context.Context, string) ([]api.Item, error) { return nil, nil }
	if _, err := lookAtAllLanes(t.Context(), w.home, w.user, none, time.Now()); err != nil {
		t.Fatal(err)
	}
	for p, stays := range map[string]bool{"demo-app.lock": false, "stray": false, "demo-gone": true} {
		if config.Exists(dirNote(w.home, p)) != stays {
			t.Errorf("after a look the note of %s is there: %v", p, !stays)
		}
	}
}

// TestLaneWatchTellsOnce: one report however long it is down, none for a
// restart, and it is taken back when the loop works again.
func TestLaneWatchTellsOnce(t *testing.T) {
	now, look, held := time.Now(), laneLook{Project: "demo-app"}, ""
	var fail error
	gone := false
	var said []string
	var log bytes.Buffer
	w := &laneWatch{Log: slog.New(slog.NewTextHandler(&log, nil)), Now: func() time.Time { return now }, Look: func(context.Context) ([]laneLook, error) {
		if gone {
			return nil, nil
		}
		return []laneLook{look}, nil
	},
		Signal: func(_ context.Context, r api.SignalRequest) (string, error) {
			said = append(said, strings.TrimSpace(fmt.Sprint(r.Fingerprint, " ", r.Reason, map[bool]string{true: "over"}[r.Over])))
			return held, fail
		}}
	// after n looks a minute apart, the board heard want.
	after := func(n int, code string, err error, want ...string) {
		t.Helper()
		said, look.Code, look.Err = nil, code, err
		for range n {
			w.step(t.Context())
			now = now.Add(time.Minute)
		}
		if strings.Join(said, ", ") != strings.Join(want, ", ") {
			t.Fatalf("%d looks at %q: the board heard %q, want %q", n, code, said, want)
		}
	}
	after(5, "", nil, "demo-app over") // an earlier agent may have told of it
	after(1, domain.LaneNotRunning, nil)
	after(3, "", nil) // launchd started it again
	after(1, domain.LaneNotRunning, nil)
	after(300, domain.LaneNotRunning, nil, "demo-app not-running")
	after(10, "", errors.New("no brain")) // nobody knows: it stays
	if n := strings.Count(log.String(), "no brain"); n != 1 {
		t.Errorf("the log says %d times that nobody knows, want once", n)
	}
	after(3, dlane.StopLogin, nil, "demo-app over", "demo-app login-refused")
	after(3, "", nil, "demo-app over")

	// Taken out of lane.json while it is down: nobody will look at it again.
	after(1, dlane.StopLogin, nil, "demo-app login-refused")
	gone = true
	after(5, "", nil, "demo-app over")
	gone = false
	after(3, "", nil)

	// A board with no room, or no brain, hears of it again half an hour later.
	held = domain.HeldCap
	after(29, dlane.StopDied, nil, "demo-app died")
	held, fail = "", errors.New("down")
	after(5, dlane.StopDied, nil, "demo-app died")
	fail = nil
	after(60, dlane.StopDied, nil, "demo-app died")
	// Held for being told already, or dropped by him: it is known.
	after(1, "", nil, "demo-app over")
	held = domain.HeldDropped
	after(90, dlane.StopDied, nil, "demo-app died")
}
