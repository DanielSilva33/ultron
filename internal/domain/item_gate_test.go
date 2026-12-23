package domain

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// Where an unblock leaves an item, per state the block found and whether
// its deps are done.
func TestItemUnblockReturns(t *testing.T) {
	at := itemT0
	whole := Item{ID: "DEMO-1", Kind: ItemTask, State: ItemBlocked, BlockKind: BlockNeedsInput, BlockCount: 1, ApprovedAt: &at,
		Goal: "g", Accept: "a", Class: "small", Checks: []string{"check"}}
	for from, want := range map[ItemState][2]ItemState{ // deps done, deps open
		ItemBacklog:  {ItemBacklog, ItemBacklog},
		ItemReady:    {ItemReady, ItemBacklog},
		ItemRunning:  {ItemReady, ItemBacklog},
		ItemReview:   {ItemReview, ItemReview},
		ItemLanding:  {ItemLanding, ItemLanding},
		ItemWatching: {ItemWatching, ItemWatching},
	} {
		for i, done := range []bool{true, false} {
			it := whole
			it.BlockFrom = from
			got, err := it.Apply(itemEv(2, it.ID, OpUnblock, PrincipalOperator, ItemData{}), ItemFacts{DepsDone: done})
			if err != nil || got.State != want[i] {
				t.Errorf("blocked from %s, deps done %v: %q, %v; want %s", from, done, got.State, err, want[i])
			}
		}
	}
	// A row that lost its approval or a part of its spec goes nowhere.
	for name, strip := range map[string]func(*Item){
		"the operator's approval": func(it *Item) { it.ApprovedAt = nil }, "a class": func(it *Item) { it.Class = "" },
	} {
		it := whole
		it.BlockFrom = ItemReview
		strip(&it)
		if _, err := it.Apply(itemEv(2, it.ID, OpUnblock, PrincipalOperator, ItemData{}), ItemFacts{DepsDone: true}); !errors.Is(err, ErrItemConflict) ||
			!strings.Contains(err.Error(), "review needs "+name) {
			t.Errorf("unblock without %s: %v", name, err)
		}
	}
}

// itemFuzz applies random moves to three items and calls check after each
// one the rules accept. deny names the operator's ops left out.
func itemFuzz(t *testing.T, seed uint64, by []Principal, deny []ItemOp, check func(ItemEvent, Item, map[string]Item)) {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	ids := []string{"DEMO-1", "DEMO-2", "DEMO-3"}
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	forward := map[ItemState]ItemOp{ItemProposed: OpApprove, ItemBacklog: OpReady, ItemReady: OpClaim, ItemRunning: OpReview,
		ItemReview: OpLand, ItemLanding: OpWatch, ItemWatching: OpDone, ItemBlocked: OpUnblock}
	items := map[string]Item{}
	fields := func() (f ItemFields) {
		if r.IntN(3) > 0 {
			f.Goal, f.Accept = sp(pick("g", "g", "g", "g", "")), sp(pick("a", "a", "a", "a", ""))
		}
		if r.IntN(3) > 0 {
			f.Class, f.Checks = sp("small"), &[][]string{{"check"}, {"check"}, {"check"}, {"check"}, {}}[r.IntN(5)]
		}
		if r.IntN(3) == 0 {
			one := 1
			f.MaxAttempts = &one
		}
		if r.IntN(2) == 0 {
			f.Deps = &[][]string{{}, {pick(ids...)}, {"DEMO-404"}}[r.IntN(3)]
		}
		return f
	}
	// Sets and blocks are where the holes were; drop ends an item, so rare.
	moves := slices.Concat(ItemOps, []ItemOp{OpSet, OpSet, OpSet, OpSet, OpBlock, OpBlock, OpUnblock, OpExpire, OpExpire, OpExpire, OpExpire})
	for seq := int64(1); seq <= 120; seq++ {
		id := pick(ids...)
		cur, exists := items[id]
		ev := itemEv(seq, id, moves[r.IntN(len(moves))], by[r.IntN(len(by))], ItemData{})
		// Every second move tries the next step, or no walk gets to done.
		if op, ok := forward[cur.State]; ok && r.IntN(2) == 0 {
			ev.Op = op
			if op != OpApprove && op != OpUnblock {
				ev.By = PrincipalBrain
			}
		}
		if ev.By == PrincipalOperator && slices.Contains(deny, ev.Op) || ev.Op == OpDrop && r.IntN(8) > 0 {
			continue
		}
		if !exists {
			ev.Op = []ItemOp{OpAdd, OpPropose}[r.IntN(2)]
			if ev.By == PrincipalOperator && slices.Contains(deny, ev.Op) {
				ev.Op = OpPropose
			}
		}
		d := &ev.Data
		switch ev.Op {
		case OpAdd, OpPropose:
			d.ItemFields = fields()
			d.Project, d.Kind, d.Title = "demo-app", ItemTask, sp("t")
			if ev.By == PrincipalAgent {
				d.Class, d.Checks = nil, nil
			}
		case OpSet:
			d.ItemFields = fields()
		case OpBlock:
			d.BlockKind, d.Reason = pick(BlockDependency, BlockNeedsInput, BlockCapability, BlockTransient, BlockApproval), "why"
		case OpGrant:
			until := ev.At.Add(time.Duration(r.IntN(3)) * time.Hour)
			d.LaneUntil = &until
		case OpRenew, OpExpire:
			d.LeaseS, d.Pause = 60, pick("", "", "", PauseQuota)
		}
		gen := cur.ClaimGen
		d.ClaimGen, d.HeadSHA, d.ReviewRun, d.LandedSHA, d.LandProof = &gen, itemSHA, "run-2", itemSHA, ProofLocal
		next, err := cur.Apply(ev, itemFactsOf(items, cur, ev))
		if err != nil {
			continue
		}
		items[id] = next
		check(ev, next, items)
	}
}

// The authority property: whatever the sequence, an item is worked on only
// after an operator's add or approve and with a whole spec, and it is ready
// only with every dep done. The approvals are counted here, from the
// events, not read from the item.
func TestItemNoWorkWithoutApproval(t *testing.T) {
	worked := []ItemState{ItemReady, ItemRunning, ItemReview, ItemLanding, ItemWatching, ItemDone}
	all := []Principal{PrincipalOperator, PrincipalAgent, PrincipalBrain}
	for _, c := range []struct {
		name string
		by   []Principal
		deny []ItemOp
	}{
		{"agent and brain", []Principal{PrincipalAgent, PrincipalBrain}, nil},
		{"an operator who never approves", all, []ItemOp{OpAdd, OpApprove}},
		{"everyone", all, nil},
	} {
		seen := map[ItemState]int{}
		expired := map[ItemState]int{}
		lifted, sets := map[ItemState]int{}, map[ItemState]int{} // per state the block or the set found
		for seed := range uint64(1500) {
			approved, from := map[string]bool{}, map[string]ItemState{}
			prev := map[string]ItemState{}
			itemFuzz(t, seed, c.by, c.deny, func(ev ItemEvent, it Item, items map[string]Item) {
				approved[it.ID] = approved[it.ID] || ev.By == PrincipalOperator && (ev.Op == OpAdd || ev.Op == OpApprove)
				switch ev.Op {
				case OpBlock:
					from[it.ID] = prev[it.ID]
				case OpExpire:
					expired[it.State]++
					if it.State == ItemBlocked {
						from[it.ID] = prev[it.ID]
					}
					if prev[it.ID] != ItemRunning || !slices.Contains([]ItemState{ItemReady, ItemBacklog, ItemBlocked}, it.State) {
						t.Errorf("%s, seed %d: a lease took %s from %s to %s", c.name, seed, it.ID, prev[it.ID], it.State)
					}
				case OpUnblock:
					lifted[from[it.ID]]++
				case OpSet:
					sets[prev[it.ID]]++
				}
				prev[it.ID] = it.State
				seen[it.State]++
				if !slices.Contains(worked, it.State) || t.Failed() {
					return
				}
				if !approved[it.ID] {
					t.Errorf("%s, seed %d: %s by %s left %s in %s with no operator approval", c.name, seed, ev.Op, ev.By, it.ID, it.State)
				}
				if it.Goal == "" || it.Accept == "" || it.Class == "" || len(it.Checks) == 0 {
					t.Errorf("%s, seed %d: %s by %s left %s in %s with a hole in the spec", c.name, seed, ev.Op, ev.By, it.ID, it.State)
				}
				if it.State == ItemReady {
					for _, dep := range it.Deps {
						if items[dep].State != ItemDone {
							t.Errorf("%s, seed %d: %s by %s left %s ready over the open dep %s", c.name, seed, ev.Op, ev.By, it.ID, dep)
						}
					}
				}
			})
		}
		// Not vacuous: the free run visits every state and lifts a block
		// from every state one can be put in; the others propose.
		if seen[ItemProposed] == 0 {
			t.Errorf("%s: nothing was proposed", c.name)
		}
		if c.name != "everyone" {
			continue
		}
		if expired[ItemReady] < 10 || expired[ItemBlocked] < 10 {
			t.Errorf("leases that ran out: %v; want 10 or more into ready and blocked", expired)
		}
		for _, s := range ItemStates {
			if seen[s] == 0 {
				t.Errorf("no sequence reached %s", s)
			}
		}
		for _, s := range open {
			if lifted[s] < 10 || sets[s] < 10 {
				t.Errorf("%s: %d blocks lifted, %d sets; want 10 or more of each", s, lifted[s], sets[s])
			}
		}
	}
}
