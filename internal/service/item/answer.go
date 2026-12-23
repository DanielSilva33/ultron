package item

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// webChannel is the channel journaled for what came from the owner's page.
const webChannel = "web"

// Answer lifts the block that waits on the owner, with his words. question
// is the line of the block he read: the answer to another one is refused.
func (s Service) Answer(ctx context.Context, id string, question int64, text string) (it domain.Item, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return it, fmt.Errorf("%w: an answer has at least one character", domain.ErrItemInvalid)
	}
	d := domain.ItemData{Answer: text}
	if err = gate(d); err != nil {
		return it, err
	}
	at := s.now()
	err = s.Store.Write(ctx, func(tx domain.ItemTx) error {
		cur, ok, err := tx.Get(ctx, id)
		switch {
		case err != nil:
			return err
		case !ok:
			return fmt.Errorf("%w: %s", domain.ErrItemNotFound, id)
		case cur.State != domain.ItemBlocked:
			return fmt.Errorf("%w: %s waits for no answer: it is %s", domain.ErrItemConflict, id, cur.State)
		case cur.BlockKind != domain.BlockNeedsInput && cur.BlockKind != domain.BlockApproval:
			return fmt.Errorf("%w: %s waits for no answer: its block is %s", domain.ErrItemConflict, id, cur.BlockKind)
		}
		newest, err := tx.LastBlock(ctx, id)
		if err != nil {
			return err
		}
		if newest != question {
			return fmt.Errorf("%w: %s asks something else by now (line %d): read it and answer again", domain.ErrItemStale, id, newest)
		}
		if it, err = answered(ctx, tx, domain.ItemEvent{ItemID: id, Op: domain.OpUnblock, By: domain.PrincipalOperator, Channel: webChannel, At: at, Data: d}); err != nil {
			return err
		}
		it, err = Settle(ctx, tx, it, at)
		return err
	})
	if err != nil {
		return domain.Item{}, err
	}
	return it, nil
}

// Presence is who read a project's board lately, by the name its client
// gave. It lives in memory: a brain that starts learns it at the next read.
type Presence struct {
	mu sync.Mutex
	at map[[2]string]time.Time
}

func (p *Presence) note(who, project string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at == nil {
		p.at = map[[2]string]time.Time{}
	}
	for k, t := range p.at { // a name anyone sends must not grow it for good
		if at.Sub(t) >= domain.NextWindow {
			delete(p.at, k)
		}
	}
	p.at[[2]string{who, project}] = at
}

func (p *Presence) seen(who, project string, at time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.at[[2]string{who, project}]
	return ok && at.Sub(t) < domain.NextWindow
}

// Here notes that the loop (domain.NextLane) or a session that waits
// (domain.NextSession) read project's board now.
func (s Service) Here(who, project string) {
	if s.Seen != nil && project != "" {
		s.Seen.note(who, project, s.now())
	}
}

// Next says who takes the item from here. The loop takes only what carries
// the owner's live ok.
func (s Service) Next(ctx context.Context, it domain.Item) (domain.ItemNext, error) {
	nobody := func(text string) (domain.ItemNext, error) {
		return domain.ItemNext{Who: domain.NextNobody, Text: text}, nil
	}
	switch it.State {
	case domain.ItemDone:
		return nobody("It is done.")
	case domain.ItemDropped:
		return nobody("It was dropped.")
	}
	now := s.now()
	loop := s.Seen != nil && s.Seen.seen(domain.NextLane, it.Project, now)
	if loop && it.LaneUntil != nil && now.Before(*it.LaneUntil) {
		text := "Ultron takes it up at its next free turn, unless a usage limit holds it."
		if it.State == domain.ItemBacklog {
			text = "Ultron takes it up once it is ready: something it needs is still open."
		}
		return domain.ItemNext{Who: domain.NextLane, Text: text}, nil
	}
	if s.Seen != nil && s.Seen.seen(domain.NextSession, it.Project, now) {
		return domain.ItemNext{Who: domain.NextSession, Text: "The open session was waiting for it and takes it up now."}, nil
	}
	session, err := s.Read.MainSeen(ctx, it.Project, now.Add(-domain.NextWindow))
	if err != nil {
		return domain.ItemNext{}, err
	}
	switch {
	case session:
		return domain.ItemNext{Who: domain.NextSession, Text: "A session is open, but it does not wait for this: it reads it in its next brief."}, nil
	case loop:
		return nobody(fmt.Sprintf("The loop of %s runs, but it takes only what has your ok: `ultron lane approve %s`.", it.Project, it.ID))
	}
	return nobody(fmt.Sprintf("Nobody is working on %s: start its loop with `ultron lane service start %s`, or open a session in the project.", it.Project, it.Project))
}

// Told lists what the owner answered or sent in project over the last day,
// after the journal line after, oldest first. head is the journal's last line
// when it was read.
func (s Service) Told(ctx context.Context, project string, after int64) (ts []domain.ItemTold, head int64, err error) {
	return s.Read.Told(ctx, project, s.now().Add(-domain.ToldWindow), after)
}
