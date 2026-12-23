package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// approvalDesk is an item in review at a green head a, under his ok for the lane.
type approvalDesk struct {
	t     *testing.T
	gate  gatesvc.Service
	items itemsvc.Service
	id    string
}

func newApprovalDesk(t *testing.T, items itemsvc.Service, gate gatesvc.Service, id, sha string) approvalDesk {
	t.Helper()
	gateReviewed(t, items, gate, id, sha)
	until := itemT0.Add(48 * time.Hour)
	itemMove(t, items, itOperator, id, domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReview)
	return approvalDesk{t, gate, items, id}
}

func (d approvalDesk) head() gatesvc.Head {
	d.t.Helper()
	h, err := d.gate.Head(context.Background(), domain.ClassEdge, d.id)
	if err != nil {
		d.t.Fatal(err)
	}
	return h
}

func (d approvalDesk) gated(sha string) {
	d.t.Helper()
	if _, err := d.gate.Record(context.Background(), domain.ClassEdge, gateRun(d.id, sha, domain.GateGreen, 0)); err != nil {
		d.t.Fatal(err)
	}
}

// say posts a verdict: the lane's reads the item first, as its reviewer does.
func (d approvalDesk) say(by domain.Class, sha, verdict string) error {
	r := domain.Review{ItemID: d.id, SHA: sha, Verdict: verdict, By: "rev-1"}
	if by == domain.ClassEdge && verdict == domain.ReviewApprove {
		r.Seen = d.head().Pos
	}
	if by == domain.ClassOperator && verdict == domain.ReviewChanges {
		r.By, r.Why = "alice", "the footer is still wrong"
	}
	_, _, err := d.gate.Review(context.Background(), by, r)
	return err
}

func (d approvalDesk) claim(sha string) (int64, error) {
	return d.gate.Claim(context.Background(), domain.ClassEdge, d.id, sha)
}

func (d approvalDesk) landed(sha string) error {
	_, _, err := d.gate.Landed(context.Background(), domain.ClassEdge, d.id, sha, sha, domain.ProofLocal)
	return err
}

func ended(err error, words string) bool {
	return errors.Is(err, domain.ErrItemEnded) && errors.Is(err, domain.ErrItemConflict) && strings.Contains(err.Error(), words)
}

// M1: he refuses the merge gated after the approved head. Nothing of the
// item lands until a commit gated after his word is approved, or he approves.
func TestHisNoEndsEveryApprovalOfTheItem(t *testing.T) {
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	x, m, n := gateSHA("a"), gateSHA("b"), gateSHA("c")
	d := newApprovalDesk(t, items, gate, "DEMO-1", x)
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	d.gated(m)
	if h := d.head(); h.Approved != x || h.No.Seq != 0 {
		t.Fatalf("before his word: %+v", h)
	}
	if err := d.say(domain.ClassOperator, m, domain.ReviewChanges); err != nil {
		t.Fatal(err)
	}
	h := d.head()
	if h.Verdict != domain.ReviewChanges || h.By != "alice" || h.Approved != "" || h.No.SHA != m || h.No.By != "alice" || h.No.Why != "the footer is still wrong" || h.No.Seq != h.Pos || h.Late != "" {
		t.Errorf("after his word: %+v", h)
	}
	// Not only of the one he named: x was gated before his word too.
	for _, sha := range []string{x, m} {
		d.gated(sha) // gating it again does not make it new
		if h := d.head(); h.Verdict != domain.ReviewChanges || h.By != "alice" {
			t.Errorf("gated again after his word: %+v", h)
		}
	}
	for name, err := range map[string]error{
		"the lane's approve of the merge": d.say(domain.ClassEdge, m, domain.ReviewApprove),
		"the landing's claim of x":        func() error { _, err := d.claim(x); return err }(),
		"the proof of x":                  d.landed(x),
	} {
		if !ended(err, "alice asked for changes") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := d.say(domain.ClassEdge, m, domain.ReviewApprove); !ended(err, "ultron item review DEMO-1 --sha "+m+" --verdict approve") {
		t.Errorf("the refusal does not say what to do: %v", err)
	}
	// A commit gated after his word is the lane's to approve and land.
	d.gated(n)
	if h := d.head(); h.SHA != n || h.Verdict != "" || h.No.SHA != m {
		t.Errorf("a commit from after his word: %+v", h)
	}
	if err := d.say(domain.ClassEdge, n, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	if h := d.head(); h.Verdict != domain.ReviewApprove || h.Approved != n || h.No.Seq != 0 {
		t.Errorf("after the new approval: %+v", h)
	}
	if pos, err := d.claim(n); err != nil || pos != d.head().Pos {
		t.Errorf("claim: %d, %v", pos, err)
	}
	if err := d.landed(n); err != nil {
		t.Error(err)
	}

	// His own approve of the commit he refused opens the way.
	d = newApprovalDesk(t, items, gate, "DEMO-2", x)
	for _, v := range []string{domain.ReviewApprove, domain.ReviewChanges, domain.ReviewApprove} {
		if err := d.say(domain.ClassOperator, x, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.claim(x); err != nil {
		t.Error(err)
	}

	// He takes his no off a commit, and the text changes before it lands: what
	// the head reads as is what an approval of it is answered with.
	d = newApprovalDesk(t, items, gate, "DEMO-3", x)
	d.gated(m)
	d.gated(x)
	for _, v := range []string{domain.ReviewChanges, domain.ReviewApprove} {
		if err := d.say(domain.ClassOperator, x, v); err != nil {
			t.Fatal(err)
		}
	}
	itemMove(t, items, itOperator, "DEMO-3", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Accept: &n}}, domain.ItemLanding)
	if h := d.head(); h.Verdict != "" || h.Approved != "" || h.No.Seq != 0 {
		t.Errorf("approved by him, then another text: %+v", h)
	}
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Errorf("it reads as open, and its approval is refused: %v", err)
	}
	d.gated(m) // his no still holds the one he did not approve
	if h := d.head(); h.Verdict != domain.ReviewChanges || h.By != "alice" || h.No.SHA != x || h.Approved != x {
		t.Errorf("the other commit from before his no: %+v", h)
	}
	if err := d.say(domain.ClassEdge, m, domain.ReviewApprove); !ended(err, "alice asked for changes") {
		t.Errorf("its approval: %v", err)
	}
}

// m3: the lane asks him about an approved head, and he refuses the head
// instead of answering. His answer afterwards does not land it.
func TestHisNoWhileTheItemWaitsForHim(t *testing.T) {
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	x := gateSHA("a")
	d := newApprovalDesk(t, items, gate, "DEMO-1", x)
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	const why = "hold @a: may package.json change?"
	itemMove(t, items, itOperator, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: why}, domain.ItemBlocked)
	// His no alone: a reviewer waits, and an approval of his answers no question.
	for name, err := range map[string]error{
		"a reviewer's changes": d.say(domain.ClassEdge, x, domain.ReviewChanges),
		"his approve":          d.say(domain.ClassOperator, x, domain.ReviewApprove),
	} {
		if !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), "an item in blocked") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := d.say(domain.ClassOperator, x, domain.ReviewChanges); err != nil {
		t.Fatalf("his no: %v", err)
	}
	h := d.head()
	if h.State != domain.ItemBlocked || h.Approved != "" || h.Verdict != domain.ReviewChanges || h.No.Why != "the footer is still wrong" {
		t.Errorf("after his no: %+v", h)
	}
	if it, _, err := items.Store.Get(context.Background(), "DEMO-1"); err != nil || it.BlockKind != domain.BlockNeedsInput || it.BlockReason != why {
		t.Errorf("the question is gone: %+v, %v", it, err)
	}
	itemMove(t, items, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{Answer: "yes"}, domain.ItemLanding)
	if h := d.head(); h.Approved != "" || h.Verdict != domain.ReviewChanges {
		t.Errorf("after his answer: %+v", h)
	}
	if _, err := d.claim(x); !ended(err, "alice asked for changes") {
		t.Errorf("the landing's claim: %v", err)
	}
}

// M2: his no before the claim stops the landing; after it, it is too late,
// he is told so, and the proof closes the item.
func TestHisNoAndTheLandingsClaim(t *testing.T) {
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	x := gateSHA("a")
	d := newApprovalDesk(t, items, gate, "DEMO-1", x)
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	if _, err := d.claim(gateSHA("b")); err == nil {
		t.Error("a claim of a commit nobody approved was taken")
	}
	if _, err := d.claim(x); err != nil {
		t.Fatal(err)
	}
	if err := d.say(domain.ClassOperator, x, domain.ReviewChanges); err != nil {
		t.Fatal(err)
	}
	if h := d.head(); !strings.Contains(h.Late, "too late for "+x[:12]) || !strings.Contains(h.Late, "`ultron lane stop PROJECT` keeps it") || h.Approved != "" {
		t.Errorf("he is not told: %+v", h)
	}
	if err := d.landed(x); err != nil {
		t.Errorf("main moved on the claim, and the proof is refused: %v", err)
	}
	if err := d.say(domain.ClassOperator, x, domain.ReviewChanges); err == nil || !strings.Contains(err.Error(), "only a revert on main undoes that") {
		t.Errorf("a no for a landed item: %v", err)
	}

	d = newApprovalDesk(t, items, gate, "DEMO-2", x)
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	if err := d.say(domain.ClassOperator, x, domain.ReviewChanges); err != nil {
		t.Fatal(err)
	}
	if _, err := d.claim(x); !ended(err, "alice asked for changes") {
		t.Errorf("claim after his no: %v", err)
	}
	if err := d.landed(x); !ended(err, "alice asked for changes") {
		t.Errorf("an older executor's proof after his no: %v", err)
	}
	if h := d.head(); h.Late != "" {
		t.Errorf("late with no claim: %q", h.Late)
	}
}

// M3: a change of the task's text ends the approvals read before it. The
// green gate stays, and a set of the priority ends nothing.
func TestTextSetEndsTheApprovalsReadBeforeIt(t *testing.T) {
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	x, text, prio := gateSHA("a"), "the footer names the year", 0
	d := newApprovalDesk(t, items, gate, "DEMO-1", x)
	read := d.head().Pos // the reviewer starts
	itemMove(t, items, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Accept: &text}}, domain.ItemReview)
	r := domain.Review{ItemID: "DEMO-1", SHA: x, Verdict: domain.ReviewApprove, By: "rev-1", Seen: read}
	if _, _, err := gate.Review(context.Background(), domain.ClassEdge, r); !ended(err, "review "+x[:12]+" again") {
		t.Errorf("an approval read before the text changed: %v", err)
	}
	r.Seen = 0 // an older executor does not say what it read
	if _, _, err := gate.Review(context.Background(), domain.ClassEdge, r); !ended(err, "does not say when its reviewer read it") || !strings.Contains(err.Error(), "`ultron item review DEMO-1 --sha "+x+" --verdict approve`") || strings.Contains(err.Error(), "review "+x[:12]+" again") {
		t.Errorf("an approval that does not say what it read is sent round in a circle: %v", err)
	}
	r.Seen = d.head().Pos + 1
	if _, _, err := gate.Review(context.Background(), domain.ClassEdge, r); !errors.Is(err, domain.ErrItemInvalid) {
		t.Errorf("a line the journal does not have: %v", err)
	}
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatalf("read after the change, on the same green gate: %v", err)
	}
	itemMove(t, items, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Priority: &prio}}, domain.ItemLanding)
	if h := d.head(); h.Approved != x {
		t.Errorf("a set of the priority ended the approval: %+v", h)
	}
	itemMove(t, items, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Accept: &text}}, domain.ItemLanding)
	if h := d.head(); h.Approved != x || h.Verdict != domain.ReviewApprove {
		t.Errorf("a set of the same words ended the approval: %+v", h)
	}
	// Under the approval, as while the hold's question waits.
	itemMove(t, items, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Accept: &x}}, domain.ItemLanding)
	if h := d.head(); h.Approved != "" || h.Verdict != "" || h.Late != "" {
		t.Errorf("the old approval stands on the new text: %+v", h)
	}
	if _, err := d.claim(x); !ended(err, "it is reviewed again") {
		t.Errorf("claim: %v", err)
	}
	if err := d.landed(x); !ended(err, "it is reviewed again") {
		t.Errorf("proof: %v", err)
	}
	// After the claim: he is told, and the proof is taken.
	if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
		t.Fatal(err)
	}
	if _, err := d.claim(x); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text string
		late bool
	}{{x, false}, {text, true}} { // the same words, then others
		itemMove(t, items, itOperator, "DEMO-1", domain.OpSet, domain.ItemData{ItemFields: domain.ItemFields{Accept: &c.text}}, domain.ItemLanding)
		if h := d.head(); (h.Late != "") != c.late {
			t.Errorf("a set of %.12q after the claim: late %q", c.text, h.Late)
		}
	}
	if err := d.landed(x); err != nil {
		t.Errorf("the proof of what was claimed: %v", err)
	}
}

// His no and the landing's claim at the same instant: one of the two orders,
// whole. A claim that was given lands, a claim that was refused does not,
// and the journal has the two lines in the order the answers say.
func TestHisNoRacesTheClaim(t *testing.T) {
	items, app, _ := itemDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	x := gateSHA("a")
	var early, late int
	for i, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5", "DEMO-6", "DEMO-7", "DEMO-8", "DEMO-9", "DEMO-10", "DEMO-11", "DEMO-12"} {
		d := newApprovalDesk(t, items, gate, id, x)
		if err := d.say(domain.ClassEdge, x, domain.ReviewApprove); err != nil {
			t.Fatal(err)
		}
		var (
			wg         sync.WaitGroup
			pos        int64
			claim, his error
		)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				time.Sleep(time.Duration(i) * 100 * time.Microsecond)
			}
			pos, claim = d.claim(x)
		}()
		go func() {
			defer wg.Done()
			<-start
			if i%2 == 1 {
				time.Sleep(time.Duration(i) * 100 * time.Microsecond)
			}
			his = d.say(domain.ClassOperator, x, domain.ReviewChanges)
		}()
		close(start)
		wg.Wait()
		if his != nil {
			t.Fatalf("%s: his word was not taken: %v", id, his)
		}
		h, proof := d.head(), d.landed(x)
		switch {
		case claim == nil && pos < h.No.Seq && h.Late != "" && proof == nil:
			late++
		case ended(claim, "alice asked for changes") && h.Late == "" && ended(proof, "alice asked for changes"):
			early++
		default:
			t.Errorf("%s: claim %d, %v; his no at line %d, late %q; proof %v", id, pos, claim, h.No.Seq, h.Late, proof)
		}
	}
	t.Logf("his no came first %d times, the claim %d times", early, late)
	if early == 0 || late == 0 {
		t.Errorf("only one order was seen: early %d, late %d", early, late)
	}
}
