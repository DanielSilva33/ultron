package governor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// halted is a home every spawn is refused in, by the switch and by the
// 5-hour window.
func halted(t *testing.T) string {
	t.Helper()
	home := hot(t)
	if _, err := (sessionfile.Store{Home: home}).SetHalt(t0, "freeze"); err != nil {
		t.Fatal(err)
	}
	return home
}

// hot is a home whose state refuses every spawn: the 5-hour window is full.
func hot(t *testing.T) string {
	t.Helper()
	st := calm()
	st.Meter.Windows[0].Utilization = 99
	home := t.TempDir()
	if err := Write(StatePath(home), *st); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestCheckDeniesOnAFreshState(t *testing.T) {
	o := Check(halted(t), spawn, deny(), t0)
	if f := o.Deny(); o.Fail != "" || f == nil || f.Rule != RuleHalt {
		t.Fatalf("%+v", o)
	}
}

// Every way the state can be unusable allows, and says why. The state on
// disk is one that would refuse, so an allow is the fail-open path.
func TestCheckFailsOpen(t *testing.T) {
	raw := func(body string) string {
		home := hot(t)
		if err := os.WriteFile(StatePath(home), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	locked := hot(t)
	if err := os.Chmod(StatePath(locked), 0); err != nil {
		t.Fatal(err)
	}
	would := `"written_at":"2026-12-22T12:00:00Z","meter":{"sampled_at":"2026-12-22T12:00:00Z","windows":[{"minutes":300,"utilization":99}]}`
	for _, c := range []struct {
		name, home string
		now        time.Time
		want       string
	}{
		{"missing", t.TempDir(), t0, FailMissing},
		{"unreadable", locked, t0, FailUnreadable},
		{"malformed", raw(`{"v":1,` + would), t0, FailMalformed},
		{"newer version", raw(`{"v":2,` + would + `}`), t0, FailNewer},
		{"stale", hot(t), t0.Add(MaxAge + time.Second), FailStale},
	} {
		o := Check(c.home, spawn, deny(), c.now)
		if o.Fail != c.want || o.Deny() != nil || len(o.Findings) != 0 {
			t.Errorf("%s: %+v, want an allow with fail %q", c.name, o, c.want)
		}
		// The operator's switch holds without the state, and only the switch.
		if _, err := (sessionfile.Store{Home: c.home}).SetHalt(t0, ""); err != nil {
			t.Fatal(err)
		}
		if o := Check(c.home, spawn, deny(), c.now); o.Fail != c.want || rules(o.Decision) != "halt" || o.Deny() == nil {
			t.Errorf("%s, halted: %+v, want the halt rule alone", c.name, o)
		}
		if o := Check(c.home, Event{Tool: "Agent"}, deny(), c.now); rules(o.Decision) != "halt" {
			t.Errorf("%s, halted, no item: %+v, want the halt rule alone", c.name, o)
		}
		if o := Check(c.home, Event{Tool: "SendMessage", To: "a1"}, deny(), c.now); o.Deny() != nil {
			t.Errorf("%s, halted: a message to an agent nobody can place was refused: %+v", c.name, o)
		}
	}
	// The anchor: the same state, read in time, refuses.
	if o := Check(raw(`{"v":1,`+would+`}`), spawn, deny(), t0); o.Deny() == nil {
		t.Errorf("anchor: %+v", o)
	}
}

// The meter's own age is no reason to fail open, the state file's is.
func TestCheckHoldsOnAnOldReadingInAFreshState(t *testing.T) {
	st := calm()
	st.Meter.SampledAt, st.Meter.Windows[0].Utilization = t0.Add(-20*time.Minute), 96
	home := t.TempDir()
	if err := Write(StatePath(home), *st); err != nil {
		t.Fatal(err)
	}
	if o := Check(home, spawn, deny(), t0); o.Fail != "" || rules(o.Decision) != "five_hour" || o.Deny() == nil {
		t.Errorf("%+v, want five_hour to refuse", o)
	}
	if o := Check(home, spawn, deny(), t0.Add(MaxAge+time.Second)); o.Fail != FailStale || len(o.Findings) != 0 {
		t.Errorf("a stale state: %+v, want an allow", o)
	}
}

// A halt file that does not parse still halts, with no made-up date.
func TestCheckHoldsOnAMalformedHalt(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "halt"), []byte("?"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := Check(home, spawn, DefaultRules(), t0).Deny()
	if f == nil || !strings.Contains(f.Message, "Ultron has been halted, so no agent starts;") {
		t.Errorf("%+v", f)
	}
}

// An unknown addressee is allowed and counted; a known one is not counted.
func TestCheckCountsAnUnknownAddressee(t *testing.T) {
	path := halted(t)
	for to, want := range map[string]string{"Ada": FailUnknownAgent, "a0000000000000000": FailUnknownAgent, "a1": "", "gone": ""} {
		o := Check(path, Event{Tool: "SendMessage", To: to}, deny(), t0)
		if o.Fail != want || (o.Deny() != nil) != (to == "gone") {
			t.Errorf("%s: %+v, want fail %q", to, o, want)
		}
	}
}

// The state on disk would refuse: a panic or a late answer allows, but for
// a halt, which was read before.
func TestCheckFailsOpenOnPanicAndTimeoutButForAHalt(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	boom := func(string, time.Time) (*State, string) { panic("boom") }
	stuck := func(string, time.Time) (*State, string) { <-block; return nil, FailMissing }
	for _, c := range []struct {
		home, want string
	}{{hot(t), ""}, {halted(t), "halt"}} {
		o := check(boom, time.Second, c.home, spawn, deny(), t0)
		if o.Fail != FailPanic || rules(o.Decision) != c.want || (o.Deny() != nil) != (c.want != "") {
			t.Errorf("panic, want %q: %+v", c.want, o)
		}
		start := time.Now()
		o = check(stuck, 200*time.Millisecond, c.home, spawn, deny(), t0)
		if o.Fail != FailTimeout || rules(o.Decision) != c.want || (o.Deny() != nil) != (c.want != "") {
			t.Errorf("timeout, want %q: %+v", c.want, o)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("the check waited %s on a budget of 200 ms", d)
		}
	}
	if Budget > 250*time.Millisecond {
		t.Errorf("budget %s: the hook must not wait that long", Budget)
	}
}

// A load that fails after the budget is still at work when the caller has
// its answer: the race detector sees any rule both of them touch. The sleeps
// are not synced on purpose; a channel would order the two and hide it.
func TestALateFailingLoadSharesNoRules(t *testing.T) {
	home := halted(t)
	slow := func(string, time.Time) (*State, string) { time.Sleep(60 * time.Millisecond); return nil, FailMissing }
	if o := check(slow, 10*time.Millisecond, home, spawn, deny(), t0); o.Fail != FailTimeout || o.Deny() == nil {
		t.Errorf("%+v, want a timeout that still refuses", o)
	}
	time.Sleep(150 * time.Millisecond)
}

// Any process may hold the ledger's lock.
func TestCheckHoldsAHaltWithTheLedgerLocked(t *testing.T) {
	home := halted(t)
	l, err := openLedger(LedgerPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if o := Check(home, spawn, DefaultRules(), t0); o.Fail != FailTimeout || o.Deny() == nil {
		t.Errorf("%+v, want a timeout that still refuses", o)
	}
}

func TestCheckReadsNothingForAnotherTool(t *testing.T) {
	read := false
	o := check(func(string, time.Time) (*State, string) { read = true; return nil, FailMissing }, time.Second, "x", Event{Tool: "Bash"}, deny(), t0)
	if read || o.Fail != "" || o.Spawn {
		t.Errorf("read %v, %+v", read, o)
	}
}

// A meter rule that is on and has no usable reading allows, and the log
// says so in one line, however many rules lack one.
func TestCheckLogsNoMeter(t *testing.T) {
	five, week := Window{Minutes: FiveHours, Utilization: 99, ResetsAt: at(time.Hour)}, Window{Minutes: SevenDays, Utilization: 40, ResetsAt: at(72 * time.Hour)}
	reset := five
	reset.ResetsAt = at(-time.Second)
	meter := func(ws ...Window) *Meter { return &Meter{SampledAt: t0, Windows: ws} }
	noWeek := func(r *Rules) { r.Hold7d = 0 }
	for _, c := range []struct {
		name  string
		meter *Meter
		rules func(*Rules)
		ev    Event
		want  string
	}{
		{"no reading", nil, nil, spawn, FailNoMeter},
		{"no 5-hour window", meter(week), nil, spawn, FailNoMeter},
		{"no 7-day window", meter(Window{Minutes: FiveHours, Utilization: 40, ResetsAt: at(time.Hour)}), nil, spawn, FailNoMeter},
		{"a passed reset", meter(reset, week), nil, spawn, FailNoMeter},
		{"a reading from the future", &Meter{SampledAt: t0.Add(time.Hour), Windows: []Window{five, week}}, nil, spawn, FailNoMeter},
		{"in observe mode", nil, func(r *Rules) { r.Modes = nil }, spawn, FailNoMeter},
		{"a finished agent woken", nil, nil, Event{Tool: "SendMessage", To: "gone"}, FailNoMeter},
		{"a rule with no number needs none", meter(Window{Minutes: FiveHours, Utilization: 40}), noWeek, spawn, ""},
		{"nor does a rule that is off", nil, func(r *Rules) { r.Hold7d, r.Modes[RuleFiveHour] = 0, ModeOff }, spawn, ""},
		{"nor a message that starts nothing", nil, nil, Event{Tool: "SendMessage", To: "a1"}, ""},
		{"an unknown addressee is that alone", nil, nil, Event{Tool: "SendMessage", To: "Ada"}, FailUnknownAgent},
	} {
		st, r := calm(), deny()
		st.Meter = c.meter
		if c.rules != nil {
			c.rules(&r)
		}
		home := t.TempDir()
		if err := Write(StatePath(home), *st); err != nil {
			t.Fatal(err)
		}
		o := Check(home, c.ev, r, t0)
		if o.Fail != c.want || len(o.Findings) != 0 {
			t.Errorf("%s: %+v, want an allow with fail %q", c.name, o, c.want)
		}
		if err := Record(LogPath(home), t0, c.ev, o); err != nil {
			t.Fatal(err)
		}
		if log := ReadLog(LogPath(home), t0); len(log) != min(1, len(c.want)) || len(log) == 1 && log[0].Fail != c.want {
			t.Errorf("%s: log %+v, want one line for %q", c.name, log, c.want)
		}
	}
}

// A missing reading beside a rule that fired: both are in the log, on one line.
func TestCheckNoMeterKeepsTheOtherFindings(t *testing.T) {
	st := calm()
	st.Meter, st.Board.Agents = nil, append(st.Board.Agents, Agent{ID: "a3"})
	home := t.TempDir()
	if err := Write(StatePath(home), *st); err != nil {
		t.Fatal(err)
	}
	ev := Event{Tool: "Agent", Description: "x", Project: "demo-app"}
	o := Check(home, ev, deny(), t0)
	if o.Fail != FailNoMeter || rules(o.Decision) != "agents,item" || o.Deny() == nil {
		t.Fatalf("%+v, want agents and item to refuse", o)
	}
	if err := Record(LogPath(home), t0, ev, o); err != nil {
		t.Fatal(err)
	}
	want := []Entry{{TS: t0, Tool: "Agent", Rule: RuleAgents, Mode: ModeDeny, Fail: FailNoMeter}, {TS: t0, Tool: "Agent", Rule: RuleItem, Mode: ModeDeny}}
	if got := ReadLog(LogPath(home), t0); !slices.Equal(got, want) {
		t.Errorf("log %+v, want %+v", got, want)
	}
}

// bufio.Scanner's default stops at a line of 64 KiB and drops the rest.
func TestReadLogReadsPastALongLine(t *testing.T) {
	path := LogPath(t.TempDir())
	long := strings.Repeat("x", 80<<10)
	for i, item := range []string{"ULT-1", long, "ULT-2"} {
		line, _ := json.Marshal(Entry{TS: t0.Add(time.Duration(i) * time.Second), Tool: "Agent", Rule: RuleItem, Item: item})
		if i == 0 {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			line = append(line, "\n"+long...) // no JSON, and as long
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
	got := ReadLog(path, t0)
	if len(got) != 3 || got[0].Item != "ULT-1" || got[1].Item != long || got[2].Item != "ULT-2" {
		t.Fatalf("%d entries, want 3 with the long one whole", len(got))
	}
}

func TestRecordAndReadLog(t *testing.T) {
	path := LogPath(t.TempDir())
	ev := Event{Tool: "Agent", Description: "secret plan | ULT-1 fix1"}
	if err := Record(path, t0, ev, Outcome{Decision: Decision{Spawn: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("an allow with nothing to say wrote a log")
	}
	two := Outcome{Decision: Decision{Spawn: true, Findings: []Finding{
		{Rule: RuleHalt, Mode: ModeDeny, Message: "m1"}, {Rule: RuleAgents, Mode: ModeObserve, Message: "m2"}}}}
	if err := Record(path, t0, ev, two); err != nil {
		t.Fatal(err)
	}
	if err := Record(path, t0.Add(time.Hour), Event{Tool: "SendMessage", To: "a1"}, Outcome{Fail: FailStale}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode: %v %v", fi, err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "m1") {
		t.Errorf("the log holds text: %s", b)
	}
	got := ReadLog(path, t0)
	want := []Entry{
		{TS: t0, Tool: "Agent", Rule: RuleHalt, Mode: ModeDeny, Item: "ULT-1"},
		{TS: t0, Tool: "Agent", Rule: RuleAgents, Mode: ModeObserve, Item: "ULT-1"},
		{TS: t0.Add(time.Hour), Tool: "SendMessage", Fail: FailStale},
	}
	if len(got) != len(want) {
		t.Fatalf("log %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := ReadLog(path, t0.Add(time.Minute)); len(got) != 1 || got[0].Fail != FailStale {
		t.Errorf("since: %+v", got)
	}

	// Past the cap the log moves aside once; both are still read.
	if err := os.WriteFile(path, append(b, make([]byte, maxLogBytes)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Record(path, t0.Add(2*time.Hour), ev, Outcome{Fail: FailMissing}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() > 1024 {
		t.Errorf("the log was not rotated: %v %v", fi, err)
	}
	if got := ReadLog(path, t0); len(got) != 4 || got[3].Fail != FailMissing {
		t.Errorf("after rotation: %+v", got)
	}
}
