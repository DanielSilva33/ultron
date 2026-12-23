package gate

import (
	"context"
	"fmt"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// LandedLater closes an item whose approved head sha went into main under
// landed, a later commit of its branch. It asks of sha all that Landed asks;
// what landed brings beside it nobody gated, so the operator alone says it,
// with a reason for the journal.
func (s Service) LandedLater(ctx context.Context, by domain.Class, itemID, sha, landed, proof, reason string) (state domain.ItemState, moved bool, err error) {
	if by != domain.ClassOperator {
		return "", false, fmt.Errorf("%w: closing at a later commit is not the %s's to do", domain.ErrItemForbidden, by)
	}
	if !domain.IsSHA(sha) || !domain.IsSHA(landed) || !domain.IsLandProof(proof) {
		return "", false, fmt.Errorf("%w: want head_sha and landed_sha of 40 hex digits, and proof %s or %s", domain.ErrItemInvalid, domain.ProofRemote, domain.ProofLocal)
	}
	if reason = strings.TrimSpace(reason); scanner.Suspicious(reason) {
		return "", false, fmt.Errorf("%w: reason looks like a secret", domain.ErrItemInvalid)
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
		// No claim stands in for the rule here: this is said after the fact.
		if err = lands(ctx, tx, it, st, sha); err != nil {
			return err
		}
		if r, ok, err := tx.ReviewAt(ctx, itemID, landed); err != nil {
			return err
		} else if ok && r.Verdict == domain.ReviewChanges {
			return fmt.Errorf("%w: %.12s itself was sent back: approve it first", domain.ErrItemConflict, landed)
		}
		for _, ev := range domain.GateLandedLater(itemID, sha, landed, proof, reason, at) {
			if it, err = tx.Apply(ctx, ev); err != nil {
				return err
			}
		}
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
