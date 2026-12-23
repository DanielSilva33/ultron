package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// desk plays the steps the way the gate service does, with gate posts
// numbered beside the journal. Steps: gX gate X · rd the lane's reviewer
// reads the item · aX the lane approves X (on its last reading) · oX the
// operator approves X · nX he asks for changes of X · tx he sets the text ·
// pr he sets the priority · L a landing claims what may land.
type desk struct {
	evs          []ItemEvent
	posts, read  int64
	first        map[string]int64
	no           []string // each step that was refused
	landed, late string
	split        string // where agree found two answers
}

func (d *desk) line(op ItemOp, data ItemData) {
	d.evs = append(d.evs, ItemEvent{Seq: int64(len(d.evs) + 1), ItemID: "DEMO-1", Op: op, Data: data})
}

func play(steps string) *desk {
	d := &desk{first: map[string]int64{}}
	d.line(OpReview, ItemData{HeadSHA: "X"})
	text, prio := "new", 1
	for _, s := range strings.Fields(steps) {
		a, sha := ApprovalsOf(d.evs), s[1:]
		d.agree(a)
		switch {
		case s == "rd":
			d.read = int64(len(d.evs))
		case s == "tx":
			d.line(OpSet, ItemData{ItemFields: ItemFields{Accept: &text}})
		case s == "pr":
			d.line(OpSet, ItemData{ItemFields: ItemFields{Priority: &prio}})
		case s == "L":
			if sha = a.Lands(); sha == "" {
				d.no = append(d.no, s)
				break
			}
			d.landed = sha
			d.line(OpGit, GateClaim("DEMO-1", sha, d.evs[0].At, nil).Data)
		case s[0] == 'g':
			if d.posts++; d.first[sha] == 0 {
				d.first[sha] = d.posts
			}
		case s[0] == 'n':
			d.line(OpGit, GateRefused(Review{SHA: sha, By: "alice"}, "not like this", d.posts, nil).Data)
			d.late = ApprovalsOf(d.evs).Late()
		case d.first[sha] == 0: // Reviewed: never gated
			d.no = append(d.no, s)
		case s[0] == 'o':
			d.line(OpLand, ItemData{HeadSHA: sha, ReviewRun: "alice"})
		case s[0] == 'a':
			if err := a.Approves(sha, false, d.first[sha], d.read); err != nil {
				if !errors.Is(err, ErrItemEnded) || !errors.Is(err, ErrItemConflict) {
					panic(err)
				}
				d.no = append(d.no, s)
				break
			}
			d.line(OpLand, ItemData{HeadSHA: sha, ReviewRun: "rev-1", ReviewClass: string(ClassEdge), Seen: d.read})
		}
	}
	return d
}

// agree holds what the lane is told of a gated head against what its approval
// is answered with: a head that reads as open is reviewed, and paid for.
func (d *desk) agree(a Approvals) {
	for sha, first := range d.first {
		verdict, by, no := a.At(sha, first, Review{}, a.Lands())
		err := a.Approves(sha, false, first, int64(len(d.evs)))
		if open := verdict == ""; open != (err == nil) || !open && (by != "alice" || no != a.No) {
			d.split = fmt.Sprintf("%s reads as %q by %q (%+v), its approval is answered with %v", sha, verdict, by, no, err)
		}
	}
}

// Each order has its answer written by hand: what main moved to, and the
// steps the brain refused.
func TestApprovalsOverEventOrders(t *testing.T) {
	for _, c := range []struct{ steps, landed, no, why string }{
		{"gX rd aX L", "X", "", "the plain way"},
		{"gX rd aX nX L", "", "L", "he refused the approved commit"},
		{"gX rd aX gM nM L", "", "L", "M1: he refused the merge, and X does not land either"},
		{"gX rd aX gM nM rd aM L", "", "aM L", "M1: the lane may not approve the merge he refused"},
		{"gX rd aX gM nX rd aM L", "", "aM L", "his no of X ends the merge gated before it too"},
		{"gX rd aX gM nM gM rd aM L", "", "aM L", "gating M again does not make it new"},
		{"gX rd aX nX gX rd aX L", "", "aX L", "nor X"},
		{"gX rd aX nX oX L", "X", "", "his own approve opens the way"},
		{"gX rd aX nX gM rd aM L", "M", "", "a commit gated after his word is reviewed and lands"},
		{"gX nX gM rd aM nM L", "", "L", "each no ends what came before it"},
		{"gX nX gM rd aM nM oM L", "M", "", ""},
		{"gX rd aX gM oM L", "M", "", "the newest approval is the one that lands"},
		{"gX rd aX L nX", "X", "", "M2: his no after the claim is too late"},
		{"gX rd aX nX L", "", "L", "M2: his no before the claim is not"},
		{"gX rd tx aX L", "", "aX L", "M3: the text changed while the reviewer worked"},
		{"gX rd aX tx L", "", "L", "M3: the text changed under an approval"},
		{"gX tx rd aX L", "X", "", "the reviewer read the new text"},
		{"gX tx aX L", "", "aX L", "an approval that does not say what it read answers for the day the item went to review"},
		{"gX oX tx L", "", "L", "his own approval ends with the text too"},
		{"gX rd aX tx oX L", "X", "", ""},
		{"gX rd aX nX tx oX L", "X", "", ""},
		{"gX rd aX nX oX tx L", "", "L", ""},
		{"gX rd aX pr L", "X", "", "priority is not the task's text"},
		{"gX rd aX nX oX tx rd aX L", "X", "", "his own approve took his no off X, so a reviewer may read X against the new text"},
		{"gX gM nM oX tx rd aM L", "", "aM L", "but off X alone"},
		{"gX nX oX nX tx rd aX L", "", "aX L", "and until he says no again"},
		{"gX nX gM rd aM tx rd aX L", "", "aX L", "an approval of a later commit takes it off nothing"},
		{"aX oX L", "", "aX oX L", "nothing gated"},
	} {
		d := play(c.steps)
		if d.landed != c.landed || strings.Join(d.no, " ") != c.no {
			t.Errorf("%q (%s): landed %q, refused %q; want %q and %q", c.steps, c.why, d.landed, strings.Join(d.no, " "), c.landed, c.no)
		}
		if d.split != "" {
			t.Errorf("%q: %s", c.steps, d.split)
		}
		if late := c.steps == "gX rd aX L nX"; (d.late != "") != late {
			t.Errorf("%q: late = %q, want one: %v", c.steps, d.late, late)
		}
	}
}

// Every order of the nine steps, against the rule written a second time
// from the order alone: no journal line, no position.
func TestApprovalsOverEveryOrder(t *testing.T) {
	steps := []string{"gX", "aX", "gM", "aM", "nX", "nM", "tx", "oX", "L"}
	var landed, n int
	var walk func(k int)
	walk = func(k int) {
		if k < len(steps) {
			for i := k; i < len(steps); i++ {
				steps[k], steps[i] = steps[i], steps[k]
				walk(k + 1)
				steps[k], steps[i] = steps[i], steps[k]
			}
			return
		}
		n++
		at := func(s string) int { return slices.Index(steps, s) }
		last := func(before int, a, b string) int { // the newest of two steps before one, -1 for none
			x := -1
			for _, s := range []string{a, b} {
				if i := at(s); i < before {
					x = max(x, i)
				}
			}
			return x
		}
		open := func(sha string, i int) bool { // for a reviewer at i: gated after his newest no, or his own since
			no := last(i, "nX", "nM")
			return at("g"+sha) > no || sha == "X" && at("oX") > max(no, at("gX")) && at("oX") < i
		}
		want, l := "", at("L")
		for i, s := range steps[:l] {
			sha := s[1:]
			gated := at("g"+sha) < i
			switch {
			case s == "oX" && gated:
				want = sha
			case s[0] == 'a' && gated && open(sha, i) && at("tx") > i:
				want = sha
			case s[0] == 'n', s == "tx":
				want = ""
			}
		}
		d := play(strings.Join(steps, " "))
		if got := d.landed; got != want || d.split != "" {
			t.Fatalf("%v: landed %q, want %q; %s", steps, got, want, d.split)
		} else if got != "" {
			landed++
		}
	}
	walk(0)
	if n != 362880 || landed < 10000 || landed > n/2 {
		t.Fatalf("%d orders, %d of them landed: the walk is not what it was", n, landed)
	}
}

// The journals items have today fold to what the brain answered before the
// rule, except where the rule itself speaks.
func TestApprovalsOfTodaysJournals(t *testing.T) {
	text := "new"
	land := ItemEvent{Op: OpLand, Data: ItemData{HeadSHA: "X", ReviewRun: "rev-1", ReviewClass: string(ClassEdge)}}
	set := ItemEvent{Op: OpSet, Data: ItemData{ItemFields: ItemFields{Goal: &text}}}
	for _, c := range []struct {
		name, want string
		evs        []ItemEvent
	}{
		{"an approval from the lane, as journaled before the rule", "X", []ItemEvent{{Op: OpReview}, land}},
		{"his own, which took it from review to landing", "X", []ItemEvent{{Op: OpReview}, {Op: OpLand, Data: ItemData{HeadSHA: "X", ReviewRun: "alice"}}}},
		{"the text set before the approval", "X", []ItemEvent{{Op: OpReview}, set, land}},
		{"the rule: the text set after it", "", []ItemEvent{{Op: OpReview}, land, set}},
		{"a git line of an older brain is no refusal and no claim", "X", []ItemEvent{{Op: OpReview}, land, {Op: OpGit, Data: ItemData{LandAttempt: true}}}},
		{"never approved", "", []ItemEvent{{Op: OpReview}}},
	} {
		for i := range c.evs {
			c.evs[i].Seq, c.evs[i].ItemID = int64(100+i), "DEMO-1"
		}
		a := ApprovalsOf(c.evs)
		if got := a.Lands(); got != c.want || a.No.Seq != 0 || a.Claim != 0 {
			t.Errorf("%s: lands %q (refusal %d, claim %d), want %q and neither", c.name, got, a.No.Seq, a.Claim, c.want)
		}
	}
}
