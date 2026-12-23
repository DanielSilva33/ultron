// Package signal turns what code observed into proposed items. The
// rules and the fences are domain.SignalRules and SignalRule.Decide; this
// package reads their facts and writes what they decide, in one transaction
// with the count.
package signal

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
	WriteSignal(ctx context.Context, fn func(domain.SignalTx) error) error
}

type Service struct {
	Store Store
	Now   func() time.Time // nil: time.Now
}

// Result is what one observation did.
type Result struct {
	Count  int64
	ItemID string // the item the signal points at, "" when it never filed one
	Filed  bool   // this observation filed ItemID
	Held   string // why it filed nothing: a domain.Held* reason
}

// Report takes an observation from a token of class by.
func (s Service) Report(ctx context.Context, by domain.Class, o domain.SignalObs) (Result, error) {
	return s.observe(ctx, by, false, o)
}

// Raise takes an observation code made inside the brain. Nothing calls it
// yet: a red gate on main is its reporter's word (gate.Service.RecordMain).
func (s Service) Raise(ctx context.Context, o domain.SignalObs) (Result, error) {
	return s.observe(ctx, "", true, o)
}

func (s Service) observe(ctx context.Context, by domain.Class, inProcess bool, o domain.SignalObs) (res Result, err error) {
	rule, err := o.Check(by, inProcess)
	if err != nil {
		return res, err
	}
	// An id is not text, and still a place a token could be pasted into.
	o.Evidence = slices.Clone(o.Evidence)
	for i, e := range o.Evidence {
		e = domain.RunName(e)
		o.Evidence[i] = e
		if scanner.Suspicious(e) {
			return res, fmt.Errorf("%w: an evidence id looks like a secret", domain.ErrSignalInvalid)
		}
	}
	trust := domain.TrustCode
	if !inProcess {
		trust = string(by)
	}
	at := time.Now()
	if s.Now != nil {
		at = s.Now()
	}
	at = at.UTC().Truncate(time.Microsecond)
	err = s.Store.WriteSignal(ctx, func(tx domain.SignalTx) error {
		// A report names its project; one with no session and no work is an invented slug.
		if !inProcess {
			if ok, err := tx.ProjectKnown(ctx, o.Project); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("%w: project %q is not known", domain.ErrSignalInvalid, o.Project)
			}
		}
		if o.Over {
			res, err = over(ctx, tx, at, o)
			return err
		}
		res, err = Observe(ctx, tx, rule, trust, at, o)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// Observe counts o and files what its rule decides, in the caller's
// transaction. o passed Check; trust is that of whoever saw it.
func Observe(ctx context.Context, tx domain.SignalTx, rule domain.SignalRule, trust string, at time.Time, o domain.SignalObs) (res Result, err error) {
	sig, err := tx.Observe(ctx, o, trust, at)
	if err != nil {
		return res, err
	}
	return decide(ctx, tx, rule, sig, at, o)
}

// over closes the item of a signal that passed, unless somebody works on it.
// The next observation then files a new one, after a drop of his too.
func over(ctx context.Context, tx domain.SignalTx, at time.Time, o domain.SignalObs) (res Result, err error) {
	sig, ok, err := tx.SignalAt(ctx, o)
	if err != nil || !ok || sig.ItemID == "" {
		return Result{Count: sig.Count}, err
	}
	res = Result{Count: sig.Count, ItemID: sig.ItemID}
	it, _, err := tx.Get(ctx, sig.ItemID)
	if err != nil {
		return res, err
	}
	if it.State.Untouched() {
		ev := domain.SignalEvent(it.ID, domain.ItemData{Reason: "it passed by itself"}, at)
		ev.Op = domain.OpDrop
		if it, err = tx.Apply(ctx, ev); err != nil {
			return res, err
		}
		if _, err = itemsvc.Settle(ctx, tx, it, at); err != nil {
			return res, err
		}
	}
	return res, tx.Release(ctx, o)
}

// Again decides once more on o, which was counted before, when it filed
// nothing for want of room. nil: there is nothing to decide.
func Again(ctx context.Context, tx domain.SignalTx, rule domain.SignalRule, at time.Time, o domain.SignalObs) (*Result, error) {
	sig, ok, err := tx.SignalAt(ctx, o)
	if err != nil || !ok || !sig.Waits(o) {
		return nil, err
	}
	res, err := decide(ctx, tx, rule, sig, at, o)
	return &res, err
}

func decide(ctx context.Context, tx domain.SignalTx, rule domain.SignalRule, sig domain.Signal, at time.Time, o domain.SignalObs) (res Result, err error) {
	var f domain.SignalFacts
	if sig.ItemID != "" {
		cur, _, err := tx.Get(ctx, sig.ItemID)
		if err != nil {
			return res, err
		}
		f.ItemState = cur.State
	}
	if f.OpenFiled, err = tx.OpenFiled(ctx, o.Project); err != nil {
		return res, err
	}
	if f.RuleOff, f.Landed, f.Of, err = tx.RuleRecord(ctx, o.Kind); err != nil {
		return res, err
	}
	if sig.OriginTrust == domain.TrustAgent || sig.OriginTrust == domain.TrustEdge {
		day := at.Truncate(24 * time.Hour)
		var perProject, all int
		if sig.OriginTrust == domain.TrustEdge {
			perProject, all, err = tx.EdgeProposals(ctx, o.Project, day)
		} else {
			_, perProject, all, err = tx.AgentProposals(ctx, o.Project, "", day)
		}
		if err != nil {
			return res, err
		}
		f.QuotaSpent = perProject >= domain.ProposalsPerProjectDay || all >= domain.ProposalsPerClassDay
	}
	sig.Reason = o.Reason
	file, held, kill := rule.Decide(sig, f)
	res = Result{Count: sig.Count, ItemID: sig.ItemID, Held: held}
	if kill {
		nth, err := tx.RuleOff(ctx, o.Kind, f.Landed, f.Of, at)
		if err != nil {
			return res, err
		}
		if _, err = propose(ctx, tx, rule.RuleOffNotice(o.Project, f.Landed, f.Of, nth), at); err != nil {
			return res, err
		}
	}
	if !file {
		return res, tx.Bind(ctx, sig, "", held)
	}
	prior := ""
	if f.ItemState == domain.ItemDone {
		prior = sig.ItemID
	}
	it, err := propose(ctx, tx, rule.Proposal(sig, prior), at)
	if err != nil {
		return res, err
	}
	res.ItemID, res.Filed = it.ID, true
	return res, tx.Bind(ctx, sig, it.ID, "")
}

// propose files d as the brain. A key the project already holds is that
// item: nothing is filed twice.
func propose(ctx context.Context, tx domain.SignalTx, d domain.ItemData, at time.Time) (domain.Item, error) {
	if prev, ok, err := tx.Dedup(ctx, d.Project, d.DedupKey); err != nil || ok {
		return prev, err
	}
	id, err := itemsvc.NextID(ctx, tx, d.Project)
	if err != nil {
		return domain.Item{}, err
	}
	return tx.Apply(ctx, domain.SignalEvent(id, d, at))
}
