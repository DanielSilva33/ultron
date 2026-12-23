package domain

import (
	"context"
	"time"
)

// ItemFilter narrows a list. The zero value is the board: the live items in
// queue order, then the last ones completed.
type ItemFilter struct {
	Project string    // "" is every project
	State   ItemState // "" is every state but dropped
	Limit   int       // 0 is the store's cap; it counts every row of the page
}

// ItemPage is a list and whether rows were left out of it.
type ItemPage struct {
	Items []ItemView
	// More: rows of the state asked for, or live ones on the board, are past
	// the limit. MoreDone: the board leaves older done items out.
	More, MoreDone bool
}

// ItemQuestion is a needs_input block the operator has not answered.
type ItemQuestion struct {
	Seq  int64
	Text string
	At   time.Time
}

// ItemView is an item with what a read derives from other rows.
type ItemView struct {
	Item
	BodyOmitted  bool           // a list leaves the four sections empty
	WaitingOn    []string       // deps that are not done
	DroppedDeps  []string       // the ones of them that never will be
	Questions    []ItemQuestion // since the last unblock, while blocked
	Done, Total  int            // epics: task descendants that are not dropped
	Agent, RunID string         // its newest run; empty when none names it
	Tokens       int64          // of all its runs, every token class
	Live         *LiveVerdict   // the newest one; only a read of one item fills it
}

// ItemTx is one write transaction of the item store. The store serialises
// them, so what a transaction reads holds until it commits and item_event's
// seq is the commit order.
type ItemTx interface {
	// Apply runs Item.Apply on the stored row with the facts read here,
	// then journals ev and writes the row. A refusal writes nothing.
	Apply(ctx context.Context, ev ItemEvent) (Item, error)
	Get(ctx context.Context, id string) (Item, bool, error)
	// LastBlock is the journal line of the item's newest block, 0 for none.
	LastBlock(ctx context.Context, id string) (int64, error)
	// Dependents lists the waiting items (backlog, blocked) that depend on id.
	Dependents(ctx context.Context, id string) ([]Item, error)
	// Dedup finds the item a project already holds under an idempotency key.
	Dedup(ctx context.Context, project, key string) (Item, bool, error)
	// AgentProposals counts the agent proposals journaled: by run ever (0
	// for an empty run), by project and in all since a time.
	AgentProposals(ctx context.Context, project, run string, since time.Time) (perRun, perProject, all int, err error)
	// Ideas lists the ideas under work or planned that wait for the item id.
	Ideas(ctx context.Context, id string) ([]Item, error)
	// Holder is who claimed the item last, "" for nobody.
	Holder(ctx context.Context, id string) (string, error)
	// LastSpec is the class and the checks of the project's newest task that
	// the operator approved himself; ok is false without one.
	LastSpec(ctx context.Context, project string) (class string, checks []string, ok bool, err error)
	// NextNumber takes the next number of a project's generated ids.
	NextNumber(ctx context.Context, project string) (int64, error)
}
