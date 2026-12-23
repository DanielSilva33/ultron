package domain

import (
	"fmt"
	"slices"
	"time"
)

// ErrItemEnded: an approval or a landing that the item's journal ended. A
// conflict with a code of its own; the sentence says what to do next.
var ErrItemEnded = fmt.Errorf("%w: ended", ErrItemConflict)

// Approvals is what an item's journal leaves of its approvals. Every answer
// about what may be approved or landed is this fold, read in the transaction
// that acts on it: it is about the item, never about one commit.
type Approvals struct {
	item     string
	text     [4]string
	No       Refusal  // the operator's newest request for changes
	Text     int64    // the line of the newest change of the task's text
	Review   int64    // the newest line that took the item to review
	Approval Approval // the newest one
	off      []string // the commits the operator approved himself since No, which is not of them any more
	Claim    int64    // the line of the newest claim of a landing, and its commit
	ClaimSHA string
}

// Refusal is the operator's request for changes: a line of the journal, so
// what came before it is told from what came after without a clock.
type Refusal struct {
	Seq          int64
	SHA, By, Why string
	Gates        int64 // the newest gate post the brain had by then
}

// Approval is an approving verdict as the journal has it. Seen is the line
// its reviewer read the item at, 0 when it did not say.
type Approval struct {
	Seq, Seen int64
	SHA, By   string
	Own       bool // the operator's
}

// ApprovalsOf folds an item's journal, oldest line first.
func ApprovalsOf(evs []ItemEvent) (s Approvals) {
	for _, ev := range evs {
		d := ev.Data
		s.item = ev.ItemID
		for i, v := range []*string{d.Goal, d.Context, d.Accept, d.OutOfScope} {
			if v != nil && *v != s.text[i] { // the same words again change nothing
				s.text[i], s.Text = *v, ev.Seq
			}
		}
		switch {
		case ev.Op == OpReview:
			s.Review = ev.Seq
		case ev.Op == OpLand:
			s.Approval = Approval{Seq: ev.Seq, Seen: d.Seen, SHA: d.HeadSHA, By: d.ReviewRun, Own: d.ReviewClass == ""}
			if s.Approval.Own {
				s.off = append(s.off, d.HeadSHA)
			}
		case ev.Op == OpGit && d.RefusedSHA != "":
			s.No = Refusal{Seq: ev.Seq, SHA: d.RefusedSHA, By: d.ReviewRun, Why: d.Reason, Gates: d.GateSeen}
			s.off = nil
		case ev.Op == OpGit && d.LandClaim != "":
			s.Claim, s.ClaimSHA = ev.Seq, d.LandClaim
		}
	}
	return s
}

// read is the line an approval answers for: its own when it is the operator's, else the
// one its reviewer read the item at.
func (a Approval) read() int64 {
	if a.Own || a.Seen == 0 {
		return a.Seq
	}
	return min(a.Seen, a.Seq)
}

// Lands is the one commit a landing may name, "" for none: the newest
// approval, unless the operator asked for changes after it, of any commit, or the
// task's text changed after it was read.
func (s Approvals) Lands() string {
	if a := s.Approval; a.Seq > s.No.Seq && a.read() >= s.Text {
		return a.SHA
	}
	return ""
}

// Refuses says whether the operator's no holds sha, whose first gate post is first: it
// is of every commit gated before it, but for one he approved himself since.
// What the lane is told of a head and what it may approve are both this.
func (s Approvals) Refuses(sha string, first int64) bool {
	return s.No.Seq > 0 && first <= s.No.Gates && !slices.Contains(s.off, sha)
}

// Approves refuses an approval that is not the operator's when it rests on
// what his word ended: a commit gated before he asked for changes, or a
// reading of the task older than its text. first is the commit's first gate
// post; a seen of 0 is answered for by the line that took the item to review.
func (s Approvals) Approves(sha string, own bool, first, seen int64) error {
	if own {
		return nil
	}
	silent := seen == 0
	if silent {
		seen = s.Review
	}
	switch {
	case s.Refuses(sha, first):
		return fmt.Errorf("%w: %s asked for changes (line %d) after %.12s was gated, and that ends every approval and gate of %s from before it: hand in a new commit, or he approves this one himself with `ultron item review %s --sha %s --verdict approve`",
			ErrItemEnded, s.No.By, s.No.Seq, sha, s.item, s.item, sha)
	case seen < s.Text && silent: // a second review by hand would say no more
		return fmt.Errorf("%w: the text of %s changed (line %d) after it went to review, and this approval does not say when its reviewer read it: the lane reviews %.12s itself against the text as it is now, or he approves it with `ultron item review %s --sha %s --verdict approve`",
			ErrItemEnded, s.item, s.Text, sha, s.item, sha)
	case seen < s.Text:
		return fmt.Errorf("%w: the text of %s changed (line %d) after this review read it (line %d): review %.12s again, against the text as it is now",
			ErrItemEnded, s.item, s.Text, seen, sha)
	}
	return nil
}

// At is what the journal leaves at the gated head sha of r, the item's newest
// verdict: changes when the operator's no holds it, and an approval that ended is none.
// approved is the commit a landing may name, first as in Refuses. no is his
// newest request for changes, while it holds sha or nothing was approved since.
func (s Approvals) At(sha string, first int64, r Review, approved string) (verdict, by string, no Refusal) {
	refused := s.Refuses(sha, first)
	if refused || s.No.Seq > s.Approval.Seq {
		no = s.No
	}
	switch {
	case refused:
		return ReviewChanges, no.By, no
	case r.SHA != sha, r.Verdict == ReviewApprove && approved == "":
		return "", "", no
	}
	return r.Verdict, r.By, no
}

// Late is what the operator is told when his word, a no or another text, came after a landing's claim: main
// may hold the commit already. "" when no claim of a landable commit is open.
func (s Approvals) Late() string {
	if !s.Claimed(s.ClaimSHA) || max(s.No.Seq, s.Text) < s.Claim {
		return ""
	}
	return fmt.Sprintf("too late for %.12s: its landing was claimed (line %d) before this, and main may hold it already. If it does, %s closes with it and only a revert on main undoes it. While a published project has not sent it yet, `ultron lane stop PROJECT` keeps it on this Mac", s.ClaimSHA, s.Claim, s.item)
}

// Claimed reports whether the newest approval is of sha and a landing of it
// was claimed since: main may have moved, whatever was said after.
func (s Approvals) Claimed(sha string) bool {
	return sha != "" && s.ClaimSHA == sha && s.Approval.SHA == sha && s.Claim > s.Approval.Seq
}

// Ended is the word that keeps sha from landing: the operator's, or the text's. nil
// when it is what Lands names, or when no line of the journal is why.
func (s Approvals) Ended(sha string) error {
	a := s.Approval
	switch {
	case s.Lands() == sha:
		return nil
	case s.No.Seq > a.Seq && a.Seq > 0:
		return fmt.Errorf("%w: %s asked for changes (line %d), and that ends every approval of %s from before it: a commit gated after that is reviewed, or he approves one himself", ErrItemEnded, s.No.By, s.No.Seq, s.item)
	case a.SHA == sha && a.read() < s.Text:
		return fmt.Errorf("%w: the text of %s changed (line %d) after %.12s was reviewed: it is reviewed again, against the text as it is now", ErrItemEnded, s.item, s.Text, sha)
	}
	return nil
}

// GateRefused is the line the operator's request for changes leaves: no
// move, the commit, who and why, and the newest gate post the brain has.
// retry is the item's own, which a git line would clear.
func GateRefused(r Review, why string, gates int64, retry *time.Time) ItemEvent {
	return ItemEvent{ItemID: r.ItemID, Op: OpGit, By: PrincipalBrain, Channel: gateChannel, At: r.At,
		Data: ItemData{RefusedSHA: r.SHA, ReviewRun: r.By, Reason: why, GateSeen: gates, LandRetryAt: retry}}
}

// GateClaim is the line a landing leaves before main moves.
func GateClaim(itemID, sha string, at time.Time, retry *time.Time) ItemEvent {
	return ItemEvent{ItemID: itemID, Op: OpGit, By: PrincipalBrain, Channel: gateChannel, At: at,
		Data: ItemData{LandClaim: sha, LandRetryAt: retry}}
}
