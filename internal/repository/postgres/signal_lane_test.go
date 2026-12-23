package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// TestASignalThatPassedClosesItsItem: a loop that is down is one item however
// often it is told, it is gone when the loop runs, and the next outage is a
// new one, after a drop of his too. One somebody works on is left alone.
func TestASignalThatPassedClosesItsItem(t *testing.T) {
	ctx := context.Background()
	svc, items, app := signalDB(t)
	down := func(reason string) domain.SignalObs {
		return domain.SignalObs{Project: "demo-app", Kind: domain.SignalLane, Fingerprint: "other-app", Reason: reason}
	}
	over := domain.SignalObs{Project: "demo-app", Kind: domain.SignalLane, Fingerprint: "other-app", Over: true}
	state := func(id, want string) {
		t.Helper()
		if n := itemCount(t, app, "id = '"+id+"' AND state = '"+want+"'"); n != 1 {
			t.Fatalf("%s is not %s", id, want)
		}
	}
	res, err := svc.Report(ctx, domain.ClassAgent, over)
	signalDo(t, res, err, false, "")
	if n := itemCount(t, app, "source_kind = 'signal'"); n != 0 {
		t.Fatal("what never was is over, and an item is filed")
	}

	res, err = svc.Report(ctx, domain.ClassAgent, down(domain.LaneNotRunning))
	first := signalDo(t, res, err, true, "").ItemID
	if n := itemCount(t, app, "id = '"+first+"' AND goal LIKE '%ultron lane service start other-app%' AND title LIKE 'the loop of other-app is down: %'"); n != 1 {
		t.Error("the item has no reason or no command")
	}
	res, err = svc.Report(ctx, domain.ClassAgent, down(domain.LaneNotRunning))
	signalDo(t, res, err, false, domain.HeldOpen)
	if res, err = svc.Report(ctx, domain.ClassAgent, over); err != nil || res.ItemID != first {
		t.Fatalf("over: %+v %v", res, err)
	}
	state(first, "dropped")

	res, err = svc.Report(ctx, domain.ClassAgent, down("login-refused"))
	second := signalDo(t, res, err, true, "").ItemID
	if second == first || res.Count != 3 {
		t.Errorf("the next outage: %+v", res)
	}
	itemMove(t, items, itOperator, second, domain.OpDrop, domain.ItemData{Reason: "I know"}, domain.ItemDropped)
	res, err = svc.Report(ctx, domain.ClassAgent, down("login-refused"))
	signalDo(t, res, err, false, domain.HeldDropped)
	if _, err = svc.Report(ctx, domain.ClassAgent, over); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Report(ctx, domain.ClassAgent, down(domain.LaneNotInstalled))
	third := signalDo(t, res, err, true, "").ItemID

	if _, err := items.Apply(ctx, itOperator, "cli", third, domain.OpApprove, domain.ItemData{}); err != nil {
		t.Fatal(err)
	}
	itemMove(t, items, itOperator, third, domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: "mine"}, domain.ItemBlocked)
	if _, err = svc.Report(ctx, domain.ClassAgent, over); err != nil {
		t.Fatal(err)
	}
	state(third, "blocked")
	res, err = svc.Report(ctx, domain.ClassAgent, down(domain.LaneNotRunning))
	signalDo(t, res, err, false, domain.HeldOpen)

	if err := items.Verify(ctx); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// The brain's drop is an end like any other: what waited for the item moves.
func TestASignalThatPassedEndsTheIdeaThatNamedIt(t *testing.T) {
	ctx := context.Background()
	svc, items, _ := signalDB(t)
	down := domain.SignalObs{Project: "demo-app", Kind: domain.SignalLane, Fingerprint: "other-app", Reason: domain.LaneNotRunning}
	res, err := svc.Report(ctx, domain.ClassAgent, down)
	id := signalDo(t, res, err, true, "").ItemID
	itemMove(t, items, itOperator, id, domain.OpSet, domain.ItemData{ItemFields: itemSpec().ItemFields}, domain.ItemProposed)
	itemMove(t, items, itOperator, id, domain.OpApprove, domain.ItemData{}, domain.ItemReady)
	until := itemT0.Add(48 * time.Hour)
	itemMove(t, items, itOperator, id, domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReady)
	idea := ideaSent(t, items)
	if _, _, err := items.PlanIdea(ctx, idea.ID, ideaPlan(ideaClaimed(t, items, idea.ID, "lane-1234abcd"), id)); err != nil {
		t.Fatal(err)
	}
	down.Reason, down.Over = "", true
	if _, err := svc.Report(ctx, domain.ClassAgent, down); err != nil {
		t.Fatal(err)
	}
	if s := itemState(t, items, id); s != domain.ItemDropped {
		t.Fatalf("the signal's item = %s", s)
	}
	if s := itemState(t, items, idea.ID); s != domain.ItemDone {
		t.Errorf("idea = %s", s)
	}
}
