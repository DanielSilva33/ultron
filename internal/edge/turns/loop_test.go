package turns

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

func newLoop(f *fixture, on *bool) *Loop {
	return &Loop{Pass: *f.pass, Enabled: func() (bool, error) { return *on, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// at moves the clock and steps.
func (f *fixture) at(l *Loop, d time.Duration) bool {
	f.now = f.now.Add(d)
	return l.step(context.Background())
}

func TestLoopTakesOnlyWhatIsSaidWhileTheSwitchIsOn(t *testing.T) {
	f := newFixture(t) // now is 12:00, the fixture's lines are of 10:00
	on := false
	l := newLoop(f, &on)
	at := func(s, text string) string {
		return f.line("user", "demo-app", text, map[string]any{"timestamp": "2026-12-01T" + s + "Z"})
	}
	f.write("old.jsonl", at("10:00:00", "OLD-FILE"))
	p := f.write("s-1.jsonl", at("11:59:00", "BEFORE-THE-SWITCH"))
	wake := edge.TurnWakePath(l.Pass.Dir)
	if f.at(l, 0) || f.brain.calls != 0 {
		t.Fatal("a pass ran while the capture is off")
	}
	if _, err := os.Stat(wake); err == nil {
		t.Fatal("the wake file exists while the capture is off")
	}
	add := func(line string) {
		fh, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		fh.WriteString(line)
		fh.Close()
		f.touch(p, f.now)
	}
	on = true
	if !f.at(l, 2*time.Minute) { // 12:02
		t.Fatal("no pass after the switch went on")
	}
	add(at("12:03:00", "WHILE-ON"))
	if !f.at(l, 2*time.Minute) || !strings.Contains(f.brain.texts(), "WHILE-ON") { // 12:04
		t.Fatalf("not captured: %s", f.brain.texts())
	}
	on = false
	f.at(l, 2*time.Minute) // 12:06
	if _, err := os.Stat(wake); err == nil {
		t.Fatal("the wake file outlived the switch")
	}
	add(at("12:07:00", "WHILE-OFF"))
	on = true
	f.at(l, 2*time.Minute) // 12:08
	add(at("12:09:00", "ON-AGAIN"))
	f.at(l, 2*time.Minute)
	got := f.brain.texts()
	for _, never := range []string{"OLD-FILE", "BEFORE-THE-SWITCH", "WHILE-OFF"} {
		if strings.Contains(got, never) {
			t.Errorf("%s was captured", never)
		}
	}
	if !strings.Contains(got, "ON-AGAIN") || len(f.brain.rows) != 2 {
		t.Fatalf("rows:\n%s", got)
	}
}

// The manual's limit (docs/memory.md): an off no pass saw moves no start.
func TestAnOffTheLoopNeverSawKeepsTheStart(t *testing.T) {
	for seen, want := range map[bool]int{true: 0, false: 1} {
		f := newFixture(t)
		on := true
		l := newLoop(f, &on)
		f.at(l, 0) // 12:00
		if on = false; seen {
			f.at(l, 2*time.Minute)
		}
		p := f.write("s-1.jsonl", f.line("user", "demo-app", "WHILE-OFF", map[string]any{"timestamp": "2026-12-01T12:03:00Z"}))
		f.touch(p, f.now.Add(4*time.Minute))
		on = true
		f.at(l, 4*time.Minute)
		if len(f.brain.rows) != want {
			t.Errorf("off seen = %v: %d rows, want %d", seen, len(f.brain.rows), want)
		}
	}
}

func TestLoopPassesOnAWakeAndNotBefore(t *testing.T) {
	f := newFixture(t)
	on := true
	l := newLoop(f, &on)
	if !f.at(l, 0) {
		t.Fatal("no first pass")
	}
	if f.at(l, 20*time.Second) {
		t.Fatal("a pass with no wake and no tick due")
	}
	wake := edge.TurnWakePath(l.Pass.Dir)
	f.touch(wake, f.now.Add(time.Second))
	if !f.at(l, 0) {
		t.Fatal("a wake did not start a pass")
	}
	f.touch(wake, f.now.Add(2*time.Second))
	if f.at(l, 5*time.Second) {
		t.Fatal("two passes inside the gap")
	}
	if !f.at(l, 10*time.Second) {
		t.Fatal("the wake inside the gap was lost")
	}
	if f.at(l, time.Minute) || !f.at(l, time.Minute) {
		t.Fatal("the slow tick is not 2 minutes")
	}
}

func TestLoopReportsAFailureAndFailsClosedOnTheConfig(t *testing.T) {
	f := newFixture(t)
	on := true
	l := newLoop(f, &on)
	f.at(l, 0)
	at := map[string]any{"timestamp": "2026-12-01T12:01:00Z"}
	f.write("s-1.jsonl", f.line("user", "demo-app", "the key is "+scanner.Canaries()[0].Value, at)+f.line("user", "demo-app", "later", at))
	f.touch(filepath.Join(f.trans, "s-1.jsonl"), f.now.Add(time.Minute))
	f.brain.fail = true
	f.at(l, 2*time.Minute)
	if st, err := ReadStatus(l.Pass.Dir); err != nil || st.Err != "brain is down" || st.Since.IsZero() {
		t.Fatalf("status = %+v, %v", st, err)
	}
	f.brain.fail = false
	l.Enabled = func() (bool, error) { return true, errors.New("config.json cannot be read") }
	if f.at(l, 2*time.Minute); len(f.brain.rows) != 0 {
		t.Fatal("captured under a config nobody could read")
	}
	l.Enabled = func() (bool, error) { return true, nil }
	f.at(l, 2*time.Minute)
	st, err := ReadStatus(l.Pass.Dir)
	if err != nil || st.Err != "" || st.Total.Accepted != 1 || st.Total.Projects["demo-app"] != 1 || st.Total.Changed != 1 || st.Total.Bytes != int64(len("later")) || st.Total.Dropped["secret"] != 1 {
		t.Fatalf("status after recovery = %+v, %v: want each turn counted once over two tries", st, err)
	}
}

type sendFunc func(api.TurnsRequest) (api.TurnsResponse, error)

func (f sendFunc) SendTurns(_ context.Context, r api.TurnsRequest) (api.TurnsResponse, error) {
	return f(r)
}

// Since tells which turns are the daemon's. Lost, it may not become now: what
// was said between the last pass and the restart would be skipped unseen.
func TestALostStatusNeverMovesTheStart(t *testing.T) {
	f := newFixture(t)
	on := true
	l := newLoop(f, &on)
	var during Status
	l.Pass.Client = sendFunc(func(r api.TurnsRequest) (api.TurnsResponse, error) {
		during, _ = ReadStatus(l.Pass.Dir)
		return f.brain.SendTurns(context.Background(), r)
	})
	say := func(s string) {
		f.put("s-1.jsonl", f.line("user", "demo-app", s, map[string]any{"timestamp": f.now.Format(time.RFC3339Nano)}))
	}
	f.put("s-1.jsonl", f.line("user", "demo-app", "in the first pass", map[string]any{"timestamp": "2026-12-01T12:00:30Z"}))
	start := f.now
	if f.at(l, 0); !during.Since.Equal(start) {
		t.Fatalf("during the first pass status.json said since %s, want %s", during.Since, start)
	}
	f.now = f.now.Add(time.Minute)
	say("before the power went")
	path := statusPath(l.Pass.Dir)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"empty": nil, "cut": good[:20]} {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if f.at(l, 3*time.Minute) || !strings.HasPrefix(l.failed, ErrStatus.Error()) {
			t.Fatalf("%s: a pass ran, or nothing was reported: %q", name, l.failed)
		}
		if now, _ := os.ReadFile(path); !bytes.Equal(now, b) {
			t.Fatalf("%s: status.json was replaced by %s", name, now)
		}
	}
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if f.at(l, 3*time.Minute); !strings.Contains(f.brain.texts(), "before the power went") {
		t.Fatalf("lost:\n%s", f.brain.texts())
	}
	// The way out for a file nobody can mend: off, then on.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	on = false
	f.at(l, 3*time.Minute)
	on = true
	if !f.at(l, 3*time.Minute) {
		t.Fatal("off and on did not start over")
	}
	if st, err := ReadStatus(l.Pass.Dir); err != nil || !st.Since.Equal(f.now) {
		t.Fatalf("status = %+v, %v", st, err)
	}
}
