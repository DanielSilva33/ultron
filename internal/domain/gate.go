package domain

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// GateOutcome is what a gate run proved. A run that did not happen (the
// command could not start, the lock timed out, the tree was dirty) is its
// own outcome: it is never red and takes no slot of the sha.
type GateOutcome string

const (
	GateGreen  GateOutcome = "green"
	GateRed    GateOutcome = "red"
	GateNotRun GateOutcome = "not_run"

	GateTailMax = 40
	GateArgvMax = 64
	// GateRedacted replaces a tail line that looks like a credential.
	GateRedacted = "[redacted: the line looks like a secret]"
	gateChannel  = "gate"
)

var gateDigestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// GateResult is one run of an item's check at one sha. Argv and ConfigDigest
// say which command the edge ran and under which config: the brain cannot
// check them, the row keeps them for whoever audits a green.
type GateResult struct {
	ItemID, SHA, CheckName string
	Argv                   []string
	ConfigDigest           string
	Outcome                GateOutcome
	Exit                   int
	DurationMS             int64
	Tail                   []string
	At                     time.Time
}

// Valid refuses a result that does not describe a run of one of it's checks.
func (g GateResult) Valid(it Item) error {
	switch {
	case !shaRE.MatchString(g.SHA):
		return itemInvalid("sha: want the 40 hex digits of the gated head")
	case !slices.Contains([]GateOutcome{GateGreen, GateRed, GateNotRun}, g.Outcome):
		return itemInvalid("outcome %q", g.Outcome)
	case !slices.Contains(it.Checks, g.CheckName):
		return itemInvalid("check: not one of the item's checks")
	case g.Outcome == GateGreen && g.Exit != 0, g.Outcome == GateRed && g.Exit == 0:
		return itemInvalid("outcome %s does not go with exit %d", g.Outcome, g.Exit)
	case g.DurationMS < 0:
		return itemInvalid("duration_ms is negative")
	case len(g.Tail) > GateTailMax:
		return itemInvalid("tail: over %d lines", GateTailMax)
	case len(g.Argv) == 0 || len(g.Argv) > GateArgvMax:
		return itemInvalid("argv: want the command that ran, 1 to %d arguments", GateArgvMax)
	case !gateDigestRE.MatchString(g.ConfigDigest):
		return itemInvalid("config_digest: want the 64 hex digits of the check's config")
	}
	for _, a := range g.Argv {
		if err := line("argv", a, itemLineMax); err != nil {
			return err
		}
	}
	// The tail is read in a terminal and on the board: no escape, no bidi.
	for _, l := range g.Tail {
		if err := line("tail", l, itemLineMax); err != nil {
			return err
		}
	}
	return nil
}

// IsSHA reports whether s is a full commit id.
func IsSHA(s string) bool { return shaRE.MatchString(s) }

// IsCheckName reports whether s can name an item's check.
func IsCheckName(s string) bool { return checkNameRE.MatchString(s) }

// GateReview is the move a green gate makes: running → review, by code,
// carrying the gated head.
func GateReview(g GateResult) ItemEvent {
	return ItemEvent{ItemID: g.ItemID, Op: OpReview, By: PrincipalBrain, Channel: gateChannel, At: g.At, Data: ItemData{HeadSHA: g.SHA}}
}

// A review verdict on an item's gated head.
const (
	ReviewApprove = "approve"
	ReviewChanges = "changes"
	reviewByMax   = 128
)

// Review is one verdict on an item at one sha. By names who gave it: a run,
// a person, or the token class when the caller names nobody.
type Review struct {
	ItemID, SHA, Verdict, By string
	At                       time.Time
	// Not stored with the verdict, only in the journal line it leaves: the
	// line an approval's reviewer read the item at, and why the operator asks for changes.
	Seen int64
	Why  string
}

func (r Review) Valid() error {
	switch {
	case !shaRE.MatchString(r.SHA):
		return itemInvalid("sha: want the 40 hex digits of the gated head")
	case r.Verdict != ReviewApprove && r.Verdict != ReviewChanges:
		return itemInvalid("verdict %q: want %s or %s", r.Verdict, ReviewApprove, ReviewChanges)
	case r.By == "":
		return itemInvalid("by is empty")
	case r.Seen < 0 || r.Seen > 0 && r.Verdict != ReviewApprove:
		return itemInvalid("seen: want the journal line an approval's reviewer read the item at")
	case r.Why != "" && r.Verdict != ReviewChanges:
		return itemInvalid("why goes with a request for changes")
	}
	if err := kept("why", r.Why, itemSectionMax, true); err != nil {
		return err
	}
	return line("by", r.By, reviewByMax)
}

// SameReviewer reports whether a verdict's author is holder, a run that
// claimed the item: a writer does not review its own head.
func SameReviewer(by, holder string) bool {
	by, holder = RunName(strings.TrimSpace(by)), RunName(strings.TrimSpace(holder))
	return holder != "" && strings.EqualFold(by, holder)
}

// EdgeApproves checks an approving verdict that travels with the edge token:
// the operator's ok on the item holds now, and the verdict names a reviewer
// that can be told from the claim's holder.
func (it Item) EdgeApproves(r Review, named bool, holder string) error {
	switch {
	case !it.LaneLive(r.At):
		return fmt.Errorf("%w: an approving verdict is not the edge's to post without the operator's live ok on %s", ErrItemForbidden, it.ID)
	case !named:
		return itemInvalid("by: an approving verdict from the edge names its reviewer")
	case strings.TrimSpace(holder) == "":
		return itemConflict("the claim of %s names no holder: its reviewer cannot be told from its writer", it.ID)
	}
	return nil
}

// HeadOutcome folds the results stored for one sha into the head's verdict:
// red when a check the item names is red, green when every one of them is
// green, "" while one still has no result. An item that names no check is
// never green.
func HeadOutcome(checks []string, at []GateResult) GateOutcome {
	out := GateGreen
	if len(checks) == 0 {
		out = ""
	}
	for _, c := range checks {
		i := slices.IndexFunc(at, func(g GateResult) bool { return g.CheckName == c })
		switch {
		case i >= 0 && at[i].Outcome == GateRed:
			return GateRed
		case i < 0 || at[i].Outcome != GateGreen:
			out = ""
		}
	}
	return out
}

// Reviewed checks a verdict against the item's gated head, the sha of its
// newest green or red post: it must be sha with every check green
// (HeadOutcome). A verdict is never given on a head that is not the last one
// gated; gating the older sha again makes it the head again.
func Reviewed(what, sha, head string, outcome GateOutcome, gated bool) error {
	switch {
	case !gated:
		return itemConflict("%s needs a gate result: the item has none", what)
	case head != sha:
		return itemConflict("%s is for %.12s, the gated head is %.12s", what, sha, head)
	case outcome == "":
		return itemConflict("%s needs every check green: %.12s still waits on one", what, sha)
	case outcome != GateGreen:
		return itemConflict("%s needs a green gate: %.12s is %s", what, sha, outcome)
	}
	return nil
}

// Landable checks the sha a landing names: every check green there and the
// newest verdict on that sha approving it. It need not be the gated head:
// what was gated after an approved head was merged takes nothing from it.
func Landable(sha string, outcome GateOutcome, gated bool, at Review, reviewed bool) error {
	switch {
	case !gated:
		return itemConflict("the landing is for %.12s, which has no gate result", sha)
	case outcome == "":
		return itemConflict("the landing needs every check green: %.12s still waits on one", sha)
	case outcome != GateGreen:
		return itemConflict("the landing needs a green gate: %.12s is %s", sha, outcome)
	case !reviewed || at.SHA != sha || at.Verdict != ReviewApprove:
		return itemConflict("landing needs an approving verdict on %.12s", sha)
	}
	return nil
}

// GateLand is the move an approving verdict makes: review → landing. One
// from the edge says so, and Apply holds it against the ok, at replay too;
// for a newer head of an item in landing it keeps the state.
func GateLand(r Review, by Class) ItemEvent {
	ev := ItemEvent{ItemID: r.ItemID, Op: OpLand, By: PrincipalBrain, Channel: gateChannel, At: r.At, Data: ItemData{HeadSHA: r.SHA, ReviewRun: r.By, Seen: r.Seen}}
	if by == ClassEdge {
		ev.Data.ReviewClass = string(by)
	}
	return ev
}

// Where a landing proof read the main branch. A local branch is the word of
// whoever can write that repository.
const (
	ProofRemote = "remote"
	ProofLocal  = "local"
)

func IsLandProof(s string) bool { return s == ProofRemote || s == ProofLocal }

// GateLanded are the moves a merge proof makes: landing → watching → done.
func GateLanded(itemID, head, landed, proof string, at time.Time) []ItemEvent {
	ev := ItemEvent{ItemID: itemID, By: PrincipalBrain, Channel: gateChannel, At: at}
	watch, done := ev, ev
	watch.Op, watch.Data = OpWatch, ItemData{HeadSHA: head, LandedSHA: landed, LandProof: proof}
	done.Op = OpDone
	return []ItemEvent{watch, done}
}

// GateTx is the item transaction plus the gate rows, so a green result and
// the move it allows commit together.
type GateTx interface {
	ItemTx
	// GatedHead reads the sha of the item's newest green or red post.
	GatedHead(ctx context.Context, itemID string) (sha string, ok bool, err error)
	// Journal reads the item's lines, the oldest first: what ApprovalsOf folds.
	Journal(ctx context.Context, itemID string) ([]ItemEvent, error)
	// GatePosts reads the first gate post of one commit, 0 when it has none,
	// and the newest of the item: posts are numbered in the order taken.
	GatePosts(ctx context.Context, itemID, sha string) (first, newest int64, err error)
	RecordReview(ctx context.Context, r Review) error
	// LastReview reads the item's newest verdict, ReviewAt the newest on
	// one sha, LastApproval the newest approving one.
	LastReview(ctx context.Context, itemID string) (Review, bool, error)
	ReviewAt(ctx context.Context, itemID, sha string) (Review, bool, error)
	LastApproval(ctx context.Context, itemID string) (Review, bool, error)
	// RecordGate stores g. A check that already has a green or red result
	// at the sha keeps it: stored is that row and fresh is false. A green
	// or red post makes its sha the gated head either way.
	RecordGate(ctx context.Context, g GateResult) (stored GateResult, fresh bool, err error)
	// ClaimHolders reads who each claim of the item named, the newest first,
	// "" for one that named nobody.
	ClaimHolders(ctx context.Context, itemID string) ([]string, error)
	// GatesAt reads the green or red results of an item at a sha, one per check.
	GatesAt(ctx context.Context, itemID, sha string) ([]GateResult, error)
	// LastLive reads the newest verdict on the site of an item's send.
	LastLive(ctx context.Context, itemID string) (LiveVerdict, bool, error)
	RecordLive(ctx context.Context, v LiveVerdict) error
}
