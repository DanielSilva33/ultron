package domain

import (
	"context"
	"time"
)

const (
	// LeaseHold5h is the use of the 5-hour window from which agents are
	// told to save and stop.
	LeaseHold5h = 90.0
	// DefaultLeaseHold7d is the governor's default hold on the week.
	DefaultLeaseHold7d = 55.0
)

// LeaseCheck asks for the claims that ran out: running items whose last
// move is Lease or more before At. A Hold7d of 0 is no weekly hold.
type LeaseCheck struct {
	At             time.Time
	Lease          time.Duration
	Hold5h, Hold7d float64
	Limit          int
}

// Lapse is one claim that ran out and what the brain knows about it.
type Lapse struct {
	ItemID string
	// Live: a run of the item is running, or one was seen inside the last
	// lease, ended or not: what it handed back may still wait for its gate.
	// So is a gate verdict posted inside it.
	Live bool
	// LastRun is the status of the item's newest run seen since the claim.
	LastRun RunStatus
	// Held: a plan window was at its hold at some time inside the lease.
	Held bool
	// Lane: the newest claim is the lane's and the operator's ok on the item
	// still holds. The lane counts its own failures and reports no run. Any
	// client can take its name, so the ok, his alone and with an end, is what
	// bounds the claims that cost nothing.
	Lane bool
}

// LaneHolder is the name of a claim the lane makes for session id, which it
// does not carry whole: the brain takes a whole UUID for a secret.
func LaneHolder(id string) string { return "lane-" + id[:8] }

// LaneHolderPattern matches what LaneHolder makes, for the sweep's query.
const LaneHolderPattern = `^lane-[0-9a-f]{8}$`

// Verdict renews a claim that shows life and ends any other; pause says why
// ending it costs no attempt.
func (l Lapse) Verdict() (op ItemOp, pause string) {
	switch {
	case l.Live:
		return OpRenew, ""
	case l.Held, l.LastRun == RunLimitHit:
		return OpExpire, PauseQuota
	case l.LastRun == RunIdle, l.Lane:
		return OpExpire, PauseWaiting
	}
	return OpExpire, ""
}

// SweepTx is the item transaction plus what the sweep reads.
type SweepTx interface {
	ItemTx
	// Lapsed lists the claims c asks for, oldest move first.
	Lapsed(ctx context.Context, c LeaseCheck) ([]Lapse, error)
	// TransientDue lists the blocks code may lift whose run_after has passed.
	TransientDue(ctx context.Context, at time.Time, limit int) ([]string, error)
	// IdeasOver lists the planned ideas whose every card is closed.
	IdeasOver(ctx context.Context, limit int) ([]string, error)
}

// SweepResult names what one pass moved.
type SweepResult struct {
	Renewed, Paused, Expired, Blocked, Unblocked []string
	Closed                                       []string // ideas an older brain left open
	// Refused are lapsed claims the rules let nobody end: a row edited by
	// hand. They stay as they are, for `ultron doctor --items` to name.
	Refused []string
}

func (r SweepResult) Moved() int {
	return len(r.Renewed) + len(r.Paused) + len(r.Expired) + len(r.Blocked) + len(r.Unblocked) + len(r.Closed)
}
