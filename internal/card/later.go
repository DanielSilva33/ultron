package card

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// LandedUnder proves that r's main branch holds at, a later commit of the
// branch than head, and head with it: what Landed refuses, since at brings
// work no gate or review saw. That is the owner's to answer for, so a head
// Landed takes by itself is refused here.
func (r Repo) LandedUnder(ctx context.Context, head, at string) error {
	return r.prove(ctx, at, func(dir, tip string) error {
		main := r.Proof() + " " + r.Main
		on, err := isAncestor(ctx, dir, at, tip)
		if err != nil {
			return err
		}
		if !on {
			return fmt.Errorf("%w: %s at %.12s does not hold %.12s", ErrNotLanded, main, tip, at)
		}
		// Listed, not asked by name: git fails on a commit it does not have.
		under, err := proofGit(ctx, dir, "rev-list", at)
		if err != nil {
			return err
		}
		if !slices.Contains(lines(under), head) {
			return fmt.Errorf("%w: %.12s does not hold the approved head %.12s", ErrNotLanded, at, head)
		}
		switch by, err := landedAt(ctx, dir, head, tip); {
		case err == nil:
			return fmt.Errorf("%s holds the approved head %.12s itself, at %.12s: it lands without a later commit", main, head, by)
		case !errors.Is(err, ErrNotLanded):
			return err
		}
		return nil
	})
}
