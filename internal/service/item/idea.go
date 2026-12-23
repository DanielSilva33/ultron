package item

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Card is one card a planner made of an idea. After holds the places, from 1,
// of the cards before it in the same list that it waits for.
type Card struct {
	Title, Goal, Accept string
	Touches             []string
	Priority            int
	After               []int
}

// Plan is what became of an idea: cards to file, open items that already do
// a part of it, and what code sets on every card.
type Plan struct {
	ClaimGen int64
	Class    string
	Check    string
	Cards    []Card
	Existing []string
}

// Suggest files the operator's idea: ready at once, under his ok.
func (s Service) Suggest(ctx context.Context, channel, project, text string) (it domain.Item, err error) {
	text = strings.TrimSpace(text)
	title, priority := domain.IdeaTitle(text), 1
	d := domain.ItemData{Project: project, Kind: domain.ItemIdea, ItemFields: domain.ItemFields{Title: &title, Context: &text, Priority: &priority}}
	if text == "" {
		return it, fmt.Errorf("%w: an idea needs a text", domain.ErrItemInvalid)
	}
	if err = gate(d); err != nil {
		return it, err
	}
	if err = d.CheckKeys(""); err != nil {
		return it, err
	}
	at := s.now()
	until := at.Add(domain.IdeaGrant)
	err = s.Store.Write(ctx, func(tx domain.ItemTx) error {
		id, err := NextID(ctx, tx, project)
		if err != nil {
			return err
		}
		for _, ev := range []domain.ItemEvent{{Op: domain.OpAdd, Data: d}, {Op: domain.OpGrant, Data: domain.ItemData{LaneUntil: &until}}} {
			ev.ItemID, ev.By, ev.Channel, ev.At = id, domain.PrincipalOperator, channel, at
			if it, err = tx.Apply(ctx, ev); err != nil {
				return err
			}
		}
		it, err = Settle(ctx, tx, it, at)
		return err
	})
	if err != nil {
		return domain.Item{}, err
	}
	return it, nil
}

// PlanIdea files an idea's cards, all or none, and leaves the idea waiting
// for them. The text is a model's, so its trust is an agent's: only the ok is the operator's.
// When it names a card with no ok of its own, nothing is filed and he is asked.
func (s Service) PlanIdea(ctx context.Context, id string, p Plan) (it domain.Item, cards []domain.Item, err error) {
	if n := len(p.Cards); n > domain.IdeaCards || n+len(p.Existing) == 0 || len(p.Existing) > domain.IdeaCards {
		return it, nil, fmt.Errorf("%w: want 1 to %d cards", domain.ErrItemInvalid, domain.IdeaCards)
	}
	var ds []domain.ItemData
	for i, c := range p.Cards {
		for _, n := range c.After {
			if n < 1 || n > i {
				return it, nil, fmt.Errorf("%w: card %d waits on %d, which is not before it", domain.ErrItemInvalid, i+1, n)
			}
		}
		if strings.TrimSpace(c.Goal) == "" || strings.TrimSpace(c.Accept) == "" {
			return it, nil, fmt.Errorf("%w: card %d needs a goal and an accept", domain.ErrItemInvalid, i+1)
		}
		if c.Touches == nil {
			c.Touches = []string{}
		}
		d := domain.ItemData{Kind: domain.ItemTask, Parent: id, OriginTrust: domain.TrustAgent,
			ItemFields: domain.ItemFields{Title: &c.Title, Goal: &c.Goal, Accept: &c.Accept, Touches: &c.Touches, Priority: &c.Priority}}
		if err = gate(d); err != nil {
			return it, nil, err
		}
		ds = append(ds, d)
	}
	spec := domain.ItemFields{Class: &p.Class, Checks: &[]string{p.Check}}
	if err = gate(domain.ItemData{ItemFields: spec}); err != nil {
		return it, nil, err
	}
	at := s.now()
	err = s.Store.Write(ctx, func(tx domain.ItemTx) error {
		cards = nil
		idea, ok, err := tx.Get(ctx, id)
		switch {
		case err != nil:
			return err
		case !ok || idea.Kind != domain.ItemIdea:
			return fmt.Errorf("%w: no idea %s", domain.ErrItemNotFound, id)
		case idea.ClaimGen != p.ClaimGen || idea.State != domain.ItemRunning:
			return fmt.Errorf("%w: %s moved since it was read", domain.ErrItemConflict, id)
		case !idea.LaneLive(at):
			return fmt.Errorf("%w: the ok on %s ended", domain.ErrItemConflict, id)
		}
		ask, err := named(ctx, tx, idea, p.Existing, at)
		if err != nil {
			return err
		}
		brain := func(id string, op domain.ItemOp, d domain.ItemData) (domain.Item, error) {
			return tx.Apply(ctx, domain.ItemEvent{ItemID: id, Op: op, By: domain.PrincipalBrain, Channel: brainChannel, At: at, Data: d})
		}
		if len(ask) > 0 {
			it, err = brain(id, domain.OpBlock, domain.ItemData{BlockKind: domain.BlockNeedsInput, Reason: domain.IdeaAsk(ask)})
			return err
		}
		for i, d := range ds {
			d.Project = idea.Project
			deps := []string{}
			for _, n := range p.Cards[i].After {
				deps = append(deps, cards[n-1].ID)
			}
			d.Deps = &deps
			cid, err := NextID(ctx, tx, idea.Project)
			if err != nil {
				return err
			}
			if _, err = brain(cid, domain.OpPropose, d); err != nil {
				return fmt.Errorf("card %d: %w", i+1, err)
			}
			c, err := brain(cid, domain.OpAdopt, domain.ItemData{ItemFields: spec})
			if err == nil {
				c, err = Settle(ctx, tx, c, at)
			}
			if err != nil {
				return fmt.Errorf("card %d: %w", i+1, err)
			}
			cards = append(cards, c)
		}
		if it, err = brain(id, domain.OpPlan, domain.ItemData{ItemFields: domain.ItemFields{Deps: &p.Existing}}); err != nil {
			return err
		}
		done, moved, err := try(ctx, tx, id, domain.OpDone, at) // what it named may have landed meanwhile
		if moved {
			it = done
		}
		return err
	})
	if err != nil {
		return domain.Item{}, nil, err
	}
	return it, cards, nil
}

// named checks the open cards a plan names. The idea ends with them, so one
// that can never end is refused; ask are those that wait for the operator's ok.
func named(ctx context.Context, tx domain.ItemTx, idea domain.Item, ids []string, at time.Time) (ask []string, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	class, checks, _, err := tx.LastSpec(ctx, idea.Project)
	if err != nil {
		return nil, err
	}
	refuse := func(format string, a ...any) ([]string, error) {
		return nil, fmt.Errorf("%w: "+format, append([]any{domain.ErrItemInvalid}, a...)...)
	}
	for _, id := range ids {
		x, ok, err := tx.Get(ctx, id)
		switch {
		case err != nil:
			return nil, err
		case !ok || x.Project != idea.Project || x.Kind != domain.ItemTask:
			return refuse("%s is no task of %s", id, idea.Project)
		case closed(x):
			return refuse("%s is %s: name open cards only", id, x.State)
		}
		live, gap := hasOk(x, at), x.NamedGap(class, checks)
		if live { // only the operator's yes fills in a class and a check, and this one is not asked about
			gap = x.NamedGap("", nil)
		}
		if gap != "" {
			return refuse("%s needs %s: make a card for that part instead", id, gap)
		}
		for _, dep := range x.Deps {
			if d, _, err := tx.Get(ctx, dep); err != nil {
				return nil, err
			} else if d.State != domain.ItemDone && !hasOk(d, at) && !slices.Contains(ids, dep) {
				return refuse("%s waits for %s, which has no ok: name both, or make a card instead", id, dep)
			}
		}
		if live || slices.Contains(ask, id) {
			continue
		}
		if slices.Contains(domain.IdeaAsked(idea.BlockReason), id) {
			return refuse("he was asked about %s and did not say yes: make a card for that part instead", id)
		}
		ask = append(ask, id)
	}
	return ask, nil
}

func closed(it domain.Item) bool {
	return it.State == domain.ItemDone || it.State == domain.ItemDropped
}

func hasOk(it domain.Item, at time.Time) bool { return it.ApprovedAt != nil && it.LaneLive(at) }

// saidYes are the cards that the operator's answer d to the idea's question lets into it.
func saidYes(ctx context.Context, tx domain.ItemTx, id string, d domain.ItemData) ([]string, error) {
	if !domain.SaidYes(d.Answer) {
		return nil, nil
	}
	idea, _, err := tx.Get(ctx, id)
	if err != nil || idea.Kind != domain.ItemIdea || idea.State != domain.ItemBlocked {
		return nil, err
	}
	return domain.IdeaAsked(idea.BlockReason), nil
}

// letIn gives those cards the idea's ok. It is the operator's own move, on his channel.
func letIn(ctx context.Context, tx domain.ItemTx, idea domain.Item, ids []string, channel string, at time.Time) error {
	if len(ids) == 0 || !idea.LaneLive(at) {
		return nil
	}
	class, checks, _, err := tx.LastSpec(ctx, idea.Project)
	if err != nil {
		return err
	}
	for _, id := range ids {
		x, ok, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		// It may have moved since the operator was asked: the next plan is judged anew.
		if !ok || x.Project != idea.Project || x.Kind != domain.ItemTask || closed(x) || hasOk(x, at) || x.NamedGap(class, checks) != "" {
			continue
		}
		evs := []domain.ItemEvent{{Op: domain.OpGrant, Data: domain.ItemData{LaneUntil: idea.LaneUntil}}}
		if x.State == domain.ItemProposed {
			evs = append([]domain.ItemEvent{{Op: domain.OpApprove}}, evs...)
		}
		if x.Class == "" || len(x.Checks) == 0 {
			var f domain.ItemFields
			if x.Class == "" {
				f.Class = &class
			}
			if len(x.Checks) == 0 {
				f.Checks = &checks
			}
			evs = append([]domain.ItemEvent{{Op: domain.OpSet, Data: domain.ItemData{ItemFields: f}}}, evs...)
		}
		for _, ev := range evs {
			ev.ItemID, ev.By, ev.Channel, ev.At = id, domain.PrincipalOperator, channel, at
			if x, err = tx.Apply(ctx, ev); err != nil {
				return err
			}
		}
		if _, err = Settle(ctx, tx, x, at); err != nil {
			return err
		}
	}
	return nil
}

// adoptAgents gives a card that a session files for the idea it works on the
// idea's ok: run, who files it, is who claimed the idea. While the lane holds the idea only its planner makes cards.
func adoptAgents(ctx context.Context, tx domain.ItemTx, it domain.Item, run string, at time.Time) (domain.Item, error) {
	idea, ok, err := tx.Get(ctx, it.Parent)
	if err != nil || !ok || idea.Kind != domain.ItemIdea {
		return it, err
	}
	holder, err := tx.Holder(ctx, idea.ID)
	if err != nil || holder == "" || strings.HasPrefix(holder, "lane-") || domain.RunName(run) != domain.RunName(holder) {
		return it, err
	}
	d := domain.ItemData{}
	if class, checks, ok, err := tx.LastSpec(ctx, it.Project); err != nil {
		return it, err
	} else if ok {
		d.Class, d.Checks = &class, &checks
	}
	next, err := tx.Apply(ctx, domain.ItemEvent{ItemID: it.ID, Op: domain.OpAdopt, By: domain.PrincipalBrain, Channel: brainChannel, At: at, Data: d})
	if errors.Is(err, domain.ErrItemConflict) { // past the ok's bounds it is a proposal like any other
		return it, nil
	}
	return next, err
}

// closeIdeas moves the ideas that waited for it. One a session worked on is
// still in running: its first card that ends says that its cards are filed.
func closeIdeas(ctx context.Context, tx domain.ItemTx, id string, at time.Time) error {
	ideas, err := tx.Ideas(ctx, id)
	if err != nil {
		return err
	}
	for _, idea := range ideas {
		if idea.State == domain.ItemRunning {
			if _, _, err := try(ctx, tx, idea.ID, domain.OpPlan, at); err != nil {
				return err
			}
		}
		if _, _, err := try(ctx, tx, idea.ID, domain.OpDone, at); err != nil {
			return err
		}
	}
	return nil
}
