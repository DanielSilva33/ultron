package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// checkBench is an edge agent's checks against a brain that finds found of 5
// pieces; the seen requests are the probed days and the signals.
type checkBench struct {
	*mirrorBench
	loop          *checkLoop
	found         int
	probe, signal int // status
	seen          []string
	log           bytes.Buffer
	awake         time.Duration
}

func newCheckBench(t *testing.T) *checkBench {
	b := &checkBench{mirrorBench: newMirrorBench(t, notesRoot), found: 5, probe: 200, signal: 200}
	b.now = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	docs := b.url
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case api.ProbePath:
			if got := bearerOf(r); got != "Bearer ult_agent_test" {
				t.Errorf("the probe carries %q", got)
			}
			b.seen = append(b.seen, "probe "+r.URL.RawQuery)
			w.WriteHeader(b.probe)
			day := r.URL.Query().Get("day")
			fmt.Fprintf(w, `{"day":%q,"found":%d,"pieces":[{"id":"a","rank":1},{"id":"b"},{"id":"c"},{"id":"d"},{"id":"e"}]}`, day, b.found)
		case api.SignalsPath:
			body, _ := io.ReadAll(r.Body)
			b.seen = append(b.seen, bearerOf(r)+" "+string(bytes.TrimSpace(body)))
			w.WriteHeader(b.signal)
			_, _ = w.Write([]byte(`{"count":1}`))
		default:
			b.seen = append(b.seen, "index")
			http.Redirect(w, r, docs+r.URL.Path, http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	b.restart()
	return b
}

// restart is the agent started anew: it knows only what the files say.
func (b *checkBench) restart() {
	b.loop = newCheckLoop(b.home, b.url, "demo-app", slog.New(slog.NewTextHandler(&b.log, nil)))
	b.loop.Now = func() time.Time { return b.now }
	b.loop.Awake = func() time.Duration { return b.awake }
}

// after moves the clock, lets the agent look and compares what it asked.
func (b *checkBench) after(d time.Duration, step string, want ...string) {
	b.t.Helper()
	b.now, b.awake, b.seen = b.now.Add(d), b.awake+d, nil
	b.loop.step(context.Background())
	if !slices.Equal(b.seen, want) {
		b.t.Errorf("%s: the brain saw %q, want %q", step, b.seen, want)
	}
}

func failed(check string) string {
	return `Bearer ult_agent_test {"project":"demo-app","kind":"self-check-failed","fingerprint":"` + check + `"}`
}

func passed(check string) string {
	return strings.TrimSuffix(failed(check), "}") + `,"over":true}`
}

// One probe a UTC day, of yesterday, whoever ran it; days off are not made up.
func TestAgentProbesOnceADay(t *testing.T) {
	b := newCheckBench(t)
	b.after(0, "first look", "probe day=2026-12-21")
	b.after(time.Minute, "a minute later")
	b.after(14*time.Hour, "the same day, 23:01")
	b.restart()
	b.after(time.Minute, "a restart")
	b.after(time.Hour, "after midnight UTC", "probe day=2026-12-22")
	b.after(5*24*time.Hour, "five days off", "probe day=2026-12-27")
	b.after(time.Hour, "one catch-up only")
	b.now = b.now.Add(24 * time.Hour)
	c, err := agentClient(b.home, b.url)
	if err != nil {
		t.Fatal(err)
	}
	if err := probeCheck(context.Background(), c, b.home, "", b.now, io.Discard); err != nil {
		t.Fatal(err)
	}
	b.after(time.Minute, "a probe by hand came first")
	if ds, err := readProbes(b.home, "", b.now); err != nil || len(ds) != 3 {
		t.Errorf("the report reads %+v, %v; want the three days of its last seven", ds, err)
	}
}

// The index check follows an index run that ended, at most every 30 minutes,
// and once for all the runs it missed.
func TestAgentChecksTheIndexAfterARun(t *testing.T) {
	b := newCheckBench(t)
	b.note("a.md")
	b.held["notes"] = []string{"a.md"}
	b.after(0, "no index run yet", "probe day=2026-12-21")
	b.ran("notes")
	b.after(0, "a run ended", "index")
	b.after(2*time.Hour, "no run since")
	b.ran("notes")
	b.after(0, "a second run", "index")
	b.ran("notes")
	b.after(10*time.Minute, "a third one too soon")
	b.restart()
	b.after(10*time.Minute, "a restart is no reason")
	b.after(10*time.Minute, "30 minutes on", "index")
	for range 3 {
		b.ran("notes")
	}
	b.after(3*time.Hour, "three runs missed", "index")
	b.after(3*time.Hour, "and caught up")
	m, err := readMirror(b.home)
	if err != nil || !m.At.Equal(b.now.Add(-3*time.Hour)) || m.Roots != 1 || len(m.Gaps) != 0 {
		t.Errorf("the report reads %+v, %v", m.mirrorSum, err)
	}
	b.now = m.At.Add(-24 * time.Hour)
	if !mirrorDue(b.home, b.now) {
		t.Error("a clock set back stops the check until it catches up")
	}
}

// A failure is a doctor signal, once a day while it lasts. A try without a
// verdict tells nothing until a second one, and a signal the brain did not
// take goes out again.
func TestAgentSignalsAFailingCheck(t *testing.T) {
	b := newCheckBench(t)
	b.found = 2
	b.after(0, "under 3 of 5", "probe day=2026-12-21", failed("probe"))
	b.after(time.Hour, "the same day")
	b.probe = 500
	b.after(24*time.Hour, "no answer", "probe day=2026-12-22")
	b.after(time.Minute, "not at once again")
	b.signal = 500
	b.after(30*time.Minute, "a second time", "probe day=2026-12-22", failed("probe"))
	b.signal = 200
	b.after(30*time.Minute, "the signal was not taken", "probe day=2026-12-22", failed("probe"))
	b.after(30*time.Minute, "told today", "probe day=2026-12-22")
	b.probe, b.found = 200, 5
	b.after(30*time.Minute, "it passes", "probe day=2026-12-22", passed("probe"))

	b.note("a.md") // the brain does not hold it
	b.ran("notes")
	b.after(0, "a new file", "index")
	b.now = b.now.Add(time.Hour)
	b.ran("notes")
	b.after(0, "left behind", "index", failed("index"))
	b.now = b.now.Add(time.Hour)
	b.ran("notes")
	b.after(0, "still left behind", "index")
	b.now = b.now.Add(-time.Hour)
	b.restart()
	b.loop.Signal = nil
	b.now = b.now.Add(2 * time.Hour)
	b.ran("notes")
	b.after(0, "no project to tell", "index")
	if s := b.log.String(); strings.Contains(s, "ult_") || !strings.Contains(s, "check=probe error=\"FAIL: the probe found 2 of 5\"") {
		t.Errorf("log:\n%s", s)
	}
}

// A run by hand holds the check: the agent steps aside and signals nothing,
// and so does --signal the other way round.
func TestAgentAndHandTakeTurns(t *testing.T) {
	b := newCheckBench(t)
	b.ran("notes")
	free := []func(){}
	for _, p := range []string{probesPath(b.home), mirrorPath(b.home)} {
		unlock, err := lockFile(p+".lock", errCheckBusy)
		if err != nil {
			t.Fatal(err)
		}
		free = append(free, unlock)
	}
	b.after(0, "both checks are held")
	b.after(31*time.Minute, "and still are")
	t.Setenv("ULTRON_BRAIN_URL", b.url)
	for _, flag := range []string{"--probe", "--index"} {
		if err := doctor([]string{flag, "--signal", "demo-app"}); !errors.Is(err, errCheckBusy) || len(b.seen) != 0 {
			t.Errorf("%s: %v, the brain saw %q", flag, err, b.seen)
		}
	}
	for _, f := range free {
		f()
	}
	b.after(31*time.Minute, "free again", "index", "probe day=2026-12-21")
}

// A check that hangs or panics is a failure and ends; the other still runs.
func TestAgentOutlivesACheck(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	var told []string
	ran := 0
	always := func(time.Time) bool { return true }
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	l := &checkLoop{Log: slog.New(slog.NewTextHandler(&log, nil)), Now: func() time.Time { return now }, Limit: 10 * time.Millisecond, Grace: 10 * time.Millisecond,
		Signal: func(_ context.Context, req api.SignalRequest) error { told = append(told, req.Fingerprint); return nil },
		Checks: []*agentCheck{
			{name: "hangs", due: always, run: func(context.Context, time.Time) error { <-hang; return nil }},
			{name: "panics", due: always, run: func(context.Context, time.Time) error { panic("boom") }},
			{name: "passes", due: always, run: func(context.Context, time.Time) error { ran++; return nil }},
		}}
	began := time.Now()
	for range 2 {
		l.step(context.Background())
		now = now.Add(checkGap)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("a check that hangs held the others for %s", d)
	}
	if !slices.Equal(told, []string{"hangs", "panics"}) || ran != 2 || !strings.Contains(log.String(), "did not stop") || !strings.Contains(log.String(), "panic: boom") {
		t.Errorf("signals %q, the last check ran %d times, log\n%s", told, ran, log.String())
	}
}

// Nobody prompts the probe: it goes to a brain on this machine only.
func TestAgentProbesOnlyALocalBrain(t *testing.T) {
	for url, want := range map[string]int{"http://127.0.0.1:7730": 3, "https://brain.example": 2, "http://10.0.0.5:7730": 2} {
		if l := newCheckLoop(t.TempDir(), url, "", slog.Default()); len(l.Checks) != want || l.Checks[0].name != "index" {
			t.Errorf("%s: %d checks, want %d, the index first and the backup", url, len(l.Checks), want)
		}
	}
}

// A run left behind holds the check's lock: the tries it refuses are the same
// failure, not a run elsewhere. Once it ends the check runs again.
func TestAgentSignalsACheckItLeftBehind(t *testing.T) {
	hang := make(chan struct{})
	lock := filepath.Join(t.TempDir(), "lock")
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	told := 0
	began := make(chan struct{}, 200)
	c := &agentCheck{name: "index", due: func(time.Time) bool { return true }, run: func(context.Context, time.Time) error {
		unlock, err := lockFile(lock, errCheckBusy)
		if err != nil {
			return err
		}
		defer unlock()
		began <- struct{}{}
		<-hang
		return nil
	}}
	l := &checkLoop{Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }, Limit: 10 * time.Millisecond, Grace: 10 * time.Millisecond,
		Signal: func(context.Context, api.SignalRequest) error { told++; return nil }, Checks: []*agentCheck{c}}
	step := func() {
		l.step(context.Background())
		now = now.Add(checkGap)
	}
	step()
	<-began
	if told != 0 {
		t.Errorf("one try without a verdict sent %d signals", told)
	}
	step()
	if told != 1 || len(began) != 0 {
		t.Errorf("a check left behind: %d signals and %d more runs, want 1 and 0", told, len(began))
	}
	close(hang)
	for range 100 { // the run still has to end
		if step(); c.told == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(began) == 0 || told != 1 || c.told != "" {
		t.Errorf("after it ended: %d more runs, %d signals, told %q; want a run that passes", len(began), told, c.told)
	}
}

// The real agent with a valid operator token at hand: whatever it asks the
// brain by itself, over one failing round of every check, never carries it.
func TestAgentNeverSendsTheOperatorToken(t *testing.T) {
	bin := buildUltron(t)
	b := newMirrorBench(t, notesRoot)
	b.note("a.md") // two runs passed it over, so the index check fails
	b.now = b.now.Add(-2 * time.Hour)
	b.ran("notes")
	b.check("first", "", "")
	b.now = b.now.Add(time.Hour)
	b.ran("notes")
	if _, err := operatorToken(b.home, "this test"); err != nil {
		t.Fatalf("the file the agent must leave alone is not valid: %v", err)
	}
	type call struct{ path, bearer string }
	calls, docs := make(chan call, 100), b.url
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- call{r.URL.Path, bearerOf(r)}
		switch r.URL.Path {
		case api.ProbePath:
			// The day it asks for: with another one the check stays due and signals nothing.
			_, _ = fmt.Fprintf(w, `{"day":%q,"found":0,"pieces":[{"id":""},{"id":""},{"id":""},{"id":""},{"id":""}]}`, r.URL.Query().Get("day"))
		case api.DocRootPath:
			http.Redirect(w, r, docs+r.URL.Path, http.StatusTemporaryRedirect)
		case api.IngestPath:
			_, _ = w.Write([]byte(`{"cursor":0}`))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	cmd, errb := startAgent(t, bin, b.home, srv.URL)
	want := map[string]string{api.ProbePath: "Bearer ult_agent_test", api.DocRootPath: "Bearer ult_edge_test", api.SignalsPath: "Bearer ult_agent_test"}
	left := map[string]int{api.ProbePath: 1, api.DocRootPath: 1, api.SignalsPath: 2}
	for limit := time.After(20 * time.Second); len(left) > 0; {
		select {
		case c := <-calls:
			if c.bearer != "Bearer ult_agent_test" && c.bearer != "Bearer ult_edge_test" || want[c.path] != "" && c.bearer != want[c.path] {
				t.Errorf("%s carries %q", c.path, c.bearer)
			}
			if left[c.path]--; left[c.path] <= 0 {
				delete(left, c.path)
			}
		case <-limit:
			t.Fatalf("the agent never asked %v", left)
		}
	}
	stopAgent(t, cmd, errb)
}

// The real agent ships while a probe hangs, and stops cleanly in the middle.
func TestAgentShipsWhileACheckHangs(t *testing.T) {
	bin := buildUltron(t)
	home := t.TempDir()
	writeTokens(t, home)
	put := func(path, text string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(home, "tokens", "edge"), "ult_edge_test")
	// A limits source, so every half of the agent runs and has to stop.
	put(config.ConfigPath(home), `{"version":1,"roots":[],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "limits":{"sources":[{"path":"`+home+`/limits.json","shape":"pixel","meter":"anthropic-plan"}]}}`)
	probed, ended, shipped, stop := make(chan struct{}), make(chan struct{}), make(chan struct{}, 9), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case api.ProbePath:
			close(probed)
			select {
			case <-stop:
			case <-r.Context().Done():
			}
			close(ended)
		case api.IngestPath:
			shipped <- struct{}{}
			_, _ = w.Write([]byte(`{"cursor":0}`))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	defer close(stop)
	cmd, errb := startAgent(t, bin, home, srv.URL)
	select {
	case <-probed:
	case <-time.After(20 * time.Second):
		t.Fatal("the agent asked for no probe")
	}
	for len(shipped) > 0 {
		<-shipped
	}
	put(filepath.Join(config.SpoolDir(home), time.Now().UTC().Format(time.DateOnly)+".jsonl"), "{}\n")
	select {
	case <-shipped:
	case <-ended:
		t.Error("the hanging probe held the spool back")
	case <-time.After(20 * time.Second):
		t.Error("the spool was not shipped")
	}
	stopAgent(t, cmd, errb)
}
