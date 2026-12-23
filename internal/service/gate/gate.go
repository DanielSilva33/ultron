// Package gate stores what a gate run proved and makes the one move it
// allows: a green result at the item's head takes a running item to
// review. Nothing else reaches review.
package gate

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// Store is repository/postgres.Item.
type Store interface {
	WriteGate(ctx context.Context, fn func(domain.GateTx) error) error
	WriteMainGate(ctx context.Context, fn func(domain.MainGateTx) error) error
}

type Service struct {
	Store Store
	Now   func() time.Time // nil: time.Now
}

// Redacted replaces a tail line that looks like a credential.
const Redacted = domain.GateRedacted

// Result is what one posted run did. Outcome is the sha's stored verdict,
// which is an earlier one when Fresh is false.
type Result struct {
	Outcome domain.GateOutcome
	Fresh   bool
	State   domain.ItemState
	Moved   bool // this call took the item to review
}

// Status is what the gate CLI reads before a run. Outcomes holds the green
// or red result each check already has at the sha.
type Status struct {
	Project  string
	State    domain.ItemState
	Checks   []string
	Outcomes map[string]domain.GateOutcome
}

func (s Service) Status(ctx context.Context, by domain.Class, itemID, sha string) (st Status, err error) {
	if !by.Allows(domain.CapGate) {
		return st, fmt.Errorf("%w: gate results are not the %s's to read", domain.ErrItemForbidden, by)
	}
	if !domain.IsSHA(sha) {
		return st, fmt.Errorf("%w: sha: want the 40 hex digits of the head", domain.ErrItemInvalid)
	}
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, itemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, itemID)
		}
		at, err := tx.GatesAt(ctx, itemID, sha)
		st = Status{Project: it.Project, State: it.State, Checks: it.Checks, Outcomes: map[string]domain.GateOutcome{}}
		for _, g := range at {
			st.Outcomes[g.CheckName] = g.Outcome
		}
		return err
	})
	return st, err
}

func (s Service) now() time.Time {
	at := time.Now()
	if s.Now != nil {
		at = s.Now()
	}
	return at.UTC().Truncate(time.Microsecond)
}

// Head is what `ultron item land` reads: the item's gated head, the newest
// verdict when it is about that head and the journal lets it stand, and the sha a landing can name:
// Approved is the newest approved one, "" when a later verdict on it asked
// for changes.
type Head struct {
	Project     string
	State       domain.ItemState
	SHA         string
	Outcome     domain.GateOutcome
	Verdict, By string
	Approved    string
	LandedSHA   string
	Pos         int64          // the item's newest journal line; 0 from a brain that does not keep the rule
	No          domain.Refusal // the operator's newest request for changes, while it holds SHA or nothing was approved since
	Late        string         // the operator's word came after a landing's claim: what he is told
}

func (s Service) Head(ctx context.Context, by domain.Class, itemID string) (h Head, err error) {
	if !by.Allows(domain.CapGate) {
		return h, fmt.Errorf("%w: gate results are not the %s's to read", domain.ErrItemForbidden, by)
	}
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, itemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, itemID)
		}
		g, out, _, err := head(ctx, tx, it)
		if err != nil {
			return err
		}
		r, _, err := tx.LastReview(ctx, itemID)
		if err != nil {
			return err
		}
		h = Head{Project: it.Project, State: it.State, SHA: g, Outcome: out, LandedSHA: it.LandedSHA}
		st, err := stand(ctx, tx, itemID)
		if err != nil {
			return err
		}
		h.Pos, h.Late = it.LastSeq, st.Late()
		if h.Approved, err = approved(ctx, tx, st, itemID); err != nil || g == "" {
			return err
		}
		first, _, err := tx.GatePosts(ctx, itemID, g)
		h.Verdict, h.By, h.No = st.At(g, first, r, h.Approved)
		return err
	})
	if err != nil {
		return Head{}, err
	}
	return h, nil
}

func stand(ctx context.Context, tx domain.GateTx, itemID string) (domain.Approvals, error) {
	evs, err := tx.Journal(ctx, itemID)
	return domain.ApprovalsOf(evs), err
}

// approved reads the one sha a landing can name, "" when there is none: what
// the journal leaves standing, while it is the newest approval and no later
// verdict on it asked for changes.
func approved(ctx context.Context, tx domain.GateTx, st domain.Approvals, itemID string) (string, error) {
	a, ok, err := tx.LastApproval(ctx, itemID)
	if err != nil || !ok || a.SHA != st.Lands() {
		return "", err
	}
	if r, _, err := tx.ReviewAt(ctx, itemID, a.SHA); err != nil || r.Verdict != domain.ReviewApprove {
		return "", err
	}
	return a.SHA, nil
}

// lands checks the commit a landing names against the item, in the
// transaction that acts on the answer.
func lands(ctx context.Context, tx domain.GateTx, it domain.Item, st domain.Approvals, sha string) error {
	gates, err := tx.GatesAt(ctx, it.ID, sha)
	if err != nil {
		return err
	}
	r, ok, err := tx.ReviewAt(ctx, it.ID, sha)
	if err != nil {
		return err
	}
	if err = st.Ended(sha); err != nil {
		return err
	}
	if err = domain.Landable(sha, domain.HeadOutcome(it.Checks, gates), len(gates) > 0, r, ok); err != nil {
		return err
	}
	if at, err := approved(ctx, tx, st, it.ID); err != nil {
		return err
	} else if at != sha {
		return fmt.Errorf("%w: another commit was approved after %.12s: approve it again to land it", domain.ErrItemConflict, sha)
	}
	return nil
}

// head reads the item's gated head and what its checks add up to there.
func head(ctx context.Context, tx domain.GateTx, it domain.Item) (sha string, out domain.GateOutcome, gated bool, err error) {
	sha, gated, err = tx.GatedHead(ctx, it.ID)
	if err != nil || !gated {
		return "", "", false, err
	}
	at, err := tx.GatesAt(ctx, it.ID, sha)
	return sha, domain.HeadOutcome(it.Checks, at), true, err
}

// Review stores a verdict on the item's gated head. An approving one takes
// an item in review to landing; any other state it is stored for keeps it.
// One that asks for changes also takes back the approval of an older head;
// the operator's ends every approval of the item, and leaves a journal line.
func (s Service) Review(ctx context.Context, by domain.Class, r domain.Review) (state domain.ItemState, moved bool, err error) {
	if !by.Allows(domain.CapGate) {
		return "", false, fmt.Errorf("%w: a verdict is not the %s's to post", domain.ErrItemForbidden, by)
	}
	named := r.By != ""
	if !named {
		r.By = string(by)
	}
	if err = r.Valid(); err != nil {
		return "", false, err
	}
	// The edge approves only under the operator's ok, read with the item below.
	underOK := r.Verdict == domain.ReviewApprove && by == domain.ClassEdge
	if r.Verdict == domain.ReviewApprove && !by.Allows(domain.CapApprove) && !underOK {
		return "", false, fmt.Errorf("%w: an approving verdict is not the %s's to post", domain.ErrItemForbidden, by)
	}
	if scanner.Suspicious(r.By) {
		return "", false, fmt.Errorf("%w: by looks like a secret", domain.ErrItemInvalid)
	}
	if scanner.Suspicious(r.Why) {
		return "", false, fmt.Errorf("%w: why looks like a secret", domain.ErrItemInvalid)
	}
	own := by.Allows(domain.CapApprove)
	r.At = s.now()
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, r.ItemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, r.ItemID)
		}
		if r.Seen > it.LastSeq {
			return fmt.Errorf("%w: seen: line %d is past the journal of %s", domain.ErrItemInvalid, r.Seen, r.ItemID)
		}
		holders, err := tx.ClaimHolders(ctx, r.ItemID)
		if err != nil {
			return err
		}
		// An earlier round's commits are in the head too.
		if slices.ContainsFunc(holders, func(h string) bool { return domain.SameReviewer(r.By, h) }) {
			return fmt.Errorf("%w: the reviewer holds the item's claim, or held one: a writer does not review its own head", domain.ErrItemForbidden)
		}
		if underOK {
			newest := ""
			if len(holders) > 0 {
				newest = holders[0]
			}
			if err = it.EdgeApproves(r, named, newest); err != nil {
				return err
			}
		}
		// Landing takes one too: a head gated after the approval needs its own.
		// Blocked takes the operator's no: what the lane asks him about is what he refuses.
		hisNo := own && r.Verdict == domain.ReviewChanges
		if it.State != domain.ItemReview && it.State != domain.ItemLanding && !(hisNo && it.State == domain.ItemBlocked) {
			if it.LandedSHA != "" {
				return fmt.Errorf("%w: a verdict does not apply to an item in %s: main holds it as %.12s, and only a revert on main undoes that", domain.ErrItemConflict, it.State, it.LandedSHA)
			}
			return fmt.Errorf("%w: a verdict does not apply to an item in %s", domain.ErrItemConflict, it.State)
		}
		st, err := stand(ctx, tx, r.ItemID)
		if err != nil {
			return err
		}
		first, newest, err := tx.GatePosts(ctx, r.ItemID, r.SHA)
		if err != nil {
			return err
		}
		var prev domain.Review
		if r.Verdict == domain.ReviewChanges {
			if prev, _, err = tx.ReviewAt(ctx, r.ItemID, r.SHA); err != nil {
				return err
			}
		}
		if prev.Verdict != domain.ReviewApprove {
			g, out, ok, err := head(ctx, tx, it)
			if err != nil {
				return err
			}
			if err = domain.Reviewed("the verdict", r.SHA, g, out, ok); err != nil {
				return err
			}
		}
		if r.Verdict == domain.ReviewApprove {
			if err = st.Approves(r.SHA, own, first, r.Seen); err != nil {
				return err
			}
		}
		if err = tx.RecordReview(ctx, r); err != nil {
			return err
		}
		// The journal keeps every approval and each of the operator's refusals: ApprovalsOf reads them there.
		was := it.State
		ev := domain.GateLand(r, by)
		if state = was; r.Verdict != domain.ReviewApprove {
			if !own {
				return nil
			}
			ev = domain.GateRefused(r, r.Why, newest, it.LandRetryAt)
		}
		if it, err = tx.Apply(ctx, ev); err != nil {
			return err
		}
		state, moved = it.State, was != it.State
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return state, moved, nil
}

// Landed takes the edge's proof that main holds sha as landed and closes
// the item: it needs every check green at sha, the newest verdict on sha
// approving it and no newer approval of another sha, whatever was gated after. The same proof posted again
// changes nothing.
func (s Service) Landed(ctx context.Context, by domain.Class, itemID, sha, landed, proof string) (state domain.ItemState, moved bool, err error) {
	if !by.Allows(domain.CapGate) {
		return "", false, fmt.Errorf("%w: a landing is not the %s's to post", domain.ErrItemForbidden, by)
	}
	if !domain.IsSHA(sha) || !domain.IsSHA(landed) {
		return "", false, fmt.Errorf("%w: head_sha and landed_sha: want 40 hex digits each", domain.ErrItemInvalid)
	}
	if !domain.IsLandProof(proof) {
		return "", false, fmt.Errorf("%w: proof: want %s or %s", domain.ErrItemInvalid, domain.ProofRemote, domain.ProofLocal)
	}
	at := s.now()
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, itemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, itemID)
		}
		if state = it.State; it.State == domain.ItemDone && it.LandedSHA == landed {
			return nil
		}
		if it.State != domain.ItemLanding {
			return fmt.Errorf("%w: a landing does not apply to an item in %s", domain.ErrItemConflict, it.State)
		}
		st, err := stand(ctx, tx, itemID)
		if err != nil {
			return err
		}
		// A claim was checked when it was given, and main moved on it since:
		// what was said after is too late. Without one the item answers now.
		if !st.Claimed(sha) {
			if err = lands(ctx, tx, it, st, sha); err != nil {
				return err
			}
		}
		for _, ev := range domain.GateLanded(itemID, sha, landed, proof, at) {
			if it, err = tx.Apply(ctx, ev); err != nil {
				return err
			}
		}
		// A dependency that lands frees the items waiting on it.
		if it, err = itemsvc.Settle(ctx, tx, it, at); err != nil {
			return err
		}
		state, moved = it.State, true
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return state, moved, nil
}

// Claim is asked right before main moves, with the commit it moves to: when
// that is what the item may land, it leaves a journal line and answers with
// its number. What is said of the item after that line is too late for main.
func (s Service) Claim(ctx context.Context, by domain.Class, itemID, sha string) (pos int64, err error) {
	if !by.Allows(domain.CapGate) {
		return 0, fmt.Errorf("%w: a landing is not the %s's to claim", domain.ErrItemForbidden, by)
	}
	if !domain.IsSHA(sha) {
		return 0, fmt.Errorf("%w: head_sha: want 40 hex digits", domain.ErrItemInvalid)
	}
	at := s.now()
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, itemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, itemID)
		}
		if it.State != domain.ItemLanding {
			return fmt.Errorf("%w: a landing does not apply to an item in %s", domain.ErrItemConflict, it.State)
		}
		st, err := stand(ctx, tx, itemID)
		if err != nil {
			return err
		}
		if err = lands(ctx, tx, it, st, sha); err != nil {
			return err
		}
		it, err = tx.Apply(ctx, domain.GateClaim(itemID, sha, at, it.LandRetryAt))
		pos = it.LastSeq
		return err
	})
	if err != nil {
		return 0, err
	}
	return pos, nil
}

// Live keeps what the edge found on the site of the send that carried an
// item. It moves nothing; the same verdict told again is not kept twice.
func (s Service) Live(ctx context.Context, by domain.Class, v domain.LiveVerdict) (state domain.ItemState, fresh bool, err error) {
	if !by.Allows(domain.CapGate) {
		return "", false, fmt.Errorf("%w: a verdict on the site is not the %s's to post", domain.ErrItemForbidden, by)
	}
	if err = v.Valid(); err != nil {
		return "", false, err
	}
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, v.ItemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, v.ItemID)
		}
		if err = it.TakesLive(); err != nil {
			return err
		}
		if now := s.now(); v.At.After(now) || v.At.IsZero() || it.LandedAt != nil && v.At.Before(*it.LandedAt) { // two clocks
			v.At = now
		}
		state = it.State
		last, ok, err := tx.LastLive(ctx, v.ItemID)
		if err != nil || ok && last.Same(v) {
			return err
		}
		fresh = true
		return tx.RecordLive(ctx, v)
	})
	if err != nil {
		return "", false, err
	}
	return state, fresh, nil
}

// redact replaces each line that looks like a credential.
func redact(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if out[i] = l; scanner.Suspicious(l) {
			out[i] = Redacted
		}
	}
	return out
}

// Record takes a run from a token of class by.
func (s Service) Record(ctx context.Context, by domain.Class, g domain.GateResult) (res Result, err error) {
	if !by.Allows(domain.CapGate) {
		return res, fmt.Errorf("%w: a gate result is not the %s's to post", domain.ErrItemForbidden, by)
	}
	g.At = s.now()
	g.Tail, g.Argv = redact(g.Tail), redact(g.Argv)
	err = s.Store.WriteGate(ctx, func(tx domain.GateTx) error {
		it, ok, err := tx.Get(ctx, g.ItemID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, g.ItemID)
		}
		if err = g.Valid(it); err != nil {
			return err
		}
		stored, fresh, err := tx.RecordGate(ctx, g)
		if err != nil {
			return err
		}
		res = Result{Outcome: stored.Outcome, Fresh: fresh, State: it.State}
		// The stored verdict decides, so a green posted before the claim
		// still moves the item when it is posted again.
		if stored.Outcome != domain.GateGreen || it.State != domain.ItemRunning {
			return nil
		}
		// M1: one green check is not a green head.
		at, err := tx.GatesAt(ctx, g.ItemID, g.SHA)
		if err != nil || domain.HeadOutcome(it.Checks, at) != domain.GateGreen {
			return err
		}
		if it, err = tx.Apply(ctx, domain.GateReview(g)); err != nil {
			return err
		}
		res.State, res.Moved = it.State, true
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}
