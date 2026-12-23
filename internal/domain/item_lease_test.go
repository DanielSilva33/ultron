package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A lease that ran out: back to the queue with an attempt spent, none on a
// pause, blocked at the last one, and never before its time.
func TestItemLease(t *testing.T) {
	its, err := ReplayItems(itemJourney()[:6])
	if err != nil {
		t.Fatal(err)
	}
	run := its["ULT-C1"]
	ev := func(op ItemOp, after time.Duration, d ItemData) ItemEvent {
		return ItemEvent{Seq: 7, ItemID: run.ID, Op: op, By: PrincipalBrain, Channel: "code", At: run.UpdatedAt.Add(after), Data: d}
	}
	lease := int64(DefaultItemLease / time.Second)
	facts := ItemFacts{DepsDone: true}
	for _, c := range []struct {
		name     string
		attempts int
		pause    string
		facts    ItemFacts
		state    ItemState
		want     int
	}{
		{"first", 0, "", facts, ItemReady, 1},
		{"last", 2, "", facts, ItemBlocked, 3},
		{"quota", 2, PauseQuota, facts, ItemReady, 2},
		{"waiting", 0, PauseWaiting, facts, ItemReady, 0},
		{"open dep", 0, "", ItemFacts{}, ItemBacklog, 1},
	} {
		it := run
		it.Attempts = c.attempts
		got, err := it.Apply(ev(OpExpire, DefaultItemLease, ItemData{LeaseS: lease, Pause: c.pause}), c.facts)
		if err != nil || got.State != c.state || got.Attempts != c.want || got.ClaimGen != run.ClaimGen+1 {
			t.Errorf("%s: %s, %d attempts, gen %d, %v; want %s, %d", c.name, got.State, got.Attempts, got.ClaimGen, err, c.state, c.want)
		}
		if c.state != ItemBlocked {
			continue
		}
		if got.BlockKind != BlockCapability || got.BlockFrom != ItemRunning || !strings.Contains(got.BlockReason, "3 of 3 attempts") {
			t.Errorf("%s: block %+v", c.name, got)
		}
		if _, err := got.Apply(ev(OpUnblock, time.Hour, ItemData{}), facts); !errors.Is(err, ErrItemConflict) {
			t.Errorf("code lifts it: %v", err)
		}
		up := ev(OpUnblock, time.Hour, ItemData{})
		up.By = PrincipalOperator
		if got, err = got.Apply(up, facts); err != nil || got.State != ItemReady || got.Attempts != 0 {
			t.Errorf("the operator lifts it: %s, %d attempts, %v", got.State, got.Attempts, err)
		}
	}
	for _, op := range []ItemOp{OpRenew, OpExpire} {
		if _, err := run.Apply(ev(op, DefaultItemLease-time.Microsecond, ItemData{LeaseS: lease}), facts); !errors.Is(err, ErrItemConflict) || !strings.Contains(err.Error(), "has not run out") {
			t.Errorf("%s before its time: %v", op, err)
		}
		for _, s := range []int64{0, 59, -1, 1 << 62} {
			if _, err := run.Apply(ev(op, 30*24*time.Hour, ItemData{LeaseS: s}), facts); !errors.Is(err, ErrItemInvalid) {
				t.Errorf("%s with lease_s %d: %v", op, s, err)
			}
		}
	}
	if _, err := run.Apply(ev(OpExpire, time.Hour, ItemData{LeaseS: lease, Pause: "coffee"}), facts); !errors.Is(err, ErrItemInvalid) {
		t.Errorf("a pause nobody knows: %v", err)
	}
	// A renew moves the clock and keeps the claim.
	got, err := run.Apply(ev(OpRenew, time.Hour, ItemData{LeaseS: lease}), facts)
	if err != nil || got.State != ItemRunning || got.ClaimGen != run.ClaimGen || !got.UpdatedAt.Equal(run.UpdatedAt.Add(time.Hour)) {
		t.Errorf("renew: %+v, %v", got, err)
	}
}

// A live run renews whatever the meters say; a hold, a limit hit and a
// session that waits cost no attempt; everything else does.
func TestLapseVerdict(t *testing.T) {
	for _, c := range []struct {
		l     Lapse
		op    ItemOp
		pause string
	}{{Lapse{Lane: true}, OpExpire, PauseWaiting}, {Lapse{Lane: true, Held: true}, OpExpire, PauseQuota}, {Lapse{Lane: true, Live: true}, OpRenew, ""}} {
		if op, pause := c.l.Verdict(); op != c.op || pause != c.pause {
			t.Errorf("%+v: %s %q, want %s %q", c.l, op, pause, c.op, c.pause)
		}
	}
	for _, live := range []bool{false, true} {
		for _, held := range []bool{false, true} {
			for _, last := range []RunStatus{"", RunRunning, RunIdle, RunDone, RunLimitHit, RunFailed, RunKilled} {
				wantOp, wantPause := OpExpire, ""
				switch {
				case live:
					wantOp = OpRenew
				case held || last == RunLimitHit:
					wantPause = PauseQuota
				case last == RunIdle:
					wantPause = PauseWaiting
				}
				if op, pause := (Lapse{Live: live, Held: held, LastRun: last}).Verdict(); op != wantOp || pause != wantPause {
					t.Errorf("live %v, held %v, last %q: %s %q, want %s %q", live, held, last, op, pause, wantOp, wantPause)
				}
			}
		}
	}
}
