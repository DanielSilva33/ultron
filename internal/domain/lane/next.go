// Package lane decides what the lane does next. It is pure: it reads no
// clock, no file and no brain, so every rule has a row in a truth table.
package lane

import (
	"fmt"
	"time"
)

type Kind string

const (
	Idle   Kind = "idle"
	Hold   Kind = "hold"   // wait: Until says how long when code knows
	Start  Kind = "start"  // a writer session
	Review Kind = "review" // a reviewer session

	Research Kind = "research" // a session that looks for sources on the web
	Links    Kind = "links"    // code opens every link it named

	Plan Kind = "plan" // a session that makes cards of an idea
	File Kind = "file" // code hands them to the brain

	Gate    Kind = "gate"    // take the head out of the clone and gate it
	Land    Kind = "land"    // an approved head goes to main
	Block   Kind = "block"   // ask the operator: BlockKind and Why
	Report  Kind = "report"  // post the changes verdict a reviewer reached
	Recover Kind = "recover" // a start has no exit: sweep first
	Stop    Kind = "stop"    // the lane stops itself until the operator resumes it
)

// Exit is how one session ended.
type Exit string

const (
	ExitDone        Exit = "done"
	ExitGateRed     Exit = "gate_red"
	ExitChanges     Exit = "changes"
	ExitBlocked     Exit = "blocked"
	ExitLimit       Exit = "limit"
	ExitTimeout     Exit = "timeout"
	ExitCrash       Exit = "crash"
	ExitRefused     Exit = "refused"
	ExitInterrupted Exit = "interrupted"
	ExitNoLogin     Exit = "no_login"    // the API refused the lane's login: no session can work
	ExitUnavailable Exit = "unavailable" // the API failed
	ExitConflict    Exit = "conflict"    // main moved and the head no longer goes with it, by a conflict or a red merge: back to its writer
	ExitNoLinks     Exit = "no_links"    // of a link check: none of what a research session named could be opened
)

// Exits is every exit, for tables.
var Exits = []Exit{ExitDone, ExitGateRed, ExitChanges, ExitBlocked, ExitLimit, ExitTimeout, ExitCrash, ExitRefused, ExitInterrupted, ExitNoLogin, ExitUnavailable, ExitConflict, ExitNoLinks}

// Counts says whether the exit is one of the attempts the breaker counts.
// A limit, a question, a refused start, an interruption, what the API did and
// a main that moved are not the worker's failure.
func (e Exit) Counts() bool {
	return e == ExitGateRed || e == ExitChanges || e == ExitTimeout || e == ExitCrash
}

// APIs says whether the API ended the session, not the worker.
func (e Exit) APIs() bool { return e == ExitLimit || e == ExitNoLogin || e == ExitUnavailable }

const (
	RoleWriter   = "writer"
	RoleReviewer = "reviewer"
	RoleResearch = "research"
	RolePlanner  = "planner"

	BlockNeedsInput = "needs_input"
	BlockCapability = "capability"

	StateReady   = "ready"
	StateRunning = "running"
	StateReview  = "review"
	StateLanding = "landing"

	VerdictApprove = "approve"
	VerdictChanges = "changes"
)

// Meter is the newest reading of the plan's two windows, in percent.
type Meter struct {
	FiveHour, SevenDay float64
	At                 time.Time // zero: never read
	Resets, Resets7d   time.Time // of each window, zero for unknown
}

// spare5h is how far under the 5h hold line no session starts any more.
const spare5h = 10

// Holds says whether the reading is over a line that keeps new sessions back.
func (m Meter) Holds(hold5h, hold7d float64) bool {
	return m.FiveHour >= hold5h-spare5h || m.SevenDay >= hold7d
}

// Item is one item of the project as the lane sees it.
type Item struct {
	ID, State string
	Ok        time.Time // the operator's ok holds until then; zero: none
	Mine      bool      // the lane holds the claim
	Lease     time.Time // the claim of a running item holds until then; zero: unknown
	Ends      bool      // the brain says when it ends the claim, so it will
	Idea      bool      // the operator's words: a planner's, not a writer's
	Wait      string    // why code keeps it back whatever its state
	Touches   []string  // the paths it says it changes: a claim, so it only orders

	Attempts, MaxAttempts int // sessions the breaker counts since the operator's last unblock
	Tokens, Budget        int64
	Last                  Exit   // its newest exit, "" before the first
	LastWhy               string // the question, or the failure

	Pending  bool   // a session said done and its head has no gate result yet
	Green    bool   // the gate is green at the head
	Verdict  string // at the head, as the board has it
	Judged   string // at the head, reached by a reviewer and not on the board yet
	Approved bool   // the board holds an approval to land

	NotRuns     int    // gates in a row that did not run, on one commit
	NotRunWhy   string // the newest one's reason
	Conflicts   int    // heads that went back because main moved, since the operator's last unblock
	ConflictWhy string // the newest one's reason
	Ended       int    // rounds that what was said of the item ended, since the operator's last unblock
	EndedWhy    string // the newest one's reason
	ReviewFails int    // reviewer sessions in a row with no verdict
	NotStarts   int    // starts in a row that failed before their session
	NotStartWhy string // the newest one's reason

	Sources Sources
}

// MaxNotRuns is how often in a row a gate or a landing may fail to run on one
// commit, and MaxNotStarts a start before its session, until the operator is asked: no
// attempt counts them. Backoff apart, that is two hours and a quarter, so a
// network that is down for a while asks him nothing.
const MaxNotRuns, MaxNotStarts = 6, 6

// MaxConflicts is how many heads of an item may go back because main moved
// until the operator is asked: no attempt counts them, and each costs a session.
const MaxConflicts = 5

// MaxEnded is how many rounds of an item, a hand-in, an approval or a landing,
// may end by what was said of it until the operator is asked: no attempt counts them.
const MaxEnded = 5

// WriterAsks starts every question of a writer's. The lane finds the operator's answer
// by the text it asked, and a writer can write that text: without this his yes
// to one would land a held path or install a package.
const WriterAsks = "the writer asks: "

// PlannerAsks starts every question about an idea.
const PlannerAsks = "the planner asks: "

// PlanTries is how many planner sessions an idea has until the operator is asked.
const PlanTries = 2

// Snapshot is everything Next may know.
type Snapshot struct {
	Project string // for the commands a Why names
	Now     time.Time
	Halt    bool
	Stopped string // the stop file's reason
	Open    bool   // the journal holds a start with no exit

	Agents, Cap    int
	Meter          Meter
	Hold5h, Hold7d float64       // the governor's hold lines, in percent
	Fresh          time.Duration // a reading older than this is no reading
	BlindStarts    int           // sessions started since the last reading
	LastStart      time.Time     // the newest of them

	Interrupted int       // in the last hour
	Cut         int       // sessions in a row that were interrupted, whenever
	CutWhy      string    // the newest one's reason
	DeadCrashes int       // sessions in a row that died, or were refused, at their start
	BlindLimits int       // sessions in a row the plan ended for a reason its two windows do not show
	PaidFails   int       // sessions in a row the plan or the API ended after they had worked
	Limited     time.Time // the newest session the plan's limit ended
	NoLogin     string    // what the API said when it refused the lane's login
	Unavailable time.Time // the newest session the API failed
	Outages     int       // sessions in a row it failed

	Items []Item // in board order
}

type Action struct {
	Kind      Kind
	Role      string
	Item      string
	Round     int // attempt n of MaxAttempts
	BlockKind string
	Until     time.Time
	Why       string
	Stops     string // of a Stop: its code
}

// The codes of the lane's own stops, one per cure.
const (
	StopInterrupted = "interrupted"
	StopDied        = "died"
	StopPlan        = "plan-refused"
	StopCut         = "cut-in-work"
	StopLogin       = "login-refused"
)

// Stops is every code, for tables.
var Stops = []string{StopInterrupted, StopDied, StopPlan, StopCut, StopLogin}

// A session needs leaseNeed of its claim, or it waits for the next one: the
// brain ends a claim within leaseSweep of its time, and nothing renews it.
const (
	leaseNeed  = 20 * time.Minute
	leaseSweep = 5 * time.Minute
)

// Backoff is how long the next try waits after n failures in a row: five
// minutes, twice that for each more, an hour at most.
func Backoff(n int) time.Duration {
	return min(5*time.Minute<<min(max(n-1, 0), 4), time.Hour)
}

// With no reading of the plan a session may still start, blindWait after the
// last one that gave none and blindMost times in a row: a session that works
// gives one in its first turn, and one that died may have used anything.
const (
	blindWait = time.Hour
	blindMost = 3
)

// DefaultAttempts is the breaker when the item names none.
const DefaultAttempts = 3

// Next is the lane's one decision. Work that needs no session (a gate, a
// landing, a question) goes first, in board order; then at most one session,
// and only through admit.
func Next(s Snapshot) Action {
	switch {
	case s.Open:
		return Action{Kind: Recover, Why: "a start has no exit in the journal"}
	case s.Stopped != "":
		return Action{Kind: Hold, Why: "stopped: " + s.Stopped}
	case s.Interrupted >= 3:
		return Action{Kind: Stop, Stops: StopInterrupted, Why: fmt.Sprintf("three sessions were interrupted within an hour: ultron lane resume %s to go on. The last one: %s", s.Project, s.CutWhy)}
	case s.Cut >= 3: // no attempt counts them, and each may have worked for an hour
		return Action{Kind: Stop, Stops: StopInterrupted, Why: fmt.Sprintf("three sessions in a row were interrupted: ultron lane resume %s to go on. The last one: %s", s.Project, s.CutWhy)}
	case s.DeadCrashes >= 2:
		return Action{Kind: Stop, Stops: StopDied, Why: fmt.Sprintf("two sessions in a row died before their first event, or were refused at it: ultron lane resume %s once the cause is gone", s.Project)}
	case s.BlindLimits >= 2:
		return Action{Kind: Stop, Stops: StopPlan, Why: fmt.Sprintf("the plan refused two sessions in a row and the usage it gave does not say why: ultron lane resume %s when it has room again", s.Project)}
	case s.PaidFails >= 3: // no attempt counts them, and a review starts over each time
		return Action{Kind: Stop, Stops: StopCut, Why: fmt.Sprintf("the plan or the API ended three sessions in a row in the middle of their work: ultron lane resume %s to go on", s.Project)}
	case s.NoLogin != "":
		return Action{Kind: Stop, Stops: StopLogin, Why: fmt.Sprintf("the API refuses the lane's login (pbpaste | ultron lane login, then ultron lane resume %s): %s", s.Project, s.NoLogin)}
	case s.Halt:
		return Action{Kind: Hold, Why: "halted"}
	}
	var held *Action
	steps := make([]Action, len(s.Items))
	for i, it := range s.Items {
		a := step(s.Now, it)
		steps[i] = a
		switch a.Kind {
		case Idle:
		case Hold:
			if held == nil {
				held = &a
			}
		case Start, Review, Research, Plan:
		default:
			return a
		}
	}
	if session := pick(s.Items, steps); session != nil {
		if why, until := admit(s); why != "" {
			return Action{Kind: Hold, Item: session.Item, Why: why, Until: until}
		}
		return *session
	}
	if held != nil {
		return *held
	}
	return Action{Kind: Idle}
}

func step(now time.Time, it Item) Action {
	a := Action{Item: it.ID}
	live := it.State == StateReady || it.Mine && (it.State == StateRunning || it.State == StateReview || it.State == StateLanding)
	if !live {
		return Action{Kind: Idle}
	}
	hold := func(why string) Action { a.Kind, a.Why = Hold, why; return a }
	if it.Wait != "" {
		return hold(it.Wait)
	}
	if !now.Before(it.Ok) {
		return hold("no ok of his on " + it.ID)
	}
	limit := it.MaxAttempts
	if limit <= 0 {
		limit = DefaultAttempts
	}
	if it.Idea {
		limit = min(limit, PlanTries)
	}
	// Every start of a session, a writer's or a reviewer's, asks this first.
	unable := func() bool {
		if it.NotStarts < MaxNotStarts {
			return false
		}
		a.Kind, a.BlockKind = Block, BlockNeedsInput
		a.Why = fmt.Sprintf("%d starts in a row failed before their session. Fix the cause, then ultron item unblock %s --answer TEXT. The last one: %s", it.NotStarts, it.ID, it.NotStartWhy)
		return true
	}
	ended := func() bool {
		if it.Ended < MaxEnded {
			return false
		}
		a.Kind, a.BlockKind = Block, BlockNeedsInput
		a.Why = fmt.Sprintf("%d times something said of it ended a hand-in, an approval or a landing. That cost no attempt, but mostly a session. ultron item unblock %s --answer TEXT to go on, best when no word of yours is still to come. The last one: %s", it.Ended, it.ID, it.EndedWhy)
		return true
	}
	writer := func() Action {
		switch {
		case it.Idea && it.Attempts >= limit:
			a.Kind, a.BlockKind = Block, BlockNeedsInput
			a.Why = fmt.Sprintf("%d planner sessions made no cards of it. Answer to try again, best with the idea in other words. The last one: %s", it.Attempts, it.LastWhy)
		case it.Attempts >= limit:
			a.Kind, a.BlockKind = Block, BlockCapability
			a.Why = fmt.Sprintf("%d attempts, the last ended %s: %s", it.Attempts, it.Last, it.LastWhy)
		case it.Conflicts >= MaxConflicts:
			a.Kind, a.BlockKind = Block, BlockNeedsInput
			a.Why = fmt.Sprintf("main moved under it %d times and its head no longer went with it. That cost no attempt, but each time a session. ultron item unblock %s --answer TEXT to go on, best when nothing else lands beside it. The last one: %s", it.Conflicts, it.ID, it.ConflictWhy)
		case ended():
		case it.Budget > 0 && it.Tokens > it.Budget:
			a.Kind, a.BlockKind = Block, BlockCapability
			a.Why = fmt.Sprintf("%d tokens spent, the budget is %d", it.Tokens, it.Budget)
		case unable():
		case it.Sources.first(limit, &a):
		case it.State == StateRunning && it.Ends && now.After(it.Lease):
			a.Kind, a.Why = Hold, "its claim ended at "+it.Lease.UTC().Format("15:04Z")+" and the brain has yet to take it back or renew it"
		case it.State == StateRunning && !it.Lease.IsZero() && now.After(it.Lease.Add(-leaseNeed)) && now.Before(it.Lease.Add(leaseSweep)):
			a.Kind, a.Until = Hold, it.Lease.Add(leaseSweep)
			a.Why = "its claim ends at " + it.Lease.UTC().Format("15:04Z") + ": the next session starts under a new one"
		case it.Sources.Need:
			a.Kind, a.Role, a.Round = Research, RoleResearch, it.Sources.Fails+1
		case it.Idea:
			a.Kind, a.Role, a.Round = Plan, RolePlanner, it.Attempts+1
		default:
			a.Kind, a.Role, a.Round = Start, RoleWriter, it.Attempts+1
		}
		return a
	}
	switch {
	case it.NotRuns >= MaxNotRuns:
		a.Kind, a.BlockKind = Block, BlockNeedsInput
		a.Why = fmt.Sprintf("the gate or the landing did not run %d times on one commit: %s. Fix the cause, then answer to try it again", it.NotRuns, it.NotRunWhy)
	case it.Pending && it.Idea:
		a.Kind = File
	case it.Last == ExitBlocked && it.Idea:
		a.Kind, a.BlockKind, a.Why = Block, BlockNeedsInput, PlannerAsks+it.LastWhy
	case it.Pending: // from ready too: a lease can run out before the gate
		a.Kind = Gate
	case it.Last == ExitBlocked: // in every state: the operator's answer resets it
		a.Kind, a.BlockKind, a.Why = Block, BlockNeedsInput, WriterAsks+it.LastWhy
	case it.State == StateReady || it.State == StateRunning:
		return writer()
	case it.State == StateLanding && it.Approved:
		a.Kind = Land
	case it.Verdict == VerdictChanges || !it.Green:
		return writer()
	case it.Verdict == VerdictApprove || it.Judged == VerdictApprove:
		a.Kind = Land
	case it.Judged == VerdictChanges:
		a.Kind = Report
	case it.ReviewFails >= limit:
		a.Kind, a.BlockKind = Block, BlockCapability
		a.Why = fmt.Sprintf("%d reviewer sessions ended with no verdict", it.ReviewFails)
	case unable(), ended():
	default:
		a.Kind, a.Role = Review, RoleReviewer
	}
	return a
}

// admit is the rule of every new session: why it must wait, "" when it may
// start. A reading over a line holds until its window resets, however old
// it is: use only grows. Else an old one is none, and the start is a blind one.
func admit(s Snapshot) (why string, until time.Time) {
	if s.Agents >= s.Cap {
		return fmt.Sprintf("%d agents live, the cap is %d", s.Agents, s.Cap), until
	}
	if at := s.Limited.Add(s.Fresh); s.Now.Before(at) && !s.Limited.IsZero() {
		return "the plan's limit ended a session", at
	}
	if at := s.Unavailable.Add(Backoff(s.Outages)); s.Now.Before(at) && !s.Unavailable.IsZero() {
		if s.Outages > 1 {
			return fmt.Sprintf("the API failed %d sessions in a row: the next one is at %s", s.Outages, at.UTC().Format("15:04Z")), at
		}
		return "the API failed a session", at
	}
	stale := s.Meter.At.IsZero() || s.Now.Sub(s.Meter.At) > s.Fresh
	over := func(used, line float64, resets time.Time) bool {
		return used >= line && (s.Now.Before(resets) || resets.IsZero() && !stale)
	}
	if over(s.Meter.SevenDay, s.Hold7d, s.Meter.Resets7d) {
		return fmt.Sprintf("7d at %.0f%%, the lane holds at %.0f%%", s.Meter.SevenDay, s.Hold7d), s.Meter.Resets7d
	}
	if over(s.Meter.FiveHour, s.Hold5h-spare5h, s.Meter.Resets) {
		return fmt.Sprintf("5h at %.0f%%, the lane holds at %.0f%%", s.Meter.FiveHour, s.Hold5h-spare5h), s.Meter.Resets
	}
	if stale && s.BlindStarts >= blindMost {
		return fmt.Sprintf("%d starts in a row gave no meter reading: ultron lane stop %s && ultron lane resume %s to go on, or any reading of the governor", s.BlindStarts, s.Project, s.Project), until
	}
	if at := s.LastStart.Add(blindWait); stale && s.BlindStarts > 0 && s.Now.Before(at) {
		return "no meter reading younger than " + s.Fresh.String() + ", and the last start gave none: the next one is at " + at.UTC().Format("15:04Z"), at
	}
	return "", until
}
