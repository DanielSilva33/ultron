package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
)

// Main holds the approved head under a later commit of its branch: the
// operator closes the item there, with a reason the journal keeps. Nobody
// else does, and the head needs all that a landing needs.
func TestTheOperatorClosesAtALaterCommit(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, b, m := gateSHA("a"), gateSHA("b"), gateSHA("9")
	const why = "the check fixed itself in the next commit"
	gateReviewed(t, items, gate, "DEMO-1", a)
	itemAdd(t, items, "DEMO-2", itemSpec("DEMO-1"), domain.ItemBacklog)
	refused := func(name string, by domain.Class, head, reason string, is error, msg string) {
		t.Helper()
		before := itemLast(t, items, "DEMO-1").Seq
		state, moved, err := gate.LandedLater(ctx, by, "DEMO-1", head, m, domain.ProofLocal, reason)
		if !errors.Is(err, is) || !strings.Contains(err.Error(), msg) || moved || state != "" {
			t.Errorf("%s: %q, %v, %v; want %v with %q", name, state, moved, err, is, msg)
		}
		if itemLast(t, items, "DEMO-1").Seq != before {
			t.Errorf("%s: the refusal journaled an event", name)
		}
	}
	approve := func(sha string) {
		t.Helper()
		if _, _, err := gate.Review(ctx, domain.ClassOperator, domain.Review{ItemID: "DEMO-1", SHA: sha, Verdict: domain.ReviewApprove, By: "run-7"}); err != nil {
			t.Fatal(err)
		}
	}
	refused("a head nobody approved", domain.ClassOperator, a, why, domain.ErrItemConflict, "a landing does not apply to an item in review")
	approve(a)
	refused("the agent", domain.ClassAgent, a, why, domain.ErrItemForbidden, "is not the agent's to do")
	refused("the edge", domain.ClassEdge, a, why, domain.ErrItemForbidden, "is not the edge's to do")
	refused("no reason", domain.ClassOperator, a, " ", domain.ErrItemInvalid, "closing at a later commit needs one")
	refused("a head that was never gated", domain.ClassOperator, b, why, domain.ErrItemConflict, "which has no gate result")
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", b, domain.GateGreen, 0)); err != nil {
		t.Fatal(err)
	}
	refused("a head with no verdict", domain.ClassOperator, b, why, domain.ErrItemConflict, "landing needs an approving verdict on bbbbbbbbbbbb")
	approve(b)
	refused("a head approved before another", domain.ClassOperator, a, why, domain.ErrItemConflict, "another commit was approved after aaaaaaaaaaaa")

	if state, moved, err := gate.LandedLater(ctx, domain.ClassOperator, "DEMO-1", b, m, domain.ProofLocal, " "+why+"\n"); err != nil || state != domain.ItemDone || !moved {
		t.Fatalf("%q, %v, %v", state, moved, err)
	}
	evs, err := items.Events(ctx, "DEMO-1")
	if err != nil || len(evs) < 2 {
		t.Fatal(len(evs), err)
	}
	watch, done := evs[len(evs)-2], evs[len(evs)-1]
	if watch.Op != domain.OpWatch || watch.By != domain.PrincipalOperator || watch.Data.Reason != why || watch.Data.HeadSHA != b || watch.Data.LandedSHA != m ||
		done.Op != domain.OpDone || done.By != domain.PrincipalBrain || done.Data.Reason != "" {
		t.Errorf("the moves: %+v, %+v", watch, done)
	}
	if it, err := items.Get(ctx, "DEMO-1"); err != nil || it.LandedSHA != m {
		t.Errorf("landed %q, %v", it.LandedSHA, err)
	}
	if st := itemState(t, items, "DEMO-2"); st != domain.ItemReady {
		t.Errorf("the dependent: %s, want ready", st)
	}
	// The journal alone gives the same item back.
	if err := items.Verify(ctx); err != nil {
		t.Error(err)
	}
	if state, moved, err := gate.LandedLater(ctx, domain.ClassOperator, "DEMO-1", b, m, domain.ProofLocal, why); err != nil || state != domain.ItemDone || moved {
		t.Errorf("the same again: %q, %v, %v", state, moved, err)
	}
}

// Closing by hand passes nobody's no: not a reviewer's on the very commit
// main holds, and not the operator's own, whatever commit he said it of.
func TestALaterCommitPassesNoRefusal(t *testing.T) {
	ctx := context.Background()
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	a, m := gateSHA("a"), gateSHA("9")
	say := func(by domain.Class, sha, verdict, run string) {
		t.Helper()
		if _, _, err := gate.Review(ctx, by, domain.Review{ItemID: "DEMO-1", SHA: sha, Verdict: verdict, By: run}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(name, msg string) {
		t.Helper()
		if state, moved, err := gate.LandedLater(ctx, domain.ClassOperator, "DEMO-1", a, m, domain.ProofLocal, "merged late"); !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), msg) || moved || state != "" {
			t.Errorf("%s: %q, %v, %v; want %q", name, state, moved, err, msg)
		}
	}
	gateReviewed(t, items, gate, "DEMO-1", a)
	say(domain.ClassOperator, a, domain.ReviewApprove, "")
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", m, domain.GateGreen, 0)); err != nil {
		t.Fatal(err)
	}
	say(domain.ClassEdge, m, domain.ReviewChanges, "run-9")
	refused("a reviewer sent the landed commit back", "999999999999 itself was sent back")
	say(domain.ClassOperator, m, domain.ReviewChanges, "")
	refused("his no on the landed commit", "")
	say(domain.ClassOperator, m, domain.ReviewApprove, "")
	refused("his yes to the later commit is none to the first", "")
}
