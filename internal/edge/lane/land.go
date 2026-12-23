package lane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Brain is what a landing asks of it. Approve and Changes post a verdict
// with the edge token; Ask files a needs_input block as an agent.
type Brain interface {
	Item(ctx context.Context, id string) (api.ItemDetail, error)
	Head(ctx context.Context, id string) (api.GateHead, error)
	Approve(ctx context.Context, id, sha, by string, seen int64) error
	// Landing asks the brain's yes right before main moves to the landing of sha.
	Landing(ctx context.Context, id, sha string) error
	Changes(ctx context.Context, id, sha string) error
	Ask(ctx context.Context, id string, gen int64, question string) error
}

// Gate runs the item's checks on a commit of the project's repository. Red
// is the end of what a red check printed, "" when it is green.
type Gate func(ctx context.Context, item, sha string) (red string, err error)

// ErrNoGate: main moved past the gated head and nothing here gates a merge.
var ErrNoGate = errors.New("the merge with main needs a gate of its own and none is wired: rebase on main, gate again and land the new head by its --sha and --by")

// ErrOldBrain: the brain names no journal line, so it is from before the
// landing's claim. Nothing lands by the old way.
var ErrOldBrain = errors.New("the brain is older than this lane and takes no claim of a landing, so main stays where it is")

// EndedError is the brain's no to an approval or a landing, by the item's
// journal: the operator asked for changes, or the task's text changed. Why is its
// sentence. Main did not move.
type EndedError struct{ Why string }

func (e *EndedError) Error() string { return e.Why }

// StopError is a landing the work or the operator stopped, not a failure.
// Held is every path that waits, where the question has room for some.
// Asks: the item is blocked with a Question. Else the head went back, and
// with Conflict because main moved: with Lander.Executor it has yet to.
type StopError struct {
	Why, Question string
	Held          []string
	Asks          bool
	Conflict      bool
	Main          string // of a red merge: main's tip under it
}

func (e *StopError) Error() string { return e.Why }

type Lander struct {
	Repo     Repo
	Brain    Brain
	Projects []string    // whose items may land; empty: none
	Gate     Gate        // nil: only a fast-forward lands
	Hold     []string    // beside DefaultHold
	Halted   func() bool // read last, before main moves; nil: never
	Now      func() time.Time
	Executor bool   // main's doing is not posted: its journal must have it first, and it posts it then
	Seen     int64  // the line of the item's journal the reviewer of sha read it at, 0 when nobody says
	Dir      string // the lane's folder of the project: its journal has each claim before main moves; "": none is kept
	Needs    string // the version of this binary, for a brain that is older
}

// Land takes an item's head to main: the ok, the hold rule, the approval, the
// merge, its gate, the move. Every error leaves main where it was. An item in
// review names sha and by, the reviewer of it. One in landing goes on with
// its approved head (sha ""), or names a newer one as in review.
func (l Lander) Land(ctx context.Context, id, sha, by string) (Merge, error) {
	it, h, err := l.read(ctx, id)
	if err != nil {
		return Merge{}, err
	}
	if !slices.Contains(l.Projects, h.Project) {
		return Merge{}, fmt.Errorf("%s is of project %q, which is not on the lane's list", id, h.Project)
	}
	review, landing := h.State == string(domain.ItemReview), h.State == string(domain.ItemLanding)
	// Something was said after a claim of ours: main may hold that head, and
	// then only the proof is left.
	late := landing && sha == "" && h.ApprovedSHA == "" && h.Late != ""
	if late {
		if sha, err = l.Claimed(id); err != nil {
			return Merge{}, err
		}
	}
	approve := !late && (review || landing && sha != "" && sha != h.ApprovedSHA)
	switch {
	case !review && !landing, landing && sha == "" && h.ApprovedSHA == "":
		return Merge{}, fmt.Errorf("%s is in %s with no approved head to land", id, h.State)
	case approve && (sha == "" || by == ""):
		return Merge{}, fmt.Errorf("%s waits for its approval: name the reviewed commit and its reviewer", id)
	case sha == "":
		sha = h.ApprovedSHA
	}
	// Alone, so a red merge is main's doing. An approval took a green head, and
	// the merge of an earlier try may be the gated one since.
	green := sha == h.ApprovedSHA || h.SHA == sha && h.Outcome == string(domain.GateGreen)
	m, err := l.Repo.Merge(ctx, id, sha)
	var conflict *ConflictError
	if err != nil && !errors.As(err, &conflict) {
		return Merge{}, err
	}
	if m.Done && approve {
		return Merge{}, fmt.Errorf("main already holds %.12s, which nobody approved", sha)
	}
	if m.Done { // a run that died after the move: only the proof is left
		return m, nil
	}
	if late {
		return Merge{}, &EndedError{Why: fmt.Sprintf("the landing of %.12s was claimed and main never moved, so what was said after it stands", sha)}
	}
	if conflict != nil {
		why := conflict.Error() + ": rebase on main"
		return Merge{}, l.away(ctx, id, sha, why)
	}
	held, err := l.Repo.Held(ctx, m, append(slices.Clone(DefaultHold), l.Hold...))
	if stop := (*StopError)(nil); errors.As(err, &stop) {
		return Merge{}, l.back(ctx, id, sha, stop.Why)
	}
	if err != nil {
		return Merge{}, err
	}
	if len(held) > 0 {
		q := question{full: Question(sha, held), short: heldUnnamed(sha, len(held), l.Repo.Main)}
		answer, ok := q.answer(it.Events, nil)
		if !ok {
			q, err := q.file(func(q string) error { return l.Brain.Ask(ctx, id, it.ClaimGen, q) })
			if err != nil {
				return Merge{}, err
			}
			return Merge{}, &StopError{Why: "held, the item asks: " + q, Question: q, Held: Paths(held), Asks: true}
		}
		if !yes.MatchString(answer) {
			return Merge{}, l.back(ctx, id, sha, "the operator's answer to the hold is not a yes")
		}
	}
	if h.Pos == 0 { // before the approval too: such a brain refuses that, and names no version
		return Merge{}, fmt.Errorf("%w: it needs the brain of %s or newer (ultron install --brain)", ErrOldBrain, or(l.Needs, "this binary's version"))
	}
	if approve {
		if err := l.Brain.Approve(ctx, id, sha, by, l.Seen); err != nil {
			return Merge{}, err
		}
	}
	if !m.FF {
		if l.Gate == nil {
			return Merge{}, ErrNoGate
		}
		red, err := l.Gate(ctx, id, m.SHA)
		if err != nil {
			return Merge{}, err
		}
		if red != "" {
			why := fmt.Sprintf("the merge of %.12s with main is red: %s", sha, red)
			send := l.back
			if green {
				send = l.away
			}
			err := send(ctx, id, sha, why)
			if stop := (*StopError)(nil); errors.As(err, &stop) {
				stop.Main = m.Tip
			}
			return Merge{}, err
		}
	}
	// The merge and its gate took their time: what let the head in must hold.
	if _, h, err = l.read(ctx, id); err != nil {
		return Merge{}, err
	}
	if h.State != string(domain.ItemLanding) || h.ApprovedSHA != sha {
		return Merge{}, fmt.Errorf("%s changed while it landed: it is in %s, and %.12s is no longer its approved head", id, h.State, sha)
	}
	if l.Halted != nil && l.Halted() {
		return Merge{}, errors.New("halted: main stays where it is")
	}
	if err := l.claim(ctx, id, sha); err != nil {
		return Merge{}, err
	}
	if err := l.Repo.Advance(ctx, m); err != nil {
		return Merge{}, err
	}
	return m, nil
}

// claim asks the brain's yes for the move of main and notes it: from here on
// main may hold the head, whatever is said after. No answer is no yes.
func (l Lander) claim(ctx context.Context, id, sha string) error {
	if l.Dir != "" { // before the brain is asked: a claim it took and no journal kept is a stale one
		if err := os.MkdirAll(l.Dir, 0o700); err != nil {
			return err
		}
	}
	if err := l.Brain.Landing(ctx, id, sha); err != nil {
		return fmt.Errorf("main stays where it is, the brain did not take the claim of %.12s: %w", sha, err)
	}
	if l.Dir == "" {
		return nil
	}
	return journalOf(l.Dir).Append(Entry{At: l.Now(), Kind: EntryClaimed, Item: id, Head: sha})
}

// Claimed is the head of id whose landing was claimed here and not seen
// through, "" for none.
func (l Lander) Claimed(id string) (string, error) {
	if l.Dir == "" {
		return "", nil
	}
	es, err := journalOf(l.Dir).Read()
	return Fold(es, l.Now()).Items[id].claimed, err
}

// read is the item and its head, under the operator's live ok.
func (l Lander) read(ctx context.Context, id string) (it api.ItemDetail, h api.GateHead, err error) {
	if it, err = l.Brain.Item(ctx, id); err != nil {
		return it, h, err
	}
	if it.LaneUntil == nil || !l.Now().Before(*it.LaneUntil) {
		return it, h, fmt.Errorf("%s has no live ok from the operator: ultron lane approve %s", id, id)
	}
	h, err = l.Brain.Head(ctx, id)
	return it, h, err
}

// back returns the head to its writer: a changes verdict, and why.
func (l Lander) back(ctx context.Context, id, sha, why string) error {
	if err := l.Brain.Changes(ctx, id, sha); err != nil {
		return fmt.Errorf("%s, and that could not be posted: %w", why, err)
	}
	return &StopError{Why: why}
}

// away is back for a head that main moved away from. An executor posts that
// itself, once its journal has it.
func (l Lander) away(ctx context.Context, id, sha, why string) error {
	if l.Executor {
		return &StopError{Why: why, Conflict: true}
	}
	err := l.back(ctx, id, sha, why)
	if stop := (*StopError)(nil); errors.As(err, &stop) {
		stop.Conflict = true
	}
	return err
}
