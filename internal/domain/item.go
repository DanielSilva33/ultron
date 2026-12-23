package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/ident"
)

// The work item. An item changes only through Item.Apply: the
// service calls it before it writes, ReplayItems calls it again over the
// journal, so a rule holds on both paths.

type ItemState string

const (
	ItemProposed ItemState = "proposed"
	ItemBacklog  ItemState = "backlog"
	ItemReady    ItemState = "ready"
	ItemRunning  ItemState = "running"
	ItemReview   ItemState = "review"
	ItemLanding  ItemState = "landing"
	ItemWatching ItemState = "watching"
	ItemDone     ItemState = "done"
	ItemBlocked  ItemState = "blocked"
	ItemDropped  ItemState = "dropped"
)

// ItemStates lists every state, in board order.
var ItemStates = []ItemState{ItemProposed, ItemBacklog, ItemReady, ItemRunning, ItemReview,
	ItemLanding, ItemWatching, ItemDone, ItemBlocked, ItemDropped}

// Column folds the ten states into the board's six.
func (s ItemState) Column() string {
	switch s {
	case ItemProposed, ItemBacklog:
		return "backlog"
	case ItemReview, ItemLanding, ItemWatching:
		return "review"
	case ItemDropped:
		return ""
	}
	return string(s)
}

// Principal is who moves an item. The brain is code inside the process: no
// token maps to it.
type Principal string

const (
	PrincipalOperator Principal = Principal(ClassOperator)
	PrincipalAgent    Principal = Principal(ClassAgent)
	PrincipalBrain    Principal = "brain"
)

var Principals = []Principal{PrincipalOperator, PrincipalAgent, PrincipalBrain}

// PrincipalOf maps a token class to its principal; the edge has none.
func PrincipalOf(c Class) (Principal, bool) {
	switch c {
	case ClassOperator:
		return PrincipalOperator, true
	case ClassAgent:
		return PrincipalAgent, true
	}
	return "", false
}

type ItemOp string

const (
	OpAdd     ItemOp = "add"     // operator: create in backlog
	OpPropose ItemOp = "propose" // anyone: create in proposed
	OpApprove ItemOp = "approve" // proposed → backlog
	OpReady   ItemOp = "ready"   // backlog → ready
	OpClaim   ItemOp = "claim"   // ready → running
	OpReview  ItemOp = "review"  // running → review
	OpLand    ItemOp = "land"    // review → landing
	OpWatch   ItemOp = "watch"   // landing → watching, with the merge proof
	OpDone    ItemOp = "done"    // watching → done
	OpBlock   ItemOp = "block"
	OpUnblock ItemOp = "unblock" // blocked → where it was (Item.unblocked)
	OpDrop    ItemOp = "drop"
	OpSet     ItemOp = "set"    // spec and authority fields
	OpGit     ItemOp = "git"    // branch, worktree, PR: read from git by code
	OpRenew   ItemOp = "renew"  // a live run works the item past its lease
	OpExpire  ItemOp = "expire" // running → ready, or blocked at max_attempts: the lease ran out
	OpGrant   ItemOp = "grant"  // the operator's ok: the lane may approve the item until lane_until
	OpRevoke  ItemOp = "revoke" // takes the ok back
	OpAdopt   ItemOp = "adopt"  // proposed → backlog: a card of an idea under work gets the idea's ok
	OpPlan    ItemOp = "plan"   // an idea, running → watching: its cards are filed
)

var ItemOps = []ItemOp{OpAdd, OpPropose, OpApprove, OpReady, OpClaim, OpReview, OpLand, OpWatch,
	OpDone, OpBlock, OpUnblock, OpDrop, OpSet, OpGit, OpRenew, OpExpire, OpGrant, OpRevoke, OpAdopt, OpPlan}

const (
	ItemTask = "task"
	ItemEpic = "epic"
	ItemIdea = "idea" // the operator's words, which a planner turns into cards

	BlockDependency = "dependency"
	BlockNeedsInput = "needs_input"
	BlockCapability = "capability"
	BlockTransient  = "transient"
	BlockApproval   = "approval"

	TrustOperator = string(ClassOperator)
	TrustAgent    = string(ClassAgent)
	TrustEdge     = string(ClassEdge)
	TrustCode     = "code"

	// A second block of the same kind in a row is the operator's to lift.
	BlockRepeat = 2

	// DefaultItemLease is how long a claim holds with no sign of life: a
	// move, a run seen, a gate verdict. MinItemLease is the floor the config and the journal both keep.
	DefaultItemLease = 45 * time.Minute
	MinItemLease     = time.Minute
	MaxItemLease     = 7 * 24 * time.Hour

	// MaxLaneGrant is how far ahead one ok reaches.
	MaxLaneGrant = 14 * 24 * time.Hour

	// Why a lease that ran out costs no attempt.
	PauseQuota   = "quota"   // the run hit a usage limit
	PauseWaiting = "waiting" // the session waits for a human, or the lane for the plan or the API
)

var (
	ErrItemForbidden = errors.New("item: forbidden") // the principal may never do this
	ErrItemConflict  = errors.New("item: conflict")  // not from this state, or a condition fails
	ErrItemInvalid   = errors.New("item: invalid")   // a malformed field
	ErrItemNotFound  = errors.New("item: not found")
	ErrItemBusy      = errors.New("item: busy")         // another writer holds the store
	ErrItemQuota     = errors.New("item: rate limited") // an agent filed too many
)

var (
	created = []ItemState{""}
	open    = []ItemState{ItemBacklog, ItemReady, ItemRunning, ItemReview, ItemLanding, ItemWatching}
	// Reached only with the operator's approval and a whole spec.
	itemWorked = []ItemState{ItemReady, ItemRunning, ItemReview, ItemLanding, ItemWatching, ItemDone}
	alive      = []ItemState{ItemProposed, ItemBacklog, ItemReady, ItemRunning, ItemReview, ItemLanding, ItemWatching, ItemBlocked}
)

// itemRule is one row of "who may move what": the target state ("" keeps
// the current one; Apply picks an unblock's, from the item) and, per principal, the states it may act from.
type itemRule struct {
	to  ItemState
	who map[Principal][]ItemState
}

var itemRules = map[ItemOp]itemRule{
	OpAdd:     {ItemBacklog, map[Principal][]ItemState{PrincipalOperator: created}},
	OpPropose: {ItemProposed, map[Principal][]ItemState{PrincipalOperator: created, PrincipalAgent: created, PrincipalBrain: created}},
	// Only the operator approves; the card of an idea he sent is adopted instead.
	OpApprove: {ItemBacklog, map[Principal][]ItemState{PrincipalOperator: {ItemProposed}}},
	OpReady:   {ItemReady, map[Principal][]ItemState{PrincipalBrain: {ItemBacklog}}},
	// Nobody drags a card into running: a worker claims it.
	OpClaim:  {ItemRunning, map[Principal][]ItemState{PrincipalAgent: {ItemReady}, PrincipalBrain: {ItemReady}}},
	OpReview: {ItemReview, map[Principal][]ItemState{PrincipalBrain: {ItemRunning}}},
	// From landing: a newer head was approved under the operator's ok.
	OpLand:    {ItemLanding, map[Principal][]ItemState{PrincipalBrain: {ItemReview, ItemLanding}}},
	OpWatch:   {ItemWatching, map[Principal][]ItemState{PrincipalBrain: {ItemLanding}, PrincipalOperator: {ItemLanding}}},
	OpDone:    {ItemDone, map[Principal][]ItemState{PrincipalBrain: {ItemWatching}}},
	OpBlock:   {ItemBlocked, map[Principal][]ItemState{PrincipalAgent: {ItemRunning, ItemReview, ItemLanding}, PrincipalBrain: open, PrincipalOperator: open}},
	OpUnblock: {"", map[Principal][]ItemState{PrincipalOperator: {ItemBlocked}, PrincipalBrain: {ItemBlocked}}},
	OpDrop:    {ItemDropped, map[Principal][]ItemState{PrincipalOperator: alive, PrincipalBrain: {ItemProposed, ItemBacklog, ItemReady}}},
	OpSet:     {"", map[Principal][]ItemState{PrincipalOperator: alive}},
	// In blocked, the operator's request for changes: the question stays his to answer.
	OpGit:    {"", map[Principal][]ItemState{PrincipalBrain: {ItemRunning, ItemReview, ItemLanding, ItemWatching, ItemBlocked}}},
	OpRenew:  {"", map[Principal][]ItemState{PrincipalBrain: {ItemRunning}}},
	OpExpire: {ItemReady, map[Principal][]ItemState{PrincipalBrain: {ItemRunning}}},
	OpGrant:  {"", map[Principal][]ItemState{PrincipalOperator: alive}},
	OpRevoke: {"", map[Principal][]ItemState{PrincipalOperator: alive}},
	OpAdopt:  {ItemBacklog, map[Principal][]ItemState{PrincipalBrain: {ItemProposed}}},
	OpPlan:   {ItemWatching, map[Principal][]ItemState{PrincipalBrain: {ItemRunning}}},
}

// ItemMove is the transition table: the state op leaves an item in when by
// applies it from from ("" for an item that does not exist yet).
func ItemMove(op ItemOp, by Principal, from ItemState) (ItemState, error) {
	r, ok := itemRules[op]
	if !ok {
		return "", fmt.Errorf("%w: unknown op %q", ErrItemInvalid, op)
	}
	states, ok := r.who[by]
	if !ok {
		return "", fmt.Errorf("%w: %s is not the %s's to do", ErrItemForbidden, op, or(string(by), "caller"))
	}
	if !slices.Contains(states, from) {
		if from == "" {
			return "", fmt.Errorf("%w: %s needs an existing item", ErrItemConflict, op)
		}
		return "", fmt.Errorf("%w: %s does not apply to an item in %s", ErrItemConflict, op, from)
	}
	if r.to == "" {
		return from, nil
	}
	return r.to, nil
}

type ItemSource struct {
	Kind       string `json:"kind"`
	ExternalID string `json:"external_id"`
	URL        string `json:"url"`
}

// ItemFields are the fields a create or a set may carry; nil leaves one
// alone.
type ItemFields struct {
	Title        *string     `json:"title,omitempty"`
	Goal         *string     `json:"goal,omitempty"`
	Context      *string     `json:"context,omitempty"`
	Accept       *string     `json:"accept,omitempty"`
	OutOfScope   *string     `json:"out_of_scope,omitempty"`
	Priority     *int        `json:"priority,omitempty"`
	Order        *int        `json:"order,omitempty"`
	Deps         *[]string   `json:"deps,omitempty"`
	Touches      *[]string   `json:"touches,omitempty"`
	Source       *ItemSource `json:"source,omitempty"`
	SpecRef      *string     `json:"spec_ref,omitempty"`
	Class        *string     `json:"class,omitempty"`
	Checks       *[]string   `json:"checks,omitempty"`
	MaxAttempts  *int        `json:"max_attempts,omitempty"`
	BudgetTokens *int64      `json:"budget_tokens,omitempty"`
}

// ItemData is an event's payload, as journaled.
type ItemData struct {
	ItemFields
	// add, propose
	Project  string `json:"project,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Parent   string `json:"parent,omitempty"`
	DedupKey string `json:"dedup_key,omitempty"`
	// the caller's claim of the run a proposal comes from
	Run string `json:"run,omitempty"`
	// propose by the brain: the trust of the signal behind the item
	OriginTrust string `json:"origin_trust,omitempty"`
	// claim, block: the generation the caller read; claim: who holds it
	ClaimGen *int64 `json:"claim_gen,omitempty"`
	Holder   string `json:"holder,omitempty"`
	// block; a needs_input block's reason is the question
	BlockKind string     `json:"block_kind,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	RunAfter  *time.Time `json:"run_after,omitempty"`
	// renew, expire: the lease the brain applied; expire: why it costs no attempt
	LeaseS int64  `json:"lease_s,omitempty"`
	Pause  string `json:"pause,omitempty"`
	// unblock
	Answer string `json:"answer,omitempty"`
	// proofs the brain read: the gated head, the reviewing run, the merge
	HeadSHA   string `json:"head_sha,omitempty"`
	ReviewRun string `json:"review_run,omitempty"`
	// land: "edge" when the approval came under the operator's ok
	ReviewClass string `json:"review_class,omitempty"`
	// Seen: the journal line an approval's reviewer read the item at, 0 when it does not say.
	Seen int64 `json:"seen,omitempty"`
	// Of the two git lines Approvals reads: the operator's refusal (its words are Reason)
	// with the gate posts the brain had by then, and a landing's claim.
	RefusedSHA string `json:"refused_sha,omitempty"`
	GateSeen   int64  `json:"gate_seen,omitempty"`
	LandClaim  string `json:"land_claim,omitempty"`
	LandedSHA  string `json:"landed_sha,omitempty"`
	LandProof  string `json:"land_proof,omitempty"` // where main was read: ProofRemote or ProofLocal
	// git
	Branch      *string    `json:"branch,omitempty"`
	Base        *string    `json:"base,omitempty"`
	Worktree    *string    `json:"worktree,omitempty"`
	PRURL       *string    `json:"pr_url,omitempty"`
	LandAttempt bool       `json:"land_attempt,omitempty"`
	LandRetryAt *time.Time `json:"land_retry_at,omitempty"`
	// grant
	LaneUntil *time.Time `json:"lane_until,omitempty"`
}

type ItemEvent struct {
	Seq     int64
	ItemID  string
	Op      ItemOp
	By      Principal
	Channel string
	At      time.Time
	Data    ItemData
}

// ItemFacts is what a move needs to know about other rows.
type ItemFacts struct {
	DepsDone   bool   // every one of DepsAfter exists and is done
	DepsIssue  string // why the deps ev carries can never all be done, "" when they can
	ParentKind string // kind of Data.Parent, "" when it does not exist
	Idea       *Item  // adopt: the card's parent, nil when that is no idea
	Cards      int    // adopt: the cards under the idea's ok; plan, done: what the idea waited for in all
	OpenCards  int    // done of an idea: those neither done nor dropped
}

type Item struct {
	ID, Project, Kind, Parent, Title  string
	Goal, Context, Accept, OutOfScope string
	State                             ItemState
	Priority, Order                   int
	Deps, Touches, Checks             []string
	Source                            *ItemSource
	OriginTrust, Class, SpecRef       string
	MaxAttempts                       int
	Attempts                          int // leases that ran out since the operator last unblocked it
	BudgetTokens                      *int64
	ClaimGen                          int64
	BlockKind, BlockReason            string
	BlockCount                        int
	BlockFrom                         ItemState  // the state the last block found
	ApprovedAt                        *time.Time // the operator's add or approve
	RunAfter                          *time.Time
	Branch, Base, Worktree, PRURL     string
	LandedSHA                         string
	LandedAt, LandRetryAt             *time.Time
	LandAttempts                      int
	LaneUntil                         *time.Time // the operator's ok for the lane, nil when there is none
	LaneBy                            string     // who gave it
	DedupKey                          string
	CreatedAt, UpdatedAt              time.Time
	LastSeq                           int64
}

const (
	itemTitleMax   = 160
	itemSectionMax = 4000
	itemListMax    = 64
	itemLineMax    = 500
)

var (
	checkNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	itemClassRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	itemSlugRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	shaRE       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	channelRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)
)

func itemInvalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrItemInvalid}, a...)...)
}

func itemConflict(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrItemConflict}, a...)...)
}

// line: one line of printable text, at most max runes.
func line(name, s string, max int) error {
	if n := len([]rune(s)); n > max {
		return itemInvalid("%s is over %d characters: it has %d", name, max, n)
	}
	if !safeText(s, false) {
		return itemInvalid("%s holds a control or invisible character", name)
	}
	return nil
}

// kept is a text read without the space around it: measured so, but checked
// as it was sent, for the journal keeps that.
func kept(name, s string, max int, multi bool) error {
	if n := len([]rune(strings.TrimSpace(s))); n > max {
		return itemInvalid("%s is over %d characters: it has %d", name, max, n)
	}
	if n := len([]rune(s)); n > max+itemLineMax { // and so is the space it was sent with
		return itemInvalid("%s is over %d characters: it has %d with the space around it", name, max, n)
	}
	if !safeText(s, multi) {
		return itemInvalid("%s holds a control or invisible character", name)
	}
	return nil
}

// Apply returns the item after ev, or why ev is refused. The zero Item is
// "does not exist yet". ev.At is the clock: a replay reads the same one.
func (it Item) Apply(ev ItemEvent, f ItemFacts) (Item, error) {
	to, err := ItemMove(ev.Op, ev.By, it.State)
	if err != nil {
		return it, err
	}
	if !channelRE.MatchString(ev.Channel) {
		return it, itemInvalid("channel %q", ev.Channel)
	}
	d := ev.Data
	if it.Kind == ItemEpic && !slices.Contains([]ItemOp{OpApprove, OpSet, OpDrop}, ev.Op) {
		return it, itemConflict("an epic is never run: its progress is its children's")
	}
	if err = it.ideaTakes(ev.Op); err != nil {
		return it, err
	}
	switch ev.Op {
	case OpAdd, OpPropose:
		if it, err = it.create(ev, f); err != nil {
			return Item{}, err
		}
		if ev.Op == OpAdd {
			it.approve(ev)
		}
	case OpApprove:
		it.approve(ev)
	case OpSet:
		whole := it.specGap() == ""
		it.ClaimGen++ // whoever read the old spec has not read this one
		if err = it.set(d.ItemFields); err != nil {
			return it, err
		}
		// Past backlog nothing re-checks the spec: a set may not undo it.
		if gap := it.specGap(); whole && gap != "" && it.State != ItemProposed && it.State != ItemBacklog {
			return it, itemConflict("set may not strip %s from an item in %s", gap, it.State)
		}
		// ready means its deps are done: a set that opens one sends the
		// item back to backlog, where code promotes it when the dep lands.
		if it.State == ItemReady && !f.DepsDone {
			to = ItemBacklog
		}
	case OpReady:
		switch {
		case it.workGap() != "":
			return it, itemConflict("ready needs %s", it.workGap())
		case !f.DepsDone:
			return it, itemConflict("ready waits on a dependency")
		}
	case OpClaim:
		if d.ClaimGen == nil || *d.ClaimGen != it.ClaimGen {
			return it, itemConflict("claim lost: the item moved since it was read")
		}
		if err = line("holder", d.Holder, 128); err != nil {
			return it, err
		}
		it.ClaimGen++
	case OpReview:
		if !shaRE.MatchString(d.HeadSHA) {
			return it, itemConflict("review needs the gated head sha")
		}
	case OpLand:
		if !shaRE.MatchString(d.HeadSHA) || d.ReviewRun == "" {
			return it, itemConflict("landing needs an approving run bound to the head sha")
		}
		if err = line("review_run", d.ReviewRun, 128); err != nil {
			return it, err
		}
		if d.ReviewClass != "" && !it.LaneLive(ev.At) {
			return it, itemConflict("landing on an approval from the edge needs the operator's live ok")
		}
	case OpWatch:
		if !shaRE.MatchString(d.LandedSHA) {
			return it, itemConflict("watching needs the merge proof: the landed sha")
		}
		if !IsLandProof(d.LandProof) {
			return it, itemConflict("watching needs where main was read: %s or %s", ProofRemote, ProofLocal)
		}
		if err = landedBy(ev); err != nil {
			return it, err
		}
		at := ev.At
		it.LandedSHA, it.LandedAt = d.LandedSHA, &at
	case OpAdopt:
		if err = it.adopt(ev, f); err != nil {
			return it, err
		}
	case OpPlan:
		if d.Deps != nil {
			if err = it.set(ItemFields{Deps: d.Deps}); err != nil {
				return it, err
			}
		}
		if f.Cards == 0 {
			return it, itemConflict("an idea is planned once it has a card")
		}
	case OpDone:
		if it.Kind == ItemIdea {
			if f.Cards == 0 || f.OpenCards > 0 {
				return it, itemConflict("an idea is done when its last card is")
			}
		} else if it.LandedSHA == "" {
			return it, itemConflict("done needs a landed sha")
		}
	case OpBlock:
		if err = it.block(ev); err != nil {
			return it, err
		}
	case OpUnblock:
		if ev.By == PrincipalBrain {
			switch {
			case it.BlockCount >= BlockRepeat:
				return it, itemConflict("blocked on %s twice in a row: the operator lifts it", it.BlockKind)
			case it.BlockKind == BlockDependency && f.DepsDone:
			case it.BlockKind == BlockTransient && (it.RunAfter == nil || !ev.At.Before(*it.RunAfter)):
			default:
				return it, itemConflict("a %s block is not lifted by code yet", it.BlockKind)
			}
		}
		if err = kept("answer", d.Answer, itemSectionMax, true); err != nil {
			return it, err
		}
		if ev.By == PrincipalOperator {
			it.Attempts = 0
		}
		it.RunAfter = nil
		it.ClaimGen++
		to = it.unblocked(f)
	case OpRenew:
		if err = it.leaseOver(ev); err != nil {
			return it, err
		}
	case OpExpire:
		if err = it.leaseOver(ev); err != nil {
			return it, err
		}
		if to, err = it.expire(ev, f); err != nil {
			return it, err
		}
	case OpDrop:
		if ev.By == PrincipalBrain && !it.passes() {
			return it, itemConflict("the brain drops only the item of a signal that passed")
		}
		if err = line("reason", d.Reason, itemLineMax); err != nil {
			return it, err
		}
	case OpGit:
		for _, p := range []struct {
			name string
			v    *string
			dst  *string
		}{{"branch", d.Branch, &it.Branch}, {"base", d.Base, &it.Base}, {"worktree", d.Worktree, &it.Worktree}, {"pr_url", d.PRURL, &it.PRURL}} {
			if p.v == nil {
				continue
			}
			if err = line(p.name, *p.v, itemLineMax); err != nil {
				return it, err
			}
			*p.dst = *p.v
		}
		if d.RefusedSHA != "" {
			if err = kept("reason", d.Reason, itemSectionMax, true); err != nil {
				return it, err
			}
		}
		if d.LandAttempt {
			it.LandAttempts++
		}
		it.LandRetryAt = d.LandRetryAt
	case OpGrant:
		if d.LaneUntil == nil || !d.LaneUntil.After(ev.At) || d.LaneUntil.After(ev.At.Add(MaxLaneGrant)) {
			return it, itemInvalid("lane_until: want a time in the next %d days", int(MaxLaneGrant/(24*time.Hour)))
		}
		until := *d.LaneUntil
		it.LaneUntil, it.LaneBy = &until, string(ev.By)
	case OpRevoke:
		it.LaneUntil, it.LaneBy = nil, ""
	}
	if d.Deps != nil && f.DepsIssue != "" {
		return it, itemInvalid("deps: %s", f.DepsIssue)
	}
	// Whatever the path, only an approved item with a whole spec is worked on.
	if gap := it.workGap(); gap != "" && slices.Contains(itemWorked, to) {
		return it, itemConflict("%s needs %s", to, gap)
	}
	it.State, it.UpdatedAt, it.LastSeq = to, ev.At, ev.Seq
	return it, nil
}

// ItemDep is what the check of a dependency reads of one item.
type ItemDep struct {
	Kind string
	Deps []string
}

// DepsIssue names the first dep of id that can never be done: an item that
// does not exist, an epic (never done itself), or one that waits on id in
// turn. items holds the deps and everything they depend on.
func DepsIssue(id string, deps []string, items map[string]ItemDep) string {
	for _, dep := range deps {
		switch d, ok := items[dep]; {
		case !ok:
			return dep + " does not exist"
		case d.Kind == ItemEpic:
			return dep + " is an epic, which is never done: name its tasks"
		case d.Kind == ItemIdea:
			return dep + " is an idea: name its cards"
		}
		seen := map[string]bool{}
		for next := []string{dep}; len(next) > 0; next = next[1:] {
			if next[0] == id {
				return dep + " waits on " + id + " in turn"
			}
			if !seen[next[0]] {
				seen[next[0]] = true
				next = append(next, items[next[0]].Deps...)
			}
		}
	}
	return ""
}

// DepsAfter is the deps the item has once ev is applied, each one once.
func (it Item) DepsAfter(ev ItemEvent) []string {
	if ev.Data.Deps != nil { // add, propose, set
		return slices.Compact(slices.Sorted(slices.Values(*ev.Data.Deps)))
	}
	return it.Deps
}

// approve records the operator's yes; no other principal leaves one.
func (it *Item) approve(ev ItemEvent) {
	if ev.By == PrincipalOperator {
		at := ev.At
		it.ApprovedAt = &at
	}
}

// unblocked is where an unblock leaves the item: the state the block found.
// The block ended the claim, so a running item goes back to the queue; the
// queue takes it only while nothing it waits on is open.
func (it Item) unblocked(f ItemFacts) ItemState {
	switch it.BlockFrom {
	case ItemReady, ItemRunning:
		if !f.DepsDone {
			return ItemBacklog
		}
		return ItemReady
	}
	return it.BlockFrom
}

// LaneLive reports whether the operator's ok for the lane holds at at.
func (it Item) LaneLive(at time.Time) bool { return it.LaneUntil != nil && at.Before(*it.LaneUntil) }

// workGap names the first thing an item needs before anyone works on it.
func (it Item) workGap() string {
	if it.ApprovedAt == nil {
		return "the operator's approval"
	}
	return it.specGap()
}

// specGap names the first thing a ready item must have and it lacks.
func (it Item) specGap() string {
	switch {
	case it.Kind == ItemIdea:
		if it.Context == "" {
			return "the text of the idea"
		}
	case it.Goal == "" || it.Accept == "":
		return "the Goal and Accept sections"
	case len(it.Checks) == 0:
		return "a named check"
	case it.Class == "":
		return "a class"
	}
	return ""
}

// CheckKeys checks what a create looks up by, before anything is read: id
// ("" takes a generated one), project, parent, dedup key and run.
func (d ItemData) CheckKeys(id string) error {
	switch {
	case id != "" && !ident.IsItemID(id):
		return itemInvalid("id %q is not an item id (PREFIX-n)", id)
	case !IsItemProject(d.Project):
		return itemInvalid("project %q", d.Project)
	case d.Parent != "" && !ident.IsItemID(d.Parent):
		return itemInvalid("parent %q is not an item id (PREFIX-n)", d.Parent)
	case d.Run != "" && !memoryRunRE.MatchString(d.Run):
		return itemInvalid("run %q", d.Run)
	}
	return line("dedup key", d.DedupKey, 200)
}

// IsItemProject: the slug an item's project column takes.
func IsItemProject(s string) bool { return itemSlugRE.MatchString(s) }

func (it Item) create(ev ItemEvent, f ItemFacts) (Item, error) {
	d := ev.Data
	if err := d.CheckKeys(ev.ItemID); err != nil {
		return it, err
	}
	switch {
	case ev.ItemID == "":
		return it, itemInvalid("an id is required")
	case d.Kind != ItemTask && d.Kind != ItemEpic && d.Kind != ItemIdea:
		return it, itemInvalid("kind %q: want task or epic", d.Kind)
	case d.Title == nil || strings.TrimSpace(*d.Title) == "":
		return it, itemInvalid("a title is required")
	case d.Kind == ItemIdea && ev.Op != OpAdd:
		return it, fmt.Errorf("%w: an idea is the operator's to send", ErrItemForbidden)
	case d.Kind == ItemIdea && !d.onlyText():
		return it, itemInvalid("an idea is a title, its text and a priority")
	case d.Parent != "" && f.ParentKind != ItemEpic && (f.ParentKind != ItemIdea || d.Kind != ItemTask):
		return it, itemInvalid("parent %s is not an epic, nor an idea a task can have", d.Parent)
	case d.Parent == ev.ItemID:
		return it, itemInvalid("an item is not its own parent")
	}
	// The signal namespace is the brain's: an item filed under it would bind
	// a real failure to somebody else's text, and count against the caps.
	if ev.By != PrincipalBrain {
		if d.Source != nil && d.Source.Kind == SignalSourceKind {
			return it, fmt.Errorf("%w: source kind %s is the brain's", ErrItemForbidden, SignalSourceKind)
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(d.DedupKey)), SignalSourceKind+":") {
			return it, fmt.Errorf("%w: a dedup key under %s: is the brain's", ErrItemForbidden, SignalSourceKind)
		}
	}
	// Authority fields: an agent's proposal never carries them.
	if ev.By == PrincipalAgent {
		for name, set := range map[string]bool{"class": d.Class != nil, "checks": d.Checks != nil,
			"max_attempts": d.MaxAttempts != nil, "budget_tokens": d.BudgetTokens != nil} {
			if set {
				return it, fmt.Errorf("%w: %s is set by the operator only", ErrItemForbidden, name)
			}
		}
	}
	// A caller's trust is its token class. Only the brain names another: an
	// item it files for a signal is as trusted as whoever reported the signal.
	trust := TrustCode
	switch {
	case ev.By != PrincipalBrain && d.OriginTrust != "":
		return it, fmt.Errorf("%w: origin_trust is the brain's to set", ErrItemForbidden)
	case ev.By != PrincipalBrain:
		trust = string(ev.By)
	case d.OriginTrust != "" && !slices.Contains([]string{TrustOperator, TrustAgent, TrustEdge, TrustCode}, d.OriginTrust):
		return it, itemInvalid("origin_trust %q", d.OriginTrust)
	case d.OriginTrust != "":
		trust = d.OriginTrust
	}
	it = Item{ID: ev.ItemID, Project: d.Project, Kind: d.Kind, Parent: d.Parent, Priority: 2, MaxAttempts: 3,
		DedupKey: d.DedupKey, CreatedAt: ev.At, OriginTrust: trust}
	return it, it.set(d.ItemFields)
}

func (it *Item) set(f ItemFields) error {
	for _, p := range []struct {
		name string
		v    *string
		dst  *string
		max  int
		sect bool
	}{{"title", f.Title, &it.Title, itemTitleMax, false}, {"goal", f.Goal, &it.Goal, itemSectionMax, true}, {"context", f.Context, &it.Context, itemSectionMax, true},
		{"accept", f.Accept, &it.Accept, itemSectionMax, true}, {"out_of_scope", f.OutOfScope, &it.OutOfScope, itemSectionMax, true},
		{"spec_ref", f.SpecRef, &it.SpecRef, itemLineMax, false}} {
		if p.v == nil {
			continue
		}
		if err := kept(p.name, *p.v, p.max, p.sect); err != nil {
			return err
		}
		*p.dst = strings.TrimSpace(*p.v)
	}
	if f.Title != nil && it.Title == "" {
		return itemInvalid("title: want 1 to %d characters", itemTitleMax)
	}
	if f.Priority != nil {
		if *f.Priority < 0 || *f.Priority > 3 {
			return itemInvalid("priority: want 0 to 3")
		}
		it.Priority = *f.Priority
	}
	if f.Order != nil {
		if *f.Order < -1e6 || *f.Order > 1e6 {
			return itemInvalid("order is out of range")
		}
		it.Order = *f.Order
	}
	if f.MaxAttempts != nil {
		if *f.MaxAttempts < 1 || *f.MaxAttempts > 10 {
			return itemInvalid("max_attempts: want 1 to 10")
		}
		it.MaxAttempts = *f.MaxAttempts
	}
	if f.BudgetTokens != nil {
		if *f.BudgetTokens < 0 {
			return itemInvalid("budget_tokens is negative")
		}
		it.BudgetTokens = f.BudgetTokens
	}
	if f.Class != nil {
		if !itemClassRE.MatchString(*f.Class) {
			return itemInvalid("class %q", *f.Class)
		}
		it.Class = *f.Class
	}
	lists := []struct {
		name string
		v    *[]string
		dst  *[]string
		ok   func(string) bool
	}{
		{"deps", f.Deps, &it.Deps, func(s string) bool { return ident.IsItemID(s) && s != it.ID }},
		{"touches", f.Touches, &it.Touches, func(s string) bool { return s != "" && line("", s, 256) == nil }},
		// A check is a name the operator's config resolves, never a command.
		{"checks", f.Checks, &it.Checks, checkNameRE.MatchString},
	}
	for _, l := range lists {
		if l.v == nil {
			continue
		}
		if len(*l.v) > itemListMax {
			return itemInvalid("%s: over %d entries", l.name, itemListMax)
		}
		for _, s := range *l.v {
			if !l.ok(s) {
				return itemInvalid("%s: %q is not allowed", l.name, s)
			}
		}
		if len([]rune(strings.Join(*l.v, ""))) > itemSectionMax {
			return itemInvalid("%s: over %d characters together", l.name, itemSectionMax)
		}
		*l.dst = slices.Compact(slices.Sorted(slices.Values(*l.v)))
	}
	if s := f.Source; s != nil {
		if !itemSlugRE.MatchString(s.Kind) || line("source id", s.ExternalID, 200) != nil || line("source url", s.URL, itemLineMax) != nil ||
			(s.URL != "" && !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://")) {
			return itemInvalid("source: want a kind, an id and an http(s) url")
		}
		it.Source = s
	}
	return nil
}

func (it *Item) block(ev ItemEvent) error {
	d := ev.Data
	switch d.BlockKind {
	case BlockNeedsInput, BlockCapability:
	case BlockDependency, BlockTransient, BlockApproval:
		// Code lifts these alone: a worker cannot park an item behind one.
		if ev.By == PrincipalAgent {
			return fmt.Errorf("%w: an agent blocks on needs_input or capability, not %s", ErrItemForbidden, d.BlockKind)
		}
	default:
		return itemInvalid("block kind %q", d.BlockKind)
	}
	if strings.TrimSpace(d.Reason) == "" {
		return itemInvalid("a block needs a reason")
	}
	if err := line("reason", d.Reason, itemLineMax); err != nil {
		return err
	}
	// A worker blocks the claim it holds, not the next one.
	if (ev.By == PrincipalAgent || d.ClaimGen != nil) && (d.ClaimGen == nil || *d.ClaimGen != it.ClaimGen) {
		return itemConflict("block lost: the item moved since it was read (claim_gen)")
	}
	if d.BlockKind == it.BlockKind {
		it.BlockCount++
	} else {
		it.BlockCount = 1
	}
	it.BlockKind, it.BlockReason, it.RunAfter, it.BlockFrom = d.BlockKind, strings.TrimSpace(d.Reason), d.RunAfter, it.State
	return nil
}

// leaseOver refuses a renew or an expire before the lease ran out: every
// move renews it, so the clock is the item's last one.
func (it Item) leaseOver(ev ItemEvent) error {
	lease := time.Duration(ev.Data.LeaseS) * time.Second
	switch {
	case ev.Data.LeaseS > int64(MaxItemLease/time.Second) || lease < MinItemLease:
		return itemInvalid("lease_s: want %d to %d", int64(MinItemLease/time.Second), int64(MaxItemLease/time.Second))
	case ev.At.Before(it.UpdatedAt.Add(lease)):
		return itemConflict("the lease has not run out")
	}
	return nil
}

// expire ends the claim. The item goes back to the queue, as an unblock from
// running does; the attempt that reaches max_attempts blocks it for the
// operator, whose unblock starts the count again.
func (it *Item) expire(ev ItemEvent, f ItemFacts) (ItemState, error) {
	switch ev.Data.Pause {
	case "":
		it.Attempts++
	case PauseQuota, PauseWaiting:
	default:
		return "", itemInvalid("pause %q", ev.Data.Pause)
	}
	if ev.Data.Pause == "" && it.Attempts >= it.MaxAttempts {
		ev.Data = ItemData{BlockKind: BlockCapability,
			Reason: fmt.Sprintf("%d of %d attempts ended with no result: the lease ran out with no live run", it.Attempts, it.MaxAttempts)}
		err := it.block(ev)
		it.ClaimGen++
		return ItemBlocked, err
	}
	it.ClaimGen++
	if !f.DepsDone {
		return ItemBacklog, nil
	}
	return ItemReady, nil
}

// ItemReplayError is the journaled event the rules refuse.
type ItemReplayError struct {
	Seq    int64
	Op     ItemOp
	ItemID string
	Err    error
}

func (e *ItemReplayError) Error() string {
	return fmt.Sprintf("item journal seq %d (%s %s): %v", e.Seq, e.Op, e.ItemID, e.Err)
}
func (e *ItemReplayError) Unwrap() error { return e.Err }

// ItemCheck is the rows held against a fold of the whole journal.
type ItemCheck struct {
	Items, Events int
	Drifted       []string // the items whose row or journal does not hold, sorted
	StoppedAt     int64    // the seq the fold stopped at: later events are not compared
}

// ReplayItems folds the journal, in seq order, into the items it describes.
// Each event passes the rules the service applied, so a forged or edited
// row stops the fold at its seq.
func ReplayItems(evs []ItemEvent) (map[string]Item, error) {
	items := map[string]Item{}
	for _, ev := range evs {
		cur := items[ev.ItemID]
		next, err := cur.Apply(ev, itemFactsOf(items, cur, ev))
		if err != nil {
			return nil, &ItemReplayError{Seq: ev.Seq, Op: ev.Op, ItemID: ev.ItemID, Err: err}
		}
		items[ev.ItemID] = next
	}
	return items, nil
}

// itemFactsOf reads a move's facts from the rows as they stand before it.
func itemFactsOf(items map[string]Item, cur Item, ev ItemEvent) ItemFacts {
	f := ItemFacts{DepsDone: true, ParentKind: items[ev.Data.Parent].Kind}
	deps := cur.DepsAfter(ev)
	for _, dep := range deps {
		f.DepsDone = f.DepsDone && items[dep].State == ItemDone
	}
	if ev.Data.Deps != nil {
		all := map[string]ItemDep{}
		for next := slices.Clone(deps); len(next) > 0; next = next[1:] {
			if it, ok := items[next[0]]; ok && all[it.ID].Kind == "" {
				all[it.ID] = ItemDep{it.Kind, it.Deps}
				next = append(next, it.Deps...)
			}
		}
		f.DepsIssue = DepsIssue(ev.ItemID, deps, all)
	}
	switch idea := items[cur.Parent]; {
	case ev.Op == OpAdopt && idea.Kind == ItemIdea:
		f.Idea = &idea
		for _, c := range items {
			if c.Parent == idea.ID && c.ApprovedAt != nil {
				f.Cards++
			}
		}
	case cur.Kind == ItemIdea && (ev.Op == OpPlan || ev.Op == OpDone):
		for _, c := range items {
			if c.Parent == cur.ID && c.ApprovedAt != nil || slices.Contains(deps, c.ID) {
				f.Cards++
				if c.State != ItemDone && c.State != ItemDropped {
					f.OpenCards++
				}
			}
		}
	}
	return f
}
