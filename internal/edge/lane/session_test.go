package lane

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// fakeClaude plays one ending per PLAY value. It never talks to anything.
const fakeClaude = `#!/bin/sh
init='{"type":"system","subtype":"init","session_id":"'"${SID:-s-1}"'","tools":['"${TOOLS:-\"Read\",\"Bash\",\"StructuredOutput\"}"'],"mcp_servers":['"$MCP"'],"permissionMode":"'"${MODE:-auto}"'"}'
turn() { echo '{"type":"assistant","message":{"id":"m'"$1"'"}}'; }
result() { echo '{"type":"result","subtype":"'"${SUBTYPE:-success}"'","is_error":'"${IS_ERROR:-false}"',"api_error_status":'"${STATUS:-null}"',"num_turns":2,"total_cost_usd":0.5,"permission_denials":[{}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100},"structured_output":'"$1"'}'; }
case "$PLAY" in
noinit) turn 1; sleep 30 ;;
real) cat "$REAL/init.json" ;;
*) echo "$init"; sleep "${AFTER_INIT:-0}" ;;
esac
case "$PLAY" in
done) turn 1; turn 1; turn 2; cat >"$BRIEF_OUT"; result '{"status":"done","summary":"built"}' ;;
blocked) result '{"status":"blocked","summary":"s","question":"which port?"}' ;;
mute) result '{"status":"blocked","summary":"s"}' ;;
failed) result '{"status":"failed","summary":"cannot"}' ;;
extra) result '{"status":"done","summary":"s","note":"x"}' ;;
long) result '{"status":"done","summary":"'"$(printf 'x%.0s' $(seq 401))"'"}' ;;
api) [ -z "$BEFORE" ] || turn 0; [ -z "$CAUSE" ] || echo '{"type":"assistant","error":"'"$CAUSE"'","message":{"id":"m1"}}'
  [ -z "$AFTER" ] || turn 2
  echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":'"${STATUS:-null}"',"usage":{},"result":"API Error: '"$STATUS"' said no"}'; exit 1 ;;
nonzero) result '{"status":"done","summary":"s"}'; exit 3 ;;
crash) echo boom >&2; exit 7 ;;
dead) exit 1 ;;
limit) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.96,"resetsAt":1798000000},"seven_day":{"utilization":0.2}}}}'; sleep 30 ;;
week) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0},"seven_day":{"utilization":0.57}}}}'; sleep 30 ;;
rejected) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}'; sleep 30 ;;
reading) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.41,"resetsAt":1798000000},"seven_day":{"utilization":0.33}}}}'; result '{"status":"done","summary":"s"}' ;;
real) cat "$REAL/rate_limit_event.json" "$REAL/result.json" ;;
turns) turn 1; turn 2; turn 3; turn 4; sleep 30 ;;
idle) sleep 30 ;;
quiet) turn 1; sleep 30 ;;
spent) for u in 3:1 3:9 4:2; do echo '{"type":"assistant","message":{"id":"m'"${u%:*}"'","usage":{"input_tokens":100,"output_tokens":'"${u#*:}"'}}}'; done; sleep 30 ;;
chatty) while :; do turn 1; sleep 0.05; done ;;
stubborn) trap '' TERM; sleep 30 & echo $! >"$PID_OUT"; wait ;;
orphan) sleep 30 & echo $! >"$PID_OUT"; result '{"status":"done","summary":"s"}' ;;
hang) sleep 300 & echo $! >"$PID_OUT"; turn 1; wait ;;
esac
`

func fake(t *testing.T, play string, env ...string) Session {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	return Session{Argv: []string{bin}, Env: append([]string{"PATH=/usr/bin:/bin", "PLAY=" + play, "BRIEF_OUT=/dev/null"}, env...),
		Dir: t.TempDir(), ID: "s-1", Tools: []string{"Bash", "Read"}, Mode: "auto", Brief: "the brief",
		Wall: 20 * time.Second, Idle: 10 * time.Second, MaxTurns: 150, Limit5h: 95, Limit7d: 55, Grace: 300 * time.Millisecond}
}

func gone(pid int) bool {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if Born(pid) == "" {
			return true
		}
	}
	return false
}

// TestSessionPlaysEachExit is the contract with the harness: one row per
// ending, each asserting the reason of the rule that ended it.
func TestSessionPlaysEachExit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		play string
		env  []string
		tune func(*Session)
		exit dlane.Exit
		why  string
	}{
		{"done", nil, nil, dlane.ExitDone, ""},
		{"blocked", nil, nil, dlane.ExitBlocked, "which port?"},
		{"mute", nil, nil, dlane.ExitCrash, "not of the schema"},
		{"failed", nil, nil, dlane.ExitCrash, "the worker gave up: cannot"},
		{"extra", nil, nil, dlane.ExitCrash, "not of the schema"},
		{"long", nil, nil, dlane.ExitCrash, "not of the schema"},
		{"nonzero", nil, nil, dlane.ExitCrash, "exit 3 with a result of done"},
		{"done", []string{"IS_ERROR=true"}, nil, dlane.ExitCrash, "reports an error"},
		{"done", []string{"SUBTYPE=error_max_turns"}, nil, dlane.ExitCrash, "reports an error"},
		{"api", []string{"STATUS=401"}, nil, dlane.ExitNoLogin, "401 API Error: 401 said no"},
		{"api", []string{"STATUS=403"}, nil, dlane.ExitNoLogin, "said no"},
		{"api", []string{"CAUSE=authentication_failed"}, nil, dlane.ExitNoLogin, "said no"},
		{"api", []string{"STATUS=429"}, nil, dlane.ExitLimit, "said no"},
		{"api", []string{"STATUS=500"}, nil, dlane.ExitUnavailable, "said no"},
		{"api", []string{"STATUS=529"}, nil, dlane.ExitUnavailable, "said no"},
		{"api", []string{"STATUS=null", "CAUSE=unknown"}, nil, dlane.ExitUnavailable, "said no"},
		{"api", []string{"STATUS=null"}, nil, dlane.ExitUnavailable, "said no"},
		{"api", []string{"STATUS=null", "CAUSE=unknown", "BEFORE=1"}, nil, dlane.ExitUnavailable, "said no"},
		{"api", []string{"STATUS=null", "CAUSE=unknown", "AFTER=1"}, nil, dlane.ExitCrash, "said no"},
		{"api", []string{"STATUS=null", "BEFORE=1"}, nil, dlane.ExitCrash, "said no"},
		{"api", []string{"STATUS=400", "CAUSE=unknown"}, nil, dlane.ExitCrash, "400 API Error"},
		{"api", []string{"STATUS=null", "CAUSE=rate_limit", "AFTER=1"}, nil, dlane.ExitCrash, "said no"},
		{"api", []string{"STATUS=null", "CAUSE=rate_limit"}, nil, dlane.ExitLimit, "said no"},
		{"api", []string{"STATUS=400"}, nil, dlane.ExitCrash, "400 API Error"},
		{"crash", nil, nil, dlane.ExitCrash, "exit 7 with no result: boom"},
		{"limit", nil, nil, dlane.ExitLimit, "5h at 96%"},
		{"week", nil, func(s *Session) { s.Limit7d = 57 }, dlane.ExitLimit, "7d at 57%"},
		{"rejected", nil, nil, dlane.ExitLimit, "the plan refused"},
		{"turns", nil, func(s *Session) { s.MaxTurns = 3 }, dlane.ExitTimeout, "over 3 turns"},
		{"idle", nil, func(s *Session) { s.Idle = 300 * time.Millisecond }, dlane.ExitUnavailable, "no stream event for 300ms"},
		{"quiet", nil, func(s *Session) { s.Idle = 300 * time.Millisecond }, dlane.ExitTimeout, "no stream event for 300ms"},
		{"idle", nil, func(s *Session) { s.Wall = 300 * time.Millisecond }, dlane.ExitUnavailable, "no end after 300ms"},
		{"stubborn", []string{"PID_OUT=/dev/null"}, func(s *Session) { s.Wall, s.Idle, s.Grace = 300*time.Millisecond, 600*time.Millisecond, time.Second }, dlane.ExitUnavailable, "no end after 300ms"},
		{"chatty", nil, func(s *Session) { s.Wall = 400 * time.Millisecond }, dlane.ExitTimeout, "no end after 400ms"},
		{"noinit", nil, nil, dlane.ExitRefused, "a assistant event came before init"},
		{"done", []string{"SID=other"}, nil, dlane.ExitRefused, "session id is not the one minted"},
		{"done", []string{`TOOLS="Read","Bash","Agent","StructuredOutput"`}, nil, dlane.ExitRefused, `tools are ["Agent" "Bash" "Read" "StructuredOutput"]`},
		{"done", []string{`TOOLS="Read","Bash"`}, nil, dlane.ExitRefused, `tools are ["Bash" "Read"]`},
		{"done", []string{`MCP={"name":"railway"}`}, nil, dlane.ExitRefused, "1 MCP servers are attached"},
		{"done", []string{"MODE=bypassPermissions"}, nil, dlane.ExitRefused, `permission mode is "bypassPermissions"`},
	} {
		brief := filepath.Join(t.TempDir(), "brief")
		s := fake(t, c.play, append(c.env, "BRIEF_OUT="+brief, "AFTER_INIT="+map[bool]string{true: "1", false: "0"}[c.exit == dlane.ExitRefused])...)
		if c.tune != nil {
			c.tune(&s)
		}
		start := time.Now()
		o, err := s.Run(context.Background())
		if err != nil || o.Exit != c.exit || !strings.Contains(o.Why, c.why) {
			t.Errorf("%s %v: got %s %q (%v), want %s with %q", c.play, c.env, o.Exit, o.Why, err, c.exit, c.why)
		}
		if o.Unsure != (c.play == "idle" || c.play == "stubborn") { // no answer came
			t.Errorf("%s %v: unsure %v of what it used", c.play, c.env, o.Unsure)
		}
		if took := time.Since(start); took > 8*time.Second {
			t.Errorf("%s: took %s: a kill waited on something", c.play, took)
		}
		// A refused start is killed at init, a second before the fake would go on.
		if _, err := os.Stat(brief); c.exit == dlane.ExitRefused && err == nil {
			t.Errorf("%s %v: the session ran past a refused start", c.play, c.env)
		}
	}
}

func TestSessionReadsTheResult(t *testing.T) {
	t.Parallel()
	brief := filepath.Join(t.TempDir(), "brief")
	var stream bytes.Buffer
	s := fake(t, "done", "BRIEF_OUT="+brief)
	s.Stream = &stream
	o, err := s.Run(context.Background())
	if err != nil || o.Exit != dlane.ExitDone || o.Turns != 2 || o.Tokens != 115 || o.Cost != 0.5 || o.Denials != 1 || o.Events != 5 || o.Why != "built" {
		t.Fatalf("got %+v (%v), want done, 2 turns by message id, 115 tokens, 1 denial, 5 events", o, err)
	}
	if b, _ := os.ReadFile(brief); string(b) != "the brief" {
		t.Errorf("stdin was %q, want the brief", b)
	}
	if n := strings.Count(stream.String(), "\n"); n != 5 {
		t.Errorf("the stream copy has %d lines, want 5", n)
	}
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	s = fake(t, "reading")
	s.Now = func() time.Time { return now }
	o, _ = s.Run(context.Background())
	want := dlane.Meter{FiveHour: 41, SevenDay: 33, At: now, Resets: time.Unix(1798000000, 0).UTC()}
	if o.Exit != dlane.ExitDone || o.Meter != want {
		t.Errorf("got %s meter %+v, want done with %+v", o.Exit, o.Meter, want)
	}
}

// TestSessionReadsTheRealStream plays lines of the shape claude 2.1.355 writes;
// the values of the limits are made up.
func TestSessionReadsTheRealStream(t *testing.T) {
	t.Parallel()
	data, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	s := fake(t, "real", "REAL="+data)
	s.Tools = []string{"Read", "Edit", "Write", "Glob", "Grep", "Bash"}
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	o, err := s.Run(context.Background())
	want := dlane.Meter{FiveHour: 55, SevenDay: 29, At: now, Resets: time.Unix(1800000000, 0).UTC(), Resets7d: time.Unix(1800500000, 0).UTC()}
	if err != nil || o.Exit != dlane.ExitDone || o.Meter != want || o.Tokens != 26246 || !strings.HasPrefix(o.Why, "Created c.txt") {
		t.Errorf("got %+v (%v), want done with %+v and 26246 tokens", o, err, want)
	}
}

// TestSessionKillTakesTheGroup: a child that ignores SIGTERM dies at the
// grace, and one left in the background does not outlive a clean end.
func TestSessionKillTakesTheGroup(t *testing.T) {
	t.Parallel()
	for _, play := range []string{"stubborn", "orphan"} {
		out := filepath.Join(t.TempDir(), "pid")
		s := fake(t, play, "PID_OUT="+out)
		s.Idle = 500 * time.Millisecond
		o, err := s.Run(context.Background())
		want := map[string]dlane.Exit{"stubborn": dlane.ExitUnavailable, "orphan": dlane.ExitDone}[play]
		if err != nil || o.Exit != want {
			t.Fatalf("%s: got %s %q (%v), want %s", play, o.Exit, o.Why, err, want)
		}
		b, _ := os.ReadFile(out)
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || !gone(pid) {
			t.Errorf("%s: its background child %q is still alive", play, b)
		}
	}
}

func TestSessionStopsWithItsContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	s := fake(t, "idle")
	s.Started = func(int, string) error { cancel(); return nil }
	if o, err := s.Run(ctx); err != nil || o.Exit != dlane.ExitInterrupted {
		t.Fatalf("got %s %q (%v), want interrupted", o.Exit, o.Why, err)
	}
}

// TestHelperExecutor is the executor of TestExecutorKilledMidRun: it
// journals the start as lane run does, then stays in the session.
func TestHelperExecutor(t *testing.T) {
	dir := os.Getenv("LANE_HELPER")
	if dir == "" {
		return // only TestExecutorKilledMidRun starts it as its helper process; a skip would fail the gate
	}
	j := Journal{Path: filepath.Join(dir, "journal.jsonl")}
	s := fake(t, "hang", "PID_OUT="+filepath.Join(dir, "pid"))
	s.Started = func(pid int, born string) error {
		return j.Append(Entry{At: time.Now(), Kind: EntryStart, Item: "PERCEPTR-4", Role: dlane.RoleWriter, Round: 1, Session: "s-1", PID: pid, Born: born})
	}
	_, _ = s.Run(context.Background())
}

// TestExecutorKilledMidRun: SIGKILL of the executor leaves the session
// alive; the next start writes one interrupted exit, kills the group and
// counts no attempt.
func TestExecutorKilledMidRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperExecutor$")
	cmd.Env = append(os.Environ(), "LANE_HELPER="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for end := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_ = cmd.Wait()
	if pid == 0 || Born(pid) == "" {
		t.Fatalf("the session's child (pid %d) is not alive after the executor died: nothing to sweep", pid)
	}
	j := Journal{Path: filepath.Join(dir, "journal.jsonl")}
	now := time.Now()
	if es, _ := j.Read(); Fold(es, now).Open == nil {
		t.Fatal("the journal has no open start")
	}
	open, err := j.Recover(now, 300*time.Millisecond)
	if err != nil || open == nil || open.Item != "PERCEPTR-4" {
		t.Fatalf("Recover = %+v, %v", open, err)
	}
	if !gone(pid) || groupLives(open.PID) {
		t.Errorf("the session's group (leader %d, child %d) outlived the sweep", open.PID, pid)
	}
	if again, err := j.Recover(now, time.Second); again != nil || err != nil {
		t.Errorf("a second sweep found %+v, %v", again, err)
	}
	es, _ := j.Read()
	tally := Fold(es, now)
	last := es[len(es)-1]
	if len(es) != 2 || last.Exit != dlane.ExitInterrupted || !strings.Contains(last.Why, "process group was killed") {
		t.Errorf("journal = %+v, want the start and one interrupted exit", es)
	}
	if it := tally.Items["PERCEPTR-4"]; tally.Open != nil || tally.Interrupted != 1 || it.Attempts != 0 || it.Last != dlane.ExitInterrupted {
		t.Errorf("tally = %+v, want no open start, one interruption, no attempt", tally)
	}
}

// TestRecoverReadsTheStream: the executor died with its session's usage and
// its reading of the plan in memory. Both are in the stream it wrote, and a
// reading is taken to be as old as the start: nothing says when it came.
func TestRecoverReadsTheStream(t *testing.T) {
	t.Parallel()
	const (
		turn    = `{"type":"assistant","message":{"id":"m%d","usage":{"input_tokens":100,"output_tokens":%d}}}` + "\n"
		reading = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.41},"seven_day":{"utilization":0.33}}}}` + "\n"
		result  = `{"type":"result","subtype":"success","num_turns":2,"usage":{"output_tokens":7}}` + "\n"
	)
	at := time.Now().Add(-10 * time.Minute)
	for name, c := range map[string]struct {
		stream string
		tokens int64
		turns  int
		meter  float64
		blind  int
	}{
		"turns and a reading":  {fmt.Sprintf(turn, 1, 1) + reading + fmt.Sprintf(turn, 1, 9) + fmt.Sprintf(turn, 2, 2) + `{"type":"assi`, 211, 2, 41, 0},
		"turns and no reading": {fmt.Sprintf(turn, 1, 9), 109, 1, 0, 1},
		"its result":           {fmt.Sprintf(turn, 1, 9) + reading + result, 7, 1, 41, 0},
		"nothing":              {"", 0, 0, 0, 1},
	} {
		dir := t.TempDir()
		j := journalOf(dir)
		if err := j.Append(Entry{At: at, Kind: EntryStart, Item: "DEMO-1", Role: dlane.RoleWriter, Session: "s-1"}); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "log/DEMO-1-s-1.jsonl", c.stream)
		if _, err := j.Recover(time.Now(), time.Second); err != nil {
			t.Fatal(err)
		}
		es, _ := j.Read()
		got := Fold(es, time.Now())
		if e := es[1]; e.Tokens != c.tokens || e.Turns != c.turns || got.Meter.FiveHour != c.meter || got.Blind(got.Meter.At) != c.blind || c.meter > 0 && !got.Meter.At.Equal(at) {
			t.Errorf("%s: %+v, meter %+v, %d blind", name, e, got.Meter, got.Blind(got.Meter.At))
		}
	}
}

func TestFoldCounts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	exit := func(m int, role string, e dlane.Exit, events int) Entry {
		return Entry{At: ago(m), Kind: EntryExit, Item: "PERCEPTR-4", Role: role, Session: "s", Exit: e, Events: events, Tokens: 10}
	}
	es := []Entry{
		exit(200, dlane.RoleWriter, dlane.ExitGateRed, 9),
		exit(190, dlane.RoleWriter, dlane.ExitCrash, 0),
		{At: ago(180), Kind: EntryReset, Item: "PERCEPTR-4"},
		exit(90, dlane.RoleWriter, dlane.ExitInterrupted, 3),
		exit(50, dlane.RoleWriter, dlane.ExitInterrupted, 3),
		exit(40, dlane.RoleWriter, dlane.ExitLimit, 3),
		exit(35, dlane.RoleReviewer, dlane.ExitTimeout, 3),
		exit(30, dlane.RoleWriter, dlane.ExitTimeout, 3),
		{At: ago(20), Kind: EntryExit, Item: "PERCEPTR-4", Session: "s", Exit: dlane.ExitCrash, Meter: &dlane.Meter{FiveHour: 50, At: ago(21)}},
		exit(10, dlane.RoleWriter, dlane.ExitCrash, 0),
		{At: ago(25), Kind: EntryStart, Item: "PERCEPTR-4", Session: "old"},
		{At: ago(5), Kind: EntryStart, Item: "PERCEPTR-4", Session: "new"},
	}
	got := Fold(es, now)
	it := got.Items["PERCEPTR-4"]
	if it.Attempts != 2 || it.Tokens != 60 || it.Last != dlane.ExitCrash {
		t.Errorf("item = %+v, want 2 attempts since the reset (timeout, crash; not the limit, the interruptions or the reviewer's), 60 tokens", it)
	}
	if got.Interrupted != 1 || got.DeadCrashes != 2 || got.Blind(got.Meter.At) != 1 || got.Meter.FiveHour != 50 || got.Open == nil || got.Open.Session != "new" {
		t.Errorf("tally = %+v open %+v, want 1 interruption in the hour, 2 dead crashes, 1 blind start, 5h 50, the newest start open", got, got.Open)
	}
}

// TestThreeCutsInARowStopTheLane: hours apart, no hour holds three of them,
// and no attempt counts one, so an executor that dies in every session would
// pay for them without end.
func TestThreeCutsInARowStopTheLane(t *testing.T) {
	t.Parallel()
	now := time.Now()
	exit := func(h int, e dlane.Exit, why string) Entry {
		return Entry{At: now.Add(-time.Duration(h) * time.Hour), Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Session: "s", Exit: e, Why: why, Events: 3, Turns: 2}
	}
	const died, stop = "the executor died; the session's process group was killed", dlane.ExitInterrupted
	resume := Entry{At: now, Kind: EntryResume}
	for want, es := range map[int][]Entry{3: {exit(9, stop, "x"), exit(6, stop, "x"), exit(3, stop, died)}, 1: {exit(9, stop, "x"), exit(6, stop, "x"), exit(4, dlane.ExitCrash, "x"), exit(3, stop, died)},
		0: {exit(9, stop, "x"), exit(6, stop, "x"), exit(3, stop, died), resume}} {
		if got := Fold(es, now); got.Cut != want || got.Interrupted != 0 || want > 0 && got.CutWhy != died {
			t.Errorf("%d in a row %q, %d in the hour, want %d and 0", got.Cut, got.CutWhy, got.Interrupted, want)
		}
	}
	r, _, _, _ := looper(t, "DEMO-1")
	write(t, r.Dir, "log/x", "")
	for _, h := range []int{9, 6, 3} {
		if err := r.journal().Append(exit(h, stop, died)); err != nil {
			t.Fatal(err)
		}
	}
	err := r.Once(context.Background())
	why, _ := Stopped(r.Dir)
	if err == nil || why != "three sessions in a row were interrupted: ultron lane resume demo-app to go on. The last one: "+died || sessions(t, r, dlane.RoleWriter) != 0 {
		t.Errorf("%v, the stop file says %q", err, why)
	}
	if _, err := Resume(r.Dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != 1 {
		t.Errorf("after his resume: %v", err)
	}
}

// TestFoldStopsOnRefusedStarts: a start refused at its first event costs no
// attempt, so only the lane's own stop bounds it.
func TestFoldStopsOnRefusedStarts(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: dlane.ExitRefused, Events: 1}
	limit := e
	limit.Exit = dlane.ExitLimit
	if got := Fold([]Entry{e, e}, now); got.DeadCrashes != 2 || got.Items["DEMO-1"].Attempts != 0 {
		t.Errorf("%+v", got)
	}
	if got := Fold([]Entry{e, limit}, now); got.DeadCrashes != 0 || !got.Limited.Equal(now) {
		t.Errorf("a limit between them: %+v", got)
	}
}

func TestJournalDropsOnlyATornLastLine(t *testing.T) {
	t.Parallel()
	j := Journal{Path: filepath.Join(t.TempDir(), "journal.jsonl")}
	for i := range 2 {
		if err := j.Append(Entry{Kind: EntryStart, Round: i + 1}); err != nil {
			t.Fatal(err)
		}
	}
	f, _ := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"kind":"exi`)
	f.Close()
	if es, err := j.Read(); err != nil || len(es) != 2 || es[1].Round != 2 {
		t.Fatalf("Read = %+v, %v, want the two whole lines", es, err)
	}
	if fi, _ := os.Stat(j.Path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	if err := os.WriteFile(j.Path, []byte("{\"kind\":\"start\"}\nnot json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Read(); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a broken line in the middle: got %v, want an error naming line 2", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	_ = os.Symlink(j.Path, link)
	if err := (Journal{Path: link}).Append(Entry{Kind: EntryStart}); err == nil {
		t.Error("a journal behind a symlink was written")
	}
}

// TestKillGroupSparesAnotherProcess: a pid whose start time is not the
// journaled one is another process, and is left alone.
func TestKillGroupSparesAnotherProcess(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	if KillGroup(pid, "Mon Jan  1 00:00:00 2001", time.Second) || KillGroup(pid, "", time.Second) || Born(pid) == "" {
		t.Fatal("a process with another start time was killed")
	}
	if !KillGroup(pid, Born(pid), time.Second) || !gone(pid) {
		t.Fatal("the process the journal names was not killed")
	}
}

// TestTailKeepsWholeWords: the first word of a cut tail may be half a secret.
func TestTailKeepsWholeWords(t *testing.T) {
	t.Parallel()
	var whole, long tail
	_, _ = whole.Write([]byte("one  two\nthree\n"))
	_, _ = long.Write([]byte("half" + strings.Repeat("x", 390) + " two\nthree four\n"))
	if whole.String() != "one two three" || long.String() != "two three four" {
		t.Errorf("%q, %q", whole.String(), long.String())
	}
}

// TestAPIFailuresCostNoAttempt: a refused login stops the lane until it is
// resumed, a failing API is waited for.
func TestAPIFailuresCostNoAttempt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	exit := func(e dlane.Exit) Entry {
		return Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: e, Why: "said no", Events: 2}
	}
	login := Fold([]Entry{exit(dlane.ExitNoLogin)}, now)
	if login.NoLogin != "said no" || login.Items["DEMO-1"].Attempts != 0 {
		t.Errorf("no login: %+v", login)
	}
	if got := Fold([]Entry{exit(dlane.ExitNoLogin), {At: now, Kind: EntryResume}}, now); got.NoLogin != "" {
		t.Errorf("after his resume: %+v", got)
	}
	if got := Fold([]Entry{exit(dlane.ExitUnavailable)}, now); !got.Unavailable.Equal(now) || got.Items["DEMO-1"].Attempts != 0 {
		t.Errorf("a failing API: %+v", got)
	}
	down, resume := exit(dlane.ExitUnavailable), Entry{At: now, Kind: EntryResume}
	for want, es := range map[int][]Entry{3: {down, down, down}, 1: {down, down, exit(dlane.ExitDone), down}, 0: {down, down, resume}} {
		if got := Fold(es, now).Outages; got != want {
			t.Errorf("%d failures in a row, want %d", got, want)
		}
	}
}

// TestKilledSessionCountsItsTokens: no result says them, the messages do,
// each once however many blocks it came in.
func TestKilledSessionCountsItsTokens(t *testing.T) {
	t.Parallel()
	s := fake(t, "spent", "BRIEF_OUT=/dev/null")
	s.Wall = 500 * time.Millisecond
	if o, err := s.Run(context.Background()); err != nil || o.Exit != dlane.ExitTimeout || o.Tokens != 211 || o.Turns != 2 {
		t.Errorf("got %+v (%v), want a timeout, 109 + 102 tokens and 2 turns", o, err)
	}
}

// TestJournalGoesOnAfterATornLine: a power cut costs the line it cut.
func TestJournalGoesOnAfterATornLine(t *testing.T) {
	t.Parallel()
	for _, before := range []string{"", `{"kind":"claim","item":"DEMO-1"}` + "\n"} {
		j := Journal{Path: filepath.Join(t.TempDir(), "journal.jsonl")}
		if err := os.WriteFile(j.Path, []byte(before+`{"kind":"sta`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := j.Append(Entry{Kind: EntryGate, Item: "DEMO-2"}); err != nil {
			t.Fatal(err)
		}
		if err := j.Append(Entry{Kind: EntryGate, Item: "DEMO-3"}); err != nil {
			t.Fatal(err)
		}
		es, err := j.Read()
		if want := strings.Count(before, "\n") + 2; err != nil || len(es) != want || es[len(es)-2].Item != "DEMO-2" || es[len(es)-1].Item != "DEMO-3" {
			t.Errorf("after %q: %v, %+v", before, err, es)
		}
	}
}
