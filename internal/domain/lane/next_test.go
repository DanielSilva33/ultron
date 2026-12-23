package lane

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)

// base is a snapshot in which a session may start: fresh meters under the
// lines, room under the cap.
func base(items ...Item) Snapshot {
	return Snapshot{Now: t0, Cap: 4, Agents: 1, Hold5h: 90, Hold7d: 55, Fresh: 15 * time.Minute,
		Meter: Meter{FiveHour: 40, SevenDay: 30, At: t0.Add(-time.Minute), Resets: t0.Add(2 * time.Hour)}, Items: items}
}

func item(state string, last Exit) Item {
	return Item{ID: "PERCEPTR-4", State: state, Ok: t0.Add(time.Hour), Mine: state != StateReady, Approved: state == StateLanding, Last: last, LastWhy: "why"}
}

// TestNextPerStateAndExit is the truth table of one item: every state with
// every last exit, and the floor says no pair is missing.
func TestNextPerStateAndExit(t *testing.T) {
	type key struct {
		state string
		exit  Exit
	}
	want := map[key]Kind{}
	for _, e := range append([]Exit{""}, Exits...) {
		want[key{StateReady, e}] = Start
		want[key{StateRunning, e}] = Start
		want[key{StateReview, e}] = Start // red at the head: a new round
		want[key{StateLanding, e}] = Land
	}
	for _, state := range []string{StateReady, StateRunning, StateReview, StateLanding} {
		want[key{state, ExitBlocked}] = Block
	}
	seen := 0
	for k, kind := range want {
		got := Next(base(item(k.state, k.exit)))
		if got.Kind != kind || got.Item != "PERCEPTR-4" {
			t.Errorf("%s after %q: got %s %q, want %s", k.state, k.exit, got.Kind, got.Why, kind)
		}
		if kind == Start && (got.Role != RoleWriter || got.Round != 1) {
			t.Errorf("%s after %q: role %q round %d, want the writer's round 1", k.state, k.exit, got.Role, got.Round)
		}
		if kind == Block && (got.BlockKind != BlockNeedsInput || got.Why != WriterAsks+"why") {
			t.Errorf("%s after %q: block %q %q, want the question as needs_input", k.state, k.exit, got.BlockKind, got.Why)
		}
		seen++
	}
	if floor := 4 * (len(Exits) + 1); seen < floor {
		t.Fatalf("%d (state, exit) pairs checked, the floor is %d", seen, floor)
	}
}

func TestNextRules(t *testing.T) {
	with := func(s Snapshot, f func(*Snapshot)) Snapshot { f(&s); return s }
	it := func(state string, f func(*Item)) Item { i := item(state, ""); f(&i); return i }
	ready := base(item(StateReady, ""))
	for _, c := range []struct {
		name string
		s    Snapshot
		kind Kind
		why  string // a part of Why
		chk  func(Action) bool
	}{
		{"open start is swept first", with(ready, func(s *Snapshot) { s.Open = true }), Recover, "no exit", nil},
		{"stop file", with(ready, func(s *Snapshot) { s.Stopped = "by hand" }), Hold, "stopped: by hand", nil},
		{"halt", with(ready, func(s *Snapshot) { s.Halt = true }), Hold, "halted", nil},
		{"three interruptions stop the lane", with(ready, func(s *Snapshot) { s.Interrupted = 3 }), Stop, "interrupted", nil},
		{"and say what to type", with(ready, func(s *Snapshot) { s.Project, s.Interrupted, s.CutWhy = "demo-app", 3, "the executor died" }), Stop,
			"three sessions were interrupted within an hour: ultron lane resume demo-app to go on. The last one: the executor died", nil},
		{"three in a row, however far apart", with(ready, func(s *Snapshot) { s.Project, s.Cut, s.CutWhy = "demo-app", 3, "the executor died" }), Stop,
			"three sessions in a row were interrupted: ultron lane resume demo-app to go on. The last one: the executor died", nil},
		{"two in a row", with(ready, func(s *Snapshot) { s.Cut = 2 }), Start, "", nil},
		{"two interruptions do not", with(ready, func(s *Snapshot) { s.Interrupted = 2 }), Start, "", nil},
		{"two dead crashes stop the lane", with(ready, func(s *Snapshot) { s.Project, s.DeadCrashes = "demo-app", 2 }), Stop, "first event, or were refused at it: ultron lane resume demo-app once", nil},
		{"no ok", base(it(StateReady, func(i *Item) { i.Ok = time.Time{} })), Hold, "no ok of his", nil},
		{"ok ended this second", base(it(StateReady, func(i *Item) { i.Ok = t0 })), Hold, "no ok of his", nil},
		{"held back by code", base(it(StateReady, func(i *Item) { i.Wait = "needs the research role" })), Hold, "research role", nil},
		{"another holder's item", base(it(StateRunning, func(i *Item) { i.Mine = false })), Idle, "", nil},
		{"cap reached", with(ready, func(s *Snapshot) { s.Agents = 4 }), Hold, "the cap is 4", nil},
		{"5h ten under the line", with(ready, func(s *Snapshot) { s.Meter.FiveHour = 80 }), Hold, "5h at 80%",
			func(a Action) bool { return a.Until.Equal(t0.Add(2 * time.Hour)) }},
		{"5h just under", with(ready, func(s *Snapshot) { s.Meter.FiveHour = 79.9 }), Start, "", nil},
		{"7d at the line", with(ready, func(s *Snapshot) { s.Meter.SevenDay = 55 }), Hold, "7d at 55%", nil},
		{"stale reading, first start", with(ready, func(s *Snapshot) { s.Meter.At = t0.Add(-16 * time.Minute) }), Start, "", nil},
		{"stale reading over the 5h line", with(ready, func(s *Snapshot) { s.Meter.At = t0.Add(-16 * time.Minute); s.Meter.FiveHour = 96 }), Hold, "5h at 96%",
			func(a Action) bool { return a.Until.Equal(t0.Add(2 * time.Hour)) }},
		{"until its window resets", with(ready, func(s *Snapshot) {
			s.Meter.At, s.Meter.FiveHour, s.Meter.Resets = t0.Add(-3*time.Hour), 96, t0
		}), Start, "", nil},
		{"stale reading over the 7d line", with(ready, func(s *Snapshot) {
			s.Meter.At, s.Meter.SevenDay, s.Meter.Resets7d = t0.Add(-20*time.Hour), 56, t0.Add(50*time.Hour)
		}), Hold, "7d at 56%", func(a Action) bool { return a.Until.Equal(t0.Add(50 * time.Hour)) }},
		{"stale over a line, reset unknown", with(ready, func(s *Snapshot) {
			s.Meter.At, s.Meter.SevenDay = t0.Add(-16*time.Minute), 56
		}), Start, "", nil},
		{"stale reading, second start", with(ready, func(s *Snapshot) {
			s.Meter.At = t0.Add(-16 * time.Minute)
			s.BlindStarts, s.LastStart = 1, t0.Add(-59*time.Minute)
		}), Hold, "no meter reading younger than 15m0s, and the last start gave none: the next one is at 16:01Z",
			func(a Action) bool { return a.Until.Equal(t0.Add(time.Minute)) }},
		{"an hour later", with(ready, func(s *Snapshot) {
			s.Meter.At = t0.Add(-16 * time.Minute)
			s.BlindStarts, s.LastStart = 1, t0.Add(-time.Hour)
		}), Start, "", nil},
		{"the third", with(ready, func(s *Snapshot) {
			s.Meter.At = t0.Add(-9 * time.Hour)
			s.BlindStarts, s.LastStart = 2, t0.Add(-time.Hour)
		}), Start, "", nil},
		{"and no fourth", with(ready, func(s *Snapshot) {
			s.Project = "demo-app"
			s.Meter.At = t0.Add(-9 * time.Hour)
			s.BlindStarts, s.LastStart = 3, t0.Add(-99*time.Hour)
		}), Hold,
			"3 starts in a row gave no meter reading: ultron lane stop demo-app && ultron lane resume demo-app", nil},
		{"a reading ends that", with(ready, func(s *Snapshot) { s.BlindStarts = 3 }), Start, "", nil},
		{"never read, second start", with(ready, func(s *Snapshot) { s.Meter = Meter{}; s.BlindStarts, s.LastStart = 1, t0 }), Hold, "no meter reading", nil},
		{"round counts attempts", base(it(StateRunning, func(i *Item) { i.Attempts = 2; i.Last = ExitGateRed })), Start, "",
			func(a Action) bool { return a.Round == 3 }},
		{"breaker at three", base(it(StateRunning, func(i *Item) { i.Attempts = 3; i.Last = ExitTimeout })), Block, "3 attempts, the last ended timeout",
			func(a Action) bool { return a.BlockKind == BlockCapability }},
		{"breaker at the item's own limit", base(it(StateRunning, func(i *Item) { i.Attempts = 1; i.MaxAttempts = 1 })), Block, "1 attempts", nil},
		{"budget spent", base(it(StateRunning, func(i *Item) { i.Tokens, i.Budget = 11, 10 })), Block, "the budget is 10",
			func(a Action) bool { return a.BlockKind == BlockCapability }},
		{"four heads main moved away from", base(it(StateReview, func(i *Item) { i.Conflicts, i.Last = 4, ExitConflict })), Start, "",
			func(a Action) bool { return a.Round == 1 }},
		{"five", base(it(StateReview, func(i *Item) {
			i.Conflicts, i.ConflictWhy, i.Last = 5, "conflicts with main in [\"a.txt\"]", ExitConflict
		})), Block,
			"main moved under it 5 times and its head no longer went with it. That cost no attempt, but each time a session. ultron item unblock PERCEPTR-4 --answer TEXT to go on, best when nothing else lands beside it. The last one: conflicts with main in [\"a.txt\"]",
			func(a Action) bool { return a.BlockKind == BlockNeedsInput }},
		{"five, and the head they led to is green", base(it(StateReview, func(i *Item) { i.Conflicts, i.Green = 5, true })), Review, "", nil},
		{"his words ended four rounds", base(it(StateReview, func(i *Item) { i.Ended, i.Green = 4, true })), Review, "", nil},
		{"five", base(it(StateReview, func(i *Item) { i.Ended, i.EndedWhy, i.Green = 5, "the text of it changed", true })), Block,
			"5 times something said of it ended a hand-in, an approval or a landing. That cost no attempt, but mostly a session. ultron item unblock PERCEPTR-4 --answer TEXT to go on, best when no word of yours is still to come. The last one: the text of it changed",
			func(a Action) bool { return a.BlockKind == BlockNeedsInput }},
		{"five, before a writer", base(it(StateReview, func(i *Item) { i.Ended, i.Verdict = 5, VerdictChanges })), Block, "5 times something said of it", nil},
		{"five, and he approved it himself", base(it(StateLanding, func(i *Item) { i.Ended, i.Approved = 5, true })), Land, "", nil},
		{"budget met exactly", base(it(StateRunning, func(i *Item) { i.Tokens, i.Budget = 10, 10 })), Start, "", nil},
		{"19 minutes of the claim left", base(it(StateRunning, func(i *Item) { i.Lease = t0.Add(19 * time.Minute) })), Hold, "its claim ends at 16:19Z",
			func(a Action) bool { return a.Until.Equal(t0.Add(24 * time.Minute)) }},
		{"20 minutes left", base(it(StateRunning, func(i *Item) { i.Lease = t0.Add(20 * time.Minute) })), Start, "", nil},
		{"the claim ended, nobody took it back yet", base(it(StateRunning, func(i *Item) { i.Lease = t0.Add(-4 * time.Minute) })), Hold, "its claim ends", nil},
		{"nor will they", base(it(StateRunning, func(i *Item) { i.Lease = t0.Add(-5 * time.Minute) })), Start, "", nil},
		{"the brain ends every claim: it will", base(it(StateRunning, func(i *Item) { i.Lease, i.Ends = t0.Add(-9*time.Hour), true })), Hold, "its claim ended at 07:00Z",
			func(a Action) bool { return a.Until.IsZero() }},
		{"or keep it", base(it(StateRunning, func(i *Item) { i.Lease, i.Ends = t0.Add(20*time.Minute), true })), Start, "", nil},
		{"a question needs no claim to last", base(it(StateRunning, func(i *Item) { i.Lease = t0.Add(time.Minute); i.Last = ExitBlocked; i.LastWhy = "hold @a: yes?" })), Block, "the writer asks: hold @a: yes?", nil},
		{"a head waits for its gate", base(it(StateRunning, func(i *Item) { i.Pending = true; i.Last = ExitDone })), Gate, "", nil},
		{"a new head in review", base(it(StateReview, func(i *Item) { i.Pending = true; i.Verdict = VerdictChanges })), Gate, "", nil},
		{"green, no verdict", base(it(StateReview, func(i *Item) { i.Green = true })), Review, "",
			func(a Action) bool { return a.Role == RoleReviewer }},
		{"changes at the head", base(it(StateReview, func(i *Item) { i.Green = true; i.Verdict = VerdictChanges; i.Attempts = 1 })), Start, "",
			func(a Action) bool { return a.Round == 2 }},
		{"approved in review", base(it(StateReview, func(i *Item) { i.Green = true; i.Verdict = VerdictApprove })), Land, "", nil},
		{"a gate needs no admission", with(base(it(StateRunning, func(i *Item) { i.Pending = true })), func(s *Snapshot) { s.Agents = 9 }), Gate, "", nil},
		{"landing goes before a start", base(item(StateReady, ""), it(StateLanding, func(i *Item) { i.ID = "PERCEPTR-5" })), Land, "",
			func(a Action) bool { return a.Item == "PERCEPTR-5" }},
		{"an item with no ok does not stop the next", base(it(StateReady, func(i *Item) { i.Ok = time.Time{} }), it(StateReady, func(i *Item) { i.ID = "PERCEPTR-5" })), Start, "",
			func(a Action) bool { return a.Item == "PERCEPTR-5" }},
		{"a head outlives its claim", base(it(StateReady, func(i *Item) { i.Pending = true })), Gate, "", nil},
		{"five gates that did not run", base(it(StateRunning, func(i *Item) { i.Pending = true; i.NotRuns = 5 })), Gate, "", nil},
		{"six on one commit", base(it(StateRunning, func(i *Item) { i.Pending = true; i.NotRuns = 6; i.NotRunWhy = "no node" })), Block, "did not run 6 times on one commit: no node",
			func(a Action) bool { return a.BlockKind == BlockNeedsInput }},
		{"six on one merge", base(it(StateLanding, func(i *Item) { i.NotRuns = 6 })), Block, "did not run 6 times", nil},
		{"five starts that failed", base(it(StateReady, func(i *Item) { i.NotStarts = 5 })), Start, "", nil},
		{"six", base(it(StateReady, func(i *Item) { i.NotStarts, i.NotStartWhy = 6, "npm: no such version" })), Block,
			"6 starts in a row failed before their session. Fix the cause, then ultron item unblock PERCEPTR-4 --answer TEXT. The last one: npm: no such version",
			func(a Action) bool { return a.BlockKind == BlockNeedsInput }},
		{"six of a reviewer's", base(it(StateReview, func(i *Item) { i.Green = true; i.NotStarts = 6 })), Block, "6 starts in a row failed", nil},
		{"a gate is no start", base(it(StateRunning, func(i *Item) { i.Pending = true; i.NotStarts = 6 })), Gate, "", nil},
		{"judged fit, not on the board yet", base(it(StateReview, func(i *Item) { i.Green = true; i.Judged = VerdictApprove })), Land, "", nil},
		{"judged unfit, not on the board yet", base(it(StateReview, func(i *Item) { i.Green = true; i.Judged = VerdictChanges })), Report, "", nil},
		{"sent back after it was judged fit", base(it(StateReview, func(i *Item) { i.Green = true; i.Judged = VerdictApprove; i.Verdict = VerdictChanges })), Start, "", nil},
		{"landing lost its approval", base(it(StateLanding, func(i *Item) { i.Approved = false; i.Verdict = VerdictChanges; i.Green = true })), Start, "", nil},
		{"landing, a new green head", base(it(StateLanding, func(i *Item) { i.Approved = false; i.Green = true })), Review, "", nil},
		{"two reviewers failed", base(it(StateReview, func(i *Item) { i.Green = true; i.ReviewFails = 2 })), Review, "", nil},
		{"three reviewers failed", base(it(StateReview, func(i *Item) { i.Green = true; i.ReviewFails = 3 })), Block, "3 reviewer sessions ended with no verdict",
			func(a Action) bool { return a.BlockKind == BlockCapability }},
		{"the plan refused one just now", with(ready, func(s *Snapshot) { s.Limited = t0.Add(-14 * time.Minute) }), Hold, "the plan's limit ended a session",
			func(a Action) bool { return a.Until.Equal(t0.Add(time.Minute)) }},
		{"no login", with(ready, func(s *Snapshot) { s.Project, s.NoLogin = "demo-app", "401 invalid token" }), Stop, "ultron lane resume demo-app): 401 invalid token", nil},
		{"the API failed one just now", with(ready, func(s *Snapshot) { s.Unavailable = t0.Add(-4 * time.Minute) }), Hold, "the API failed a session",
			func(a Action) bool { return a.Until.Equal(t0.Add(time.Minute)) }},
		{"and five minutes ago", with(ready, func(s *Snapshot) { s.Unavailable = t0.Add(-5 * time.Minute) }), Start, "", nil},
		{"the second in a row waits longer", with(ready, func(s *Snapshot) { s.Unavailable, s.Outages = t0.Add(-9*time.Minute), 2 }), Hold, "the API failed 2 sessions in a row: the next one is at 16:01Z",
			func(a Action) bool { return a.Until.Equal(t0.Add(time.Minute)) }},
		{"no longer than an hour", with(ready, func(s *Snapshot) { s.Unavailable, s.Outages = t0.Add(-59*time.Minute), 900 }), Hold, "900 sessions in a row",
			func(a Action) bool { return a.Until.Equal(t0.Add(time.Minute)) }},
		{"and tries again", with(ready, func(s *Snapshot) { s.Unavailable, s.Outages = t0.Add(-time.Hour), 900 }), Start, "", nil},
		{"two refusals no usage explains", with(ready, func(s *Snapshot) { s.Project, s.BlindLimits = "demo-app", 2 }), Stop, "does not say why: ultron lane resume demo-app when", nil},
		{"one", with(ready, func(s *Snapshot) { s.BlindLimits = 1 }), Start, "", nil},
		{"three sessions cut in their work", with(ready, func(s *Snapshot) { s.Project, s.PaidFails = "demo-app", 3 }), Stop, "three sessions in a row in the middle of their work: ultron lane resume demo-app to", nil},
		{"two of them", with(ready, func(s *Snapshot) { s.PaidFails = 2 }), Start, "", nil},
		{"and a while ago", with(ready, func(s *Snapshot) { s.Limited = t0.Add(-15 * time.Minute) }), Start, "", nil},
		{"a held review does not stop the next item", base(it(StateReview, func(i *Item) { i.Green = true; i.Wait = "main is busy" }), it(StateReady, func(i *Item) { i.ID = "PERCEPTR-5" })), Start, "",
			func(a Action) bool { return a.Item == "PERCEPTR-5" }},
		{"nothing to do", base(), Idle, "", nil},
	} {
		got := Next(c.s)
		if (got.Kind == Stop) != slices.Contains(Stops, got.Stops) {
			t.Errorf("%s: %s with the code %q", c.name, got.Kind, got.Stops)
		}
		if got.Kind != c.kind || !strings.Contains(got.Why, c.why) || c.chk != nil && !c.chk(got) {
			t.Errorf("%s: got %+v, want %s with %q", c.name, got, c.kind, c.why)
		}
	}
}

// TestLimitExitCostsNoAttempt pins which exits the breaker counts.
func TestLimitExitCostsNoAttempt(t *testing.T) {
	counted := map[Exit]bool{ExitGateRed: true, ExitChanges: true, ExitTimeout: true, ExitCrash: true}
	for _, e := range Exits {
		if e.Counts() != counted[e] {
			t.Errorf("%s: Counts() = %v, want %v", e, e.Counts(), counted[e])
		}
	}
}

// TestNextNeverStartsUnadmitted walks every mix of the global switches over
// every item shape: a session never starts past a switch, and each switch is
// reached.
func TestNextNeverStartsUnadmitted(t *testing.T) {
	sessions, refused := 0, 0
	for mask := 0; mask < 1<<6; mask++ {
		for _, state := range []string{StateReady, StateRunning, StateReview} {
			i := item(state, "")
			i.Green = state == StateReview
			s := base(i)
			s.Halt, s.Open = mask&1 != 0, mask&2 != 0
			if mask&4 != 0 {
				s.Stopped = "x"
			}
			if mask&8 != 0 {
				s.Agents = s.Cap
			}
			if mask&16 != 0 {
				s.Meter.FiveHour = 95
			}
			if mask&32 != 0 {
				s.Items[0].Ok = t0.Add(-time.Second)
			}
			got := Next(s)
			if got.Kind == Start || got.Kind == Review {
				if sessions++; mask != 0 {
					t.Errorf("%s with switches %06b: a session starts", state, mask)
				}
			} else if mask != 0 {
				refused++
			}
		}
	}
	if sessions != 3 || refused != 3*63 {
		t.Fatalf("%d sessions and %d refusals, want 3 and %d", sessions, refused, 3*63)
	}
}
