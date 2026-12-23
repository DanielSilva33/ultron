package domain

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

var itemT0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

const itemSHA = "0123456789abcdef0123456789abcdef01234567"

// wantMoves is "who may move what" written apart from itemRules: per op,
// the target and the states each principal may act from ("-" never, "new"
// before the item exists, "" as target keeps the state; where an unblock
// goes is TestItemUnblockReturns).
var wantMoves = map[ItemOp]struct{ to, operator, agent, brain string }{
	OpAdd:     {"backlog", "new", "-", "-"},
	OpPropose: {"proposed", "new", "new", "new"},
	OpApprove: {"backlog", "proposed", "-", "-"},
	OpReady:   {"ready", "-", "-", "backlog"},
	OpClaim:   {"running", "-", "ready", "ready"},
	OpReview:  {"review", "-", "-", "running"},
	OpLand:    {"landing", "-", "-", "review landing"},
	OpWatch:   {"watching", "landing", "-", "landing"},
	OpDone:    {"done", "-", "-", "watching"},
	OpBlock:   {"blocked", "backlog ready running review landing watching", "running review landing", "backlog ready running review landing watching"},
	OpUnblock: {"", "blocked", "-", "blocked"},
	OpDrop:    {"dropped", "proposed backlog ready running review landing watching blocked", "-", "proposed backlog ready"},
	OpSet:     {"", "proposed backlog ready running review landing watching blocked", "-", "-"},
	OpGit:     {"", "-", "-", "running review landing watching blocked"},
	OpRenew:   {"", "-", "-", "running"},
	OpExpire:  {"ready", "-", "-", "running"},
	OpGrant:   {"", "proposed backlog ready running review landing watching blocked", "-", "-"},
	OpRevoke:  {"", "proposed backlog ready running review landing watching blocked", "-", "-"},
	OpAdopt:   {"backlog", "-", "-", "proposed"},
	OpPlan:    {"watching", "-", "-", "running"},
}

func TestItemMoveTruthTable(t *testing.T) {
	if len(wantMoves) != len(ItemOps) || len(itemRules) != len(ItemOps) {
		t.Fatalf("ops: %d listed, %d expected, %d ruled", len(ItemOps), len(wantMoves), len(itemRules))
	}
	froms := append([]ItemState{""}, ItemStates...)
	cells := 0
	for _, op := range ItemOps {
		w := wantMoves[op]
		for by, spec := range map[Principal]string{PrincipalOperator: w.operator, PrincipalAgent: w.agent, PrincipalBrain: w.brain} {
			for _, from := range froms {
				cells++
				name := string(from)
				if from == "" {
					name = "new"
				}
				allowed := false
				for _, s := range strings.Fields(spec) {
					allowed = allowed || s == name
				}
				got, err := ItemMove(op, by, from)
				switch {
				case allowed:
					to := ItemState(w.to)
					if to == "" {
						to = from
					}
					if err != nil || got != to {
						t.Errorf("%s by %s from %s = %q, %v; want %q", op, by, name, got, err, to)
					}
				case spec == "-":
					if !errors.Is(err, ErrItemForbidden) {
						t.Errorf("%s by %s from %s = %q, %v; want forbidden", op, by, name, got, err)
					}
				default:
					if !errors.Is(err, ErrItemConflict) {
						t.Errorf("%s by %s from %s = %q, %v; want conflict", op, by, name, got, err)
					}
				}
			}
		}
	}
	if want := len(ItemOps) * 3 * 11; cells != want {
		t.Fatalf("checked %d cells, want %d", cells, want)
	}
	if _, err := ItemMove(OpApprove, "edge", ItemProposed); !errors.Is(err, ErrItemForbidden) {
		t.Errorf("an unknown principal: %v", err)
	}
}

func sp(s string) *string { return &s }

func itemEv(seq int64, id string, op ItemOp, by Principal, d ItemData) ItemEvent {
	return ItemEvent{Seq: seq, ItemID: id, Op: op, By: by, Channel: "cli", At: itemT0.Add(time.Duration(seq) * time.Minute), Data: d}
}

// itemJourney is one task from proposal to done, under an epic.
func itemJourney() []ItemEvent {
	gen := int64(1)
	checks := []string{"check"}
	return []ItemEvent{
		itemEv(1, "ULT-C", OpAdd, PrincipalOperator, ItemData{Project: "demo-app", Kind: ItemEpic, ItemFields: ItemFields{Title: sp("Track C")}}),
		itemEv(2, "ULT-C1", OpPropose, PrincipalAgent, ItemData{Project: "demo-app", Kind: ItemTask, Parent: "ULT-C",
			ItemFields: ItemFields{Title: sp("Item rows"), Goal: sp("rows"), Accept: sp("a truth table")}}),
		itemEv(3, "ULT-C1", OpApprove, PrincipalOperator, ItemData{}),
		itemEv(4, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Class: sp("small"), Checks: &checks}}),
		itemEv(5, "ULT-C1", OpReady, PrincipalBrain, ItemData{}),
		itemEv(6, "ULT-C1", OpClaim, PrincipalAgent, ItemData{ClaimGen: &gen, Holder: "run-1"}),
		itemEv(7, "ULT-C1", OpReview, PrincipalBrain, ItemData{HeadSHA: itemSHA}),
		itemEv(8, "ULT-C1", OpLand, PrincipalBrain, ItemData{HeadSHA: itemSHA, ReviewRun: "run-2"}),
		itemEv(9, "ULT-C1", OpWatch, PrincipalBrain, ItemData{LandedSHA: itemSHA, LandProof: ProofLocal}),
		itemEv(10, "ULT-C1", OpDone, PrincipalBrain, ItemData{}),
	}
}

func TestReplayItemsJourney(t *testing.T) {
	items, err := ReplayItems(itemJourney())
	if err != nil {
		t.Fatal(err)
	}
	it := items["ULT-C1"]
	if it.State != ItemDone || it.LandedSHA != itemSHA || it.ClaimGen != 2 || it.OriginTrust != TrustAgent ||
		it.Class != "small" || it.LastSeq != 10 || it.LandedAt == nil || !it.CreatedAt.Equal(itemT0.Add(2*time.Minute)) {
		t.Errorf("item after the journey: %+v", it)
	}
	if e := items["ULT-C"]; e.State != ItemBacklog || e.Kind != ItemEpic || e.OriginTrust != TrustOperator {
		t.Errorf("epic: %+v", e)
	}
}

// Each rule: the journey with one event swapped must stop the fold at that
// seq with the rule's message; the unswapped journey is the positive anchor.
func TestItemRulesRefuse(t *testing.T) {
	shell := []string{"go test ./... && rm -rf /"}
	cases := []struct {
		name string
		at   int // index in the journey
		ev   ItemEvent
		is   error
		msg  string
	}{
		{"agent approves", 2, itemEv(3, "ULT-C1", OpApprove, PrincipalAgent, ItemData{}), ErrItemForbidden, "approve is not the agent's to do"},
		{"agent sets class", 3, itemEv(4, "ULT-C1", OpSet, PrincipalAgent, ItemData{ItemFields: ItemFields{Class: sp("small")}}), ErrItemForbidden, "set is not the agent's to do"},
		{"agent proposes with a class", 1, itemEv(2, "ULT-C1", OpPropose, PrincipalAgent, ItemData{Project: "demo-app", Kind: ItemTask,
			ItemFields: ItemFields{Title: sp("x"), Class: sp("small")}}), ErrItemForbidden, "class is set by the operator only"},
		{"agent reaches done", 9, itemEv(10, "ULT-C1", OpDone, PrincipalAgent, ItemData{}), ErrItemForbidden, "done is not the agent's to do"},
		{"operator reaches done", 9, itemEv(10, "ULT-C1", OpDone, PrincipalOperator, ItemData{}), ErrItemForbidden, "done is not the operator's to do"},
		{"operator drags into running", 5, itemEv(6, "ULT-C1", OpClaim, PrincipalOperator, ItemData{}), ErrItemForbidden, "claim is not the operator's to do"},
		{"agent drops", 5, itemEv(6, "ULT-C1", OpDrop, PrincipalAgent, ItemData{}), ErrItemForbidden, "drop is not the agent's to do"},
		{"a shell string as a check", 3, itemEv(4, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Checks: &shell}}), ErrItemInvalid, "checks:"},
		{"a set strips the goal of a ready item", 5, itemEv(6, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Goal: sp(" ")}}), ErrItemConflict, "set may not strip the Goal and Accept sections from an item in ready"},
		{"a set strips the accept of a running item", 6, itemEv(7, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Accept: sp("")}}), ErrItemConflict, "set may not strip the Goal and Accept sections from an item in running"},
		{"a set strips the checks of a review item", 7, itemEv(8, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Checks: &[]string{}}}), ErrItemConflict, "set may not strip a named check from an item in review"},
		{"ready without class and checks", 3, itemEv(4, "ULT-C1", OpReady, PrincipalBrain, ItemData{}), ErrItemConflict, "ready needs a named check"},
		{"stale claim", 5, itemEv(6, "ULT-C1", OpClaim, PrincipalAgent, ItemData{ClaimGen: new(int64)}), ErrItemConflict, "claim lost"},
		{"claim with no generation", 5, itemEv(6, "ULT-C1", OpClaim, PrincipalAgent, ItemData{}), ErrItemConflict, "claim lost"},
		{"review without a head", 6, itemEv(7, "ULT-C1", OpReview, PrincipalBrain, ItemData{}), ErrItemConflict, "review needs the gated head sha"},
		{"landing without a reviewer", 7, itemEv(8, "ULT-C1", OpLand, PrincipalBrain, ItemData{HeadSHA: itemSHA}), ErrItemConflict, "landing needs an approving run"},
		{"landing on the edge's word with no ok", 7, itemEv(8, "ULT-C1", OpLand, PrincipalBrain, ItemData{HeadSHA: itemSHA, ReviewRun: "run-2", ReviewClass: TrustEdge}), ErrItemConflict, "landing on an approval from the edge needs the operator's live ok"},
		{"agent blocks a review on an old claim", 7, itemEv(8, "ULT-C1", OpBlock, PrincipalAgent, ItemData{ClaimGen: new(int64), BlockKind: BlockNeedsInput, Reason: "x"}), ErrItemConflict, "block lost"},
		{"watching on a main nobody says where", 8, itemEv(9, "ULT-C1", OpWatch, PrincipalBrain, ItemData{LandedSHA: itemSHA, LandProof: "origin"}), ErrItemConflict, "watching needs where main was read"},
		{"the operator watches and says no reason", 8, itemEv(9, "ULT-C1", OpWatch, PrincipalOperator, ItemData{LandedSHA: itemSHA, LandProof: ProofLocal, Reason: " "}), ErrItemInvalid, "closing at a later commit needs one"},
		{"code watches with a reason", 8, itemEv(9, "ULT-C1", OpWatch, PrincipalBrain, ItemData{LandedSHA: itemSHA, LandProof: ProofLocal, Reason: "x"}), ErrItemInvalid, "only the operator closes at a later commit"},
		{"a reason of two lines", 8, itemEv(9, "ULT-C1", OpWatch, PrincipalOperator, ItemData{LandedSHA: itemSHA, LandProof: ProofLocal, Reason: "x\ny"}), ErrItemInvalid, "reason holds a control"},
		{"watching without the merge proof", 8, itemEv(9, "ULT-C1", OpWatch, PrincipalBrain, ItemData{LandedSHA: "merged, trust me", LandProof: ProofRemote}), ErrItemConflict, "watching needs the merge proof"},
		{"skipping review", 6, itemEv(7, "ULT-C1", OpDone, PrincipalBrain, ItemData{}), ErrItemConflict, "done does not apply to an item in running"},
		{"an epic is claimed", 1, itemEv(2, "ULT-C", OpBlock, PrincipalOperator, ItemData{BlockKind: BlockApproval, Reason: "x"}), ErrItemConflict, "an epic is never run"},
		{"a task as parent", 2, itemEv(3, "ULT-C2", OpAdd, PrincipalOperator, ItemData{Project: "demo-app", Kind: ItemTask, Parent: "ULT-C1",
			ItemFields: ItemFields{Title: sp("x")}}), ErrItemInvalid, "parent ULT-C1 is not an epic"},
		{"agent blocks on approval", 6, itemEv(7, "ULT-C1", OpBlock, PrincipalAgent, ItemData{BlockKind: BlockApproval, Reason: "x"}), ErrItemForbidden, "an agent blocks on needs_input or capability"},
		{"a block with no reason", 6, itemEv(7, "ULT-C1", OpBlock, PrincipalAgent, ItemData{BlockKind: BlockNeedsInput}), ErrItemInvalid, "a block needs a reason"},
	}
	for _, c := range cases {
		evs := append(append([]ItemEvent{}, itemJourney()[:c.at]...), c.ev)
		_, err := ReplayItems(evs)
		if !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.msg) || !strings.Contains(err.Error(), "seq "+strconv.FormatInt(c.ev.Seq, 10)+" ") {
			t.Errorf("%s: %v; want %v with %q at seq %d", c.name, err, c.is, c.msg, c.ev.Seq)
		}
	}
}

// A set may rewrite the spec of a ready item and strip it in backlog: only
// the strip past backlog is refused (TestItemRulesRefuse).
func TestItemSetKeepsTheSpec(t *testing.T) {
	j := itemJourney()
	ready := append(append([]ItemEvent{}, j[:5]...), itemEv(6, "ULT-C1", OpSet, PrincipalOperator,
		ItemData{ItemFields: ItemFields{Goal: sp("other rows"), Checks: &[]string{"lint"}}}))
	its, err := ReplayItems(ready)
	if err != nil || its["ULT-C1"].Goal != "other rows" || its["ULT-C1"].State != ItemReady {
		t.Fatalf("a set that keeps the spec of a ready item: %v, %+v", err, its["ULT-C1"])
	}
	backlog := append(append([]ItemEvent{}, j[:4]...), itemEv(5, "ULT-C1", OpSet, PrincipalOperator, ItemData{ItemFields: ItemFields{Goal: sp("")}}))
	its, err = ReplayItems(backlog)
	if err != nil || its["ULT-C1"].Goal != "" || its["ULT-C1"].State != ItemBacklog {
		t.Fatalf("a strip in backlog: %v, %+v", err, its["ULT-C1"])
	}
}

// Blocks: a worker asks, the operator answers; code lifts a dependency or
// a due transient block once, and the second block of a kind is the
// operator's.
func TestItemBlockAndUnblock(t *testing.T) {
	base := itemJourney()[:6] // running
	run := func(evs ...ItemEvent) (Item, error) {
		items, err := ReplayItems(append(append([]ItemEvent{}, base...), evs...))
		return items["ULT-C1"], err
	}
	held, gen := int64(2), int64(3)
	due := itemT0.Add(30 * time.Minute)
	block := func(seq int64, by Principal, kind string) ItemEvent {
		d := ItemData{BlockKind: kind, Reason: "why", RunAfter: &due}
		if by == PrincipalAgent {
			d.ClaimGen = &held
		}
		return itemEv(seq, "ULT-C1", OpBlock, by, d)
	}

	it, err := run(itemEv(7, "ULT-C1", OpBlock, PrincipalAgent, ItemData{ClaimGen: &held, BlockKind: BlockNeedsInput, Reason: "Which prefix?"}))
	if err != nil || it.State != ItemBlocked || it.BlockKind != BlockNeedsInput || it.BlockReason != "Which prefix?" || it.BlockCount != 1 {
		t.Fatalf("ask: %+v, %v", it, err)
	}
	if _, err = run(block(7, PrincipalAgent, BlockNeedsInput), itemEv(8, "ULT-C1", OpUnblock, PrincipalAgent, ItemData{})); !errors.Is(err, ErrItemForbidden) {
		t.Errorf("an agent answers its own question: %v", err)
	}
	if _, err = run(block(7, PrincipalAgent, BlockNeedsInput), itemEv(8, "ULT-C1", OpUnblock, PrincipalBrain, ItemData{})); !errors.Is(err, ErrItemConflict) || !strings.Contains(err.Error(), "needs_input block is not lifted by code") {
		t.Errorf("code answers for the operator: %v", err)
	}
	if it, err = run(block(7, PrincipalAgent, BlockNeedsInput), itemEv(8, "ULT-C1", OpUnblock, PrincipalOperator, ItemData{Answer: "DEMO"})); err != nil || it.State != ItemReady {
		t.Errorf("the operator answers: %+v, %v", it, err)
	}
	// transient: not before run_after (seq 20 is minute 20, seq 40 minute 40).
	if _, err = run(block(7, PrincipalBrain, BlockTransient), itemEv(20, "ULT-C1", OpUnblock, PrincipalBrain, ItemData{})); !errors.Is(err, ErrItemConflict) {
		t.Errorf("a transient block lifted early: %v", err)
	}
	if it, err = run(block(7, PrincipalBrain, BlockTransient), itemEv(40, "ULT-C1", OpUnblock, PrincipalBrain, ItemData{})); err != nil || it.State != ItemReady || it.RunAfter != nil {
		t.Errorf("a due transient block: %+v, %v", it, err)
	}
	// The same kind twice in a row goes to the operator.
	twice := []ItemEvent{block(7, PrincipalBrain, BlockTransient), itemEv(40, "ULT-C1", OpUnblock, PrincipalBrain, ItemData{}),
		itemEv(41, "ULT-C1", OpClaim, PrincipalAgent, ItemData{ClaimGen: &gen}), block(42, PrincipalBrain, BlockTransient)}
	if _, err = run(append(twice, itemEv(80, "ULT-C1", OpUnblock, PrincipalBrain, ItemData{}))...); !errors.Is(err, ErrItemConflict) || !strings.Contains(err.Error(), "twice in a row") {
		t.Errorf("a repeated block lifted by code: %v", err)
	}
	if it, err = run(append(twice, itemEv(80, "ULT-C1", OpUnblock, PrincipalOperator, ItemData{}))...); err != nil || it.State != ItemReady || it.BlockCount != 2 {
		t.Errorf("a repeated block lifted by the operator: %+v, %v", it, err)
	}
}

// ready waits on deps: a dep that is not done holds the item in backlog.
func TestItemReadyWaitsOnDeps(t *testing.T) {
	deps := []string{"ULT-C0"}
	checks := []string{"check"}
	evs := []ItemEvent{
		itemEv(1, "ULT-C0", OpAdd, PrincipalOperator, ItemData{Project: "demo-app", Kind: ItemTask, ItemFields: ItemFields{Title: sp("dep")}}),
		itemEv(2, "ULT-C1", OpAdd, PrincipalOperator, ItemData{Project: "demo-app", Kind: ItemTask, ItemFields: ItemFields{Title: sp("x"),
			Goal: sp("g"), Accept: sp("a"), Class: sp("small"), Checks: &checks, Deps: &deps}}),
		itemEv(3, "ULT-C1", OpReady, PrincipalBrain, ItemData{}),
	}
	if _, err := ReplayItems(evs); !errors.Is(err, ErrItemConflict) || !strings.Contains(err.Error(), "waits on a dependency") {
		t.Fatalf("ready over an open dep: %v", err)
	}
	evs[1].Data.Deps = &[]string{}
	if items, err := ReplayItems(evs); err != nil || items["ULT-C1"].State != ItemReady {
		t.Fatalf("ready with no deps: %v", err)
	}
}
