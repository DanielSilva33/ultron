package governor

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// calmHome holds no spawn but by the agents rule: two agents live, limit n.
func calmHome(t *testing.T, limit int) (string, Rules) {
	t.Helper()
	home, r := t.TempDir(), deny()
	r.MaxAgents = limit
	if err := Write(StatePath(home), *calm()); err != nil {
		t.Fatal(err)
	}
	return home, r
}

// Several Agent calls in one turn see the same state. Each counts the ones
// let through before it, whatever order they run in.
func TestABurstCountsItself(t *testing.T) {
	for range 20 { // a missing lock loses the race only sometimes
		burst(t)
	}
}

func burst(t *testing.T) {
	t.Helper()
	home, r := calmHome(t, 5)
	var wg sync.WaitGroup
	got := make([]Outcome, 8)
	for i := range got {
		wg.Go(func() { got[i] = check(Load, 10*time.Second, home, spawn, r, t0) })
	}
	wg.Wait()
	allowed, msg := 0, ""
	for _, o := range got {
		if o.Fail != "" {
			t.Fatalf("%+v", o)
		}
		if f := o.Deny(); f == nil {
			allowed++
		} else {
			msg = f.Message
		}
	}
	if allowed != 3 {
		t.Errorf("%d of 8 let through with 2 live and a limit of 5, want 3", allowed)
	}
	if want := "Ultron governor (rule agents): 2 agents are live across all projects and hosts and 3 are starting, and the limit is 5, so no agent starts; wait for one to finish (it may be another session's), then try again."; msg != want {
		t.Errorf("message %q\nwant    %q", msg, want)
	}
	if n := len(RecentSpawns(home, t0)); n != 3 {
		t.Errorf("%d spawns in the ledger, want the 3 let through", n)
	}
	// A place that never became a run is free again after the grace.
	if o := Check(home, spawn, r, t0.Add(Grace+time.Second)); o.Deny() != nil {
		t.Errorf("after the grace: %+v", o)
	}
}

// The second message to an agent just woken is no second spawn.
func TestAWokenAgentCountsOnce(t *testing.T) {
	home, r := calmHome(t, 3)
	wake := Event{Tool: "SendMessage", To: "gone"}
	if o := Check(home, wake, r, t0); !o.Spawn || o.Deny() != nil {
		t.Fatalf("wake: %+v", o)
	}
	if o := Check(home, wake, r, t0.Add(time.Second)); o.Spawn || o.Fail != "" {
		t.Errorf("second message: %+v", o)
	}
	if o := Check(home, spawn, r, t0.Add(time.Second)); o.Deny() == nil {
		t.Errorf("a spawn beside the woken agent: %+v", o)
	}
}

func TestStartingPairsSpawnsWithRuns(t *testing.T) {
	run := func(id string, s int, end *time.Time) Agent {
		return Agent{ID: id, StartedAt: t0.Add(time.Duration(s) * time.Second), EndedAt: end}
	}
	sp := func(s int, to string) Started { return Started{TS: t0.Add(time.Duration(s) * time.Second), To: to} }
	for _, c := range []struct {
		name   string
		live   []Agent
		done   []Agent
		recent []Started
		want   int
	}{
		{"nothing listed yet", nil, nil, []Started{sp(0, ""), sp(0, "")}, 2},
		{"an older run is another one", []Agent{run("a1", -5, nil)}, nil, []Started{sp(0, "")}, 1},
		{"both listed, newest first", []Agent{run("a2", 4, nil), run("a1", 1, nil)}, nil, []Started{sp(0, ""), sp(3, "")}, 0},
		{"one run stands for one spawn", []Agent{run("a1", 1, nil)}, nil, []Started{sp(0, ""), sp(0, "")}, 1},
		{"listed and already ended", nil, []Agent{run("a1", 1, at(2*time.Second))}, []Started{sp(0, "")}, 0},
		{"woken, still listed as ended before", nil, []Agent{run("a1", -60, at(-time.Second))}, []Started{sp(0, "a1")}, 1},
		{"woken and live", []Agent{run("a1", -60, nil)}, nil, []Started{sp(0, "a1")}, 0},
	} {
		if n := (&Board{Agents: c.live, Done: c.done}).Starting(c.recent, t0); n != c.want {
			t.Errorf("%s: %d, want %d", c.name, n, c.want)
		}
	}
}

// The edge agent trims the ledger; an entry that still counts stays.
func TestTrimLedger(t *testing.T) {
	home, r := calmHome(t, 9)
	for _, at := range []time.Duration{0, Grace} {
		Check(home, spawn, r, t0.Add(at))
	}
	if err := trimLedger(LedgerPath(home), t0.Add(Grace+time.Second)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(LedgerPath(home))
	if err != nil || string(b) != `{"ts":"2026-12-22T12:00:30Z"}`+"\n" {
		t.Errorf("%q %v", b, err)
	}
}

// A ledger that cannot be opened is counted, and the state still decides.
func TestCheckWithoutALedger(t *testing.T) {
	home := hot(t)
	if err := os.Mkdir(LedgerPath(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if o := Check(home, spawn, deny(), t0); o.Fail != FailLedger || o.Deny() == nil {
		t.Errorf("%+v", o)
	}
}

// Woken, then halted: "save your state and stop" reaches the agent although
// the brain still shows its old end.
func TestAMessageToAWokenAgentPassesAHalt(t *testing.T) {
	home := t.TempDir()
	wake := Event{Tool: "SendMessage", To: "gone"}
	pass := func(now time.Time) Outcome {
		st := calm()
		st.WrittenAt = now
		if err := Write(StatePath(home), *st); err != nil {
			t.Fatal(err)
		}
		if err := trimLedger(LedgerPath(home), now); err != nil {
			t.Fatal(err)
		}
		return Check(home, wake, deny(), now)
	}
	if o := pass(t0); !o.Spawn || o.Deny() != nil {
		t.Fatalf("the wake: %+v", o)
	}
	if err := os.WriteFile(filepath.Join(home, "halt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if o := pass(t0.Add(10 * time.Minute)); o.Spawn || o.Deny() != nil {
		t.Errorf("halted ten minutes into its work: %+v", o)
	}
	if o := pass(t0.Add(WokenFor + time.Second)); o.Deny() == nil {
		t.Errorf("anchor: past WokenFor the old end counts again: %+v", o)
	}
}
