package postgres

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

const ideaText = "Show the week on the home page\n\nWith the days that passed in grey."

func ideaCard(title string, after ...int) itemsvc.Card {
	return itemsvc.Card{Title: title, Goal: "a goal", Accept: "a proof", Priority: 2, Touches: []string{"web/"}, After: after}
}

func ideaSent(t *testing.T, svc itemsvc.Service) domain.Item {
	t.Helper()
	it, err := svc.Suggest(t.Context(), "web", "demo-app", ideaText)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func ideaClaimed(t *testing.T, svc itemsvc.Service, id, holder string) domain.Item {
	t.Helper()
	it, err := svc.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return itemMove(t, svc, domain.PrincipalAgent, id, domain.OpClaim, domain.ItemData{ClaimGen: &it.ClaimGen, Holder: holder}, domain.ItemRunning)
}

// ideaSession is a session as the CLI names one: the head of its UUID.
const ideaSession = "4f0c2a9e"

func ideaProposal(parent, title, run string) domain.ItemData {
	goal, accept := "a goal", "a proof"
	return domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, Parent: parent, Run: run,
		ItemFields: domain.ItemFields{Title: &title, Goal: &goal, Accept: &accept}}
}

func ideaProposed(t *testing.T, svc itemsvc.Service, parent, title, run string) domain.Item {
	t.Helper()
	c, _, err := svc.Create(t.Context(), domain.PrincipalAgent, "api", domain.OpPropose, "", ideaProposal(parent, title, run))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func ideaPlan(run domain.Item, existing ...string) itemsvc.Plan {
	return itemsvc.Plan{ClaimGen: run.ClaimGen, Class: "small", Check: "check", Existing: existing}
}

func ideaVerified(t *testing.T, svc itemsvc.Service) {
	t.Helper()
	if err := svc.Verify(t.Context()); err != nil {
		t.Errorf("the journal's fold is not the rows: %v", err)
	}
}

func TestIdeaIsReadyUnderHisOk(t *testing.T) {
	svc, _, _ := itemDB(t)
	it := ideaSent(t, svc)
	if it.State != domain.ItemReady || it.Kind != domain.ItemIdea || it.Priority != 1 || it.Title != "Show the week on the home page" || it.Context != ideaText {
		t.Fatalf("idea = %+v", it)
	}
	if left := it.LaneUntil.Sub(it.CreatedAt); left != 7*24*time.Hour || it.LaneBy != "operator" || it.OriginTrust != domain.TrustOperator {
		t.Errorf("its ok = %s by %q, trust %q", left, it.LaneBy, it.OriginTrust)
	}
	if ev := itemLast(t, svc, it.ID); ev.Op != domain.OpReady {
		t.Errorf("last event = %+v", ev)
	}
	for _, bad := range []string{"", "  \n ", strings.Repeat("x", 4001)} {
		if _, err := svc.Suggest(t.Context(), "web", "demo-app", bad); !errors.Is(err, domain.ErrItemInvalid) {
			t.Errorf("a text of %d characters: %v", len(bad), err)
		}
	}
	title, text := "t", "x"
	idea := domain.ItemData{Project: "demo-app", Kind: domain.ItemIdea, ItemFields: domain.ItemFields{Title: &title, Context: &text}}
	if _, _, err := svc.Create(t.Context(), domain.PrincipalAgent, "api", domain.OpPropose, "", idea); !errors.Is(err, domain.ErrItemForbidden) {
		t.Errorf("an agent's idea: %v", err)
	}
	ideaVerified(t, svc)
}

func TestIdeaOkGoesToItsCardsOnly(t *testing.T) {
	svc, _, _ := itemDB(t)
	idea := ideaSent(t, svc)
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	plan := itemsvc.Plan{ClaimGen: run.ClaimGen, Class: "small", Check: "check", Cards: []itemsvc.Card{ideaCard("one"), ideaCard("two", 1)}}

	// While the lane works on it, an agent's card is a proposal and no more.
	sneak := func(when string) {
		title := "sneaked " + when
		c, _, err := svc.Create(t.Context(), domain.PrincipalAgent, "api", domain.OpPropose, "", domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, Parent: idea.ID,
			ItemFields: domain.ItemFields{Title: &title}})
		if err != nil || c.State != domain.ItemProposed || c.ApprovedAt != nil || c.LaneUntil != nil {
			t.Errorf("%s an agent's card = %s, approved %v, ok %v, %v", when, c.State, c.ApprovedAt, c.LaneUntil, err)
		}
	}
	sneak("before")

	for name, bad := range map[string]itemsvc.Plan{
		"nine cards":    {ClaimGen: run.ClaimGen, Class: "small", Check: "check", Cards: slices.Repeat([]itemsvc.Card{ideaCard("x")}, 9)},
		"no card":       {ClaimGen: run.ClaimGen, Class: "small", Check: "check"},
		"an old claim":  {ClaimGen: run.ClaimGen - 1, Class: "small", Check: "check", Cards: plan.Cards},
		"a later card":  {ClaimGen: run.ClaimGen, Class: "small", Check: "check", Cards: []itemsvc.Card{ideaCard("x", 1)}},
		"an empty goal": {ClaimGen: run.ClaimGen, Class: "small", Check: "check", Cards: []itemsvc.Card{ideaCard("x"), {Title: "y", Accept: "z"}}},
		"no such item":  {ClaimGen: run.ClaimGen, Class: "small", Check: "check", Existing: []string{"DEMOAPP-999"}},
		"itself":        {ClaimGen: run.ClaimGen, Class: "small", Check: "check", Existing: []string{idea.ID}},
	} {
		_, _, err := svc.PlanIdea(t.Context(), idea.ID, bad)
		if err == nil {
			t.Fatalf("%s was taken", name)
		}
	}
	it, cards, err := svc.PlanIdea(t.Context(), idea.ID, plan)
	if err != nil {
		t.Fatal(err)
	}
	if it.State != domain.ItemWatching || cards[0].State != domain.ItemReady || cards[1].State != domain.ItemBacklog || !slices.Equal(cards[1].Deps, []string{cards[0].ID}) {
		t.Errorf("idea %s, cards %s %s on %q", it.State, cards[0].State, cards[1].State, cards[1].Deps)
	}
	for _, c := range cards {
		if c.Parent != idea.ID || !c.LaneUntil.Equal(*idea.LaneUntil) || !c.ApprovedAt.Equal(*idea.ApprovedAt) || c.Class != "small" || !slices.Equal(c.Checks, []string{"check"}) || c.OriginTrust != domain.TrustAgent {
			t.Errorf("card = %+v", c)
		}
	}
	sneak("after")
	if _, _, err := svc.PlanIdea(t.Context(), idea.ID, plan); !errors.Is(err, domain.ErrItemConflict) {
		t.Errorf("a second plan: %v", err)
	}
	ideaVerified(t, svc)

	itemLand(t, svc, cards[0].ID)
	if s := itemState(t, svc, idea.ID); s != domain.ItemWatching {
		t.Errorf("with a card open the idea is %s", s)
	}
	v, err := svc.View(t.Context(), idea.ID)
	if err != nil || v.Done != 1 || v.Total != 4 { // the two proposals show, and hold nothing back
		t.Errorf("progress = %d of %d, %v", v.Done, v.Total, err)
	}
	itemMove(t, svc, domain.PrincipalOperator, cards[1].ID, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	if s := itemState(t, svc, idea.ID); s != domain.ItemDone {
		t.Errorf("with its last card closed the idea is %s", s)
	}
	ideaVerified(t, svc)
}

func TestIdeaNamesACardThatIsThere(t *testing.T) {
	svc, _, _ := itemDB(t)
	have := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	until := itemT0.Add(48 * time.Hour)
	have = itemMove(t, svc, itOperator, have.ID, domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReady)
	idea := ideaSent(t, svc)
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	it, _, err := svc.PlanIdea(t.Context(), idea.ID, itemsvc.Plan{ClaimGen: run.ClaimGen, Class: "small", Check: "check", Existing: []string{have.ID}})
	if err != nil || it.State != domain.ItemWatching {
		t.Fatalf("idea = %s, %v", it.State, err)
	}
	if got, _ := svc.Get(t.Context(), have.ID); !got.LaneUntil.Equal(*have.LaneUntil) || got.Parent != "" {
		t.Errorf("the ok went to a card the idea did not make: %+v", got)
	}
	itemLand(t, svc, have.ID)
	if s := itemState(t, svc, idea.ID); s != domain.ItemDone {
		t.Errorf("idea = %s", s)
	}
	ideaVerified(t, svc)
}

func TestIdeaOfASession(t *testing.T) {
	svc, _, _ := itemDB(t)
	itemAdd(t, svc, "", itemSpec(), domain.ItemReady) // his class and check
	idea := ideaSent(t, svc)
	propose := func(title string) domain.Item { return ideaProposed(t, svc, idea.ID, title, ideaSession) }
	if c := propose("unclaimed"); c.State != domain.ItemProposed {
		t.Errorf("a card of an idea nobody works on = %s", c.State)
	}
	ideaClaimed(t, svc, idea.ID, ideaSession)
	for _, run := range []string{"", "0b5e7a11", "lane-1234abcd"} {
		if c := ideaProposed(t, svc, idea.ID, "by "+run, run); c.State != domain.ItemProposed || c.ApprovedAt != nil || c.LaneUntil != nil {
			t.Errorf("a card by %q, who does not hold the idea = %s, ok %v", run, c.State, c.LaneUntil)
		}
	}
	var ids []string
	for i := range 8 {
		c := propose("card " + string(rune('a'+i)))
		if c.State != domain.ItemReady || c.LaneUntil == nil {
			t.Errorf("card %d = %s, ok %v", i+1, c.State, c.LaneUntil)
		}
		ids = append(ids, c.ID)
	}
	// Past the ok it is a proposal, and those have their own caps.
	if _, _, err := svc.Create(t.Context(), domain.PrincipalAgent, "api", domain.OpPropose, "", ideaProposal(idea.ID, "the ninth", ideaSession)); !errors.Is(err, domain.ErrItemQuota) {
		t.Errorf("a ninth card: %v", err)
	}
	itemLand(t, svc, ids[0])
	if s := itemState(t, svc, idea.ID); s != domain.ItemWatching {
		t.Errorf("once a card landed the idea is %s", s)
	}
	for _, id := range ids[1:] {
		itemMove(t, svc, domain.PrincipalOperator, id, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	}
	if s := itemState(t, svc, idea.ID); s != domain.ItemDone {
		t.Errorf("idea = %s", s)
	}
	ideaVerified(t, svc)
}

func TestIdeaOkEnds(t *testing.T) {
	svc, _, _ := itemDB(t)
	idea := ideaSent(t, svc)
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	itemMove(t, svc, domain.PrincipalOperator, idea.ID, domain.OpRevoke, domain.ItemData{}, domain.ItemRunning)
	_, _, err := svc.PlanIdea(t.Context(), idea.ID, itemsvc.Plan{ClaimGen: run.ClaimGen, Class: "small", Check: "check", Cards: []itemsvc.Card{ideaCard("one")}})
	if !errors.Is(err, domain.ErrItemConflict) || !strings.Contains(err.Error(), "the ok on") {
		t.Errorf("cards with no ok: %v", err)
	}
}

func TestIdeaTakesNoCardOnceItIsPlanned(t *testing.T) {
	svc, app, _ := itemDB(t)
	itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	idea := ideaSent(t, svc)
	ideaClaimed(t, svc, idea.ID, ideaSession)
	propose := func(title string) domain.Item { return ideaProposed(t, svc, idea.ID, title, ideaSession) }
	if c := propose("in time"); c.State != domain.ItemReady {
		t.Fatalf("card = %s", c.State)
	}
	// Its session went away: the lease that runs out plans it, and gives it to nobody again.
	sweep := &itemsvc.Sweeper{Store: Item{Pool: app}, Log: slog.New(slog.DiscardHandler), Lease: time.Hour, Now: func() time.Time { return idea.CreatedAt.Add(3 * time.Hour) }}
	if _, err := sweep.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := itemState(t, svc, idea.ID); s != domain.ItemWatching {
		t.Errorf("after its lease the idea is %s", s)
	}
	if c := propose("late"); c.State != domain.ItemProposed || c.LaneUntil != nil || c.ApprovedAt != nil {
		t.Errorf("a late card = %s, ok %v", c.State, c.LaneUntil)
	}
	ideaVerified(t, svc)
}

// A card with no ok would hold the idea back for ever and say nothing.
func TestIdeaAsksForACardWithNoOk(t *testing.T) {
	for way, say := range map[string]func(*testing.T, itemsvc.Service, string){
		"the terminal": func(t *testing.T, svc itemsvc.Service, id string) {
			itemMove(t, svc, itOperator, id, domain.OpUnblock, domain.ItemData{Answer: "Yes"}, domain.ItemReady)
		},
		"the page": func(t *testing.T, svc itemsvc.Service, id string) {
			if it, err := svc.Answer(t.Context(), id, itemLast(t, svc, id).Seq, "Pode sim"); err != nil || it.State != domain.ItemReady {
				t.Fatalf("his answer: %s, %v", it.State, err)
			}
		},
	} {
		t.Run(way, func(t *testing.T) { ideaAsksForACardWithNoOk(t, say) })
	}
}

func ideaAsksForACardWithNoOk(t *testing.T, say func(*testing.T, itemsvc.Service, string)) {
	svc, _, _ := itemDB(t)
	his := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	agents := ideaProposed(t, svc, "", "an agent's", "")
	idea := ideaSent(t, svc)
	named := func() (domain.Item, []domain.Item, error) {
		p := ideaPlan(ideaClaimed(t, svc, idea.ID, "lane-1234abcd"), his.ID, agents.ID)
		p.Cards = []itemsvc.Card{ideaCard("one")}
		return svc.PlanIdea(t.Context(), idea.ID, p)
	}
	it, cards, err := named()
	if err != nil || it.State != domain.ItemBlocked || it.BlockKind != domain.BlockNeedsInput || it.BlockReason != domain.IdeaAsk([]string{his.ID, agents.ID}) || len(cards) != 0 {
		t.Fatalf("idea = %s %q %q, %d cards, %v", it.State, it.BlockKind, it.BlockReason, len(cards), err)
	}
	for _, id := range []string{his.ID, agents.ID} {
		if c, _ := svc.Get(t.Context(), id); c.LaneUntil != nil {
			t.Errorf("%s has an ok before he answered", id)
		}
	}
	say(t, svc, idea.ID)
	for _, id := range []string{his.ID, agents.ID} {
		if c, _ := svc.Get(t.Context(), id); c.State != domain.ItemReady || c.LaneUntil == nil || !c.LaneUntil.Equal(*idea.LaneUntil) || c.LaneBy != "operator" {
			t.Errorf("after his yes %s = %s, ok %v, class %q", id, c.State, c.LaneUntil, c.Class)
		}
	}
	if it, cards, err = named(); err != nil || it.State != domain.ItemWatching || len(cards) != 1 {
		t.Fatalf("idea = %s, %d cards, %v", it.State, len(cards), err)
	}
	ideaVerified(t, svc)
}

func TestIdeaTakesNoForAnAnswer(t *testing.T) {
	svc, _, _ := itemDB(t)
	have := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	idea := ideaSent(t, svc)
	if it, _, err := svc.PlanIdea(t.Context(), idea.ID, ideaPlan(ideaClaimed(t, svc, idea.ID, "lane-1234abcd"), have.ID)); err != nil || it.State != domain.ItemBlocked {
		t.Fatalf("idea = %s, %v", it.State, err)
	}
	itemMove(t, svc, itOperator, idea.ID, domain.OpUnblock, domain.ItemData{Answer: "yes, but only the grey"}, domain.ItemReady)
	if c, _ := svc.Get(t.Context(), have.ID); c.LaneUntil != nil {
		t.Error("a yes with a condition gave an ok")
	}
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	if _, _, err := svc.PlanIdea(t.Context(), idea.ID, ideaPlan(run, have.ID)); !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(err.Error(), "did not say yes") {
		t.Errorf("named again: %v", err)
	}
	p := ideaPlan(run)
	p.Cards = []itemsvc.Card{ideaCard("its own")}
	if it, _, err := svc.PlanIdea(t.Context(), idea.ID, p); err != nil || it.State != domain.ItemWatching {
		t.Errorf("idea = %s, %v", it.State, err)
	}
}

func TestIdeaRefusesACardThatCannotBeBuilt(t *testing.T) {
	svc, _, _ := itemDB(t)
	bare := domain.ItemData{Project: "demo-app", Kind: domain.ItemTask, ItemFields: domain.ItemFields{Title: ptr("bare")}}
	noSpec := ideaProposed(t, svc, "", "an agent's", "")
	done := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	itemLand(t, svc, done.ID)
	dropped := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	itemMove(t, svc, itOperator, dropped.ID, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	noGoal := itemAdd(t, svc, "", bare, domain.ItemBacklog)
	first := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	waits := itemAdd(t, svc, "", itemSpec(first.ID), domain.ItemBacklog)
	idea := ideaSent(t, svc)
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	for id, want := range map[string]string{done.ID: "is done", dropped.ID: "is dropped", noGoal.ID: "the Goal and Accept", waits.ID: "waits for " + first.ID} {
		_, _, err := svc.PlanIdea(t.Context(), idea.ID, ideaPlan(run, id))
		if !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", id, err, want)
		}
	}
	if s := itemState(t, svc, idea.ID); s != domain.ItemRunning {
		t.Fatalf("idea = %s", s)
	}
	if it, _, err := svc.PlanIdea(t.Context(), idea.ID, ideaPlan(run, noSpec.ID, waits.ID, first.ID)); err != nil || it.State != domain.ItemBlocked {
		t.Errorf("both named: %s, %v", it.State, err)
	}
}

func TestIdeaNamesNoCardWithoutACheck(t *testing.T) {
	svc, _, _ := itemDB(t)
	c := ideaProposed(t, svc, "", "no task of his has a check", "")
	idea := ideaSent(t, svc)
	run := ideaClaimed(t, svc, idea.ID, "lane-1234abcd")
	if _, _, err := svc.PlanIdea(t.Context(), idea.ID, ideaPlan(run, c.ID)); !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(err.Error(), "a named check") {
		t.Errorf("named: %v", err)
	}
}

func TestIdeaCardsLeaveTheAgentsTheirDay(t *testing.T) {
	svc, _, _ := itemDB(t)
	idea := ideaSent(t, svc)
	p := ideaPlan(ideaClaimed(t, svc, idea.ID, "lane-1234abcd"))
	p.Cards = slices.Repeat([]itemsvc.Card{ideaCard("x")}, 8)
	if _, _, err := svc.PlanIdea(t.Context(), idea.ID, p); err != nil {
		t.Fatal(err)
	}
	for range domain.ProposalsPerProjectDay {
		ideaProposed(t, svc, "", "an agent's", "")
	}
	if _, _, err := svc.Create(t.Context(), domain.PrincipalAgent, "api", domain.OpPropose, "", ideaProposal("", "one more", "")); !errors.Is(err, domain.ErrItemQuota) {
		t.Errorf("past the day: %v", err)
	}
}

// An older brain ends an item and knows of no idea.
func TestIdeaLeftOpenIsClosedByTheSweep(t *testing.T) {
	t.Run("its own card first", func(t *testing.T) { ideaLeftOpen(t, false) })
	t.Run("the named one first", func(t *testing.T) { ideaLeftOpen(t, true) })
}

func ideaLeftOpen(t *testing.T, namedFirst bool) {
	svc, app, _ := itemDB(t)
	idea := ideaSent(t, svc)
	p := ideaPlan(ideaClaimed(t, svc, idea.ID, "lane-1234abcd"))
	have := itemAdd(t, svc, "", itemSpec(), domain.ItemReady)
	until := itemT0.Add(48 * time.Hour)
	have = itemMove(t, svc, itOperator, have.ID, domain.OpGrant, domain.ItemData{LaneUntil: &until}, domain.ItemReady)
	p.Cards, p.Existing = []itemsvc.Card{ideaCard("one")}, []string{have.ID}
	_, cards, err := svc.PlanIdea(t.Context(), idea.ID, p)
	if err != nil {
		t.Fatal(err)
	}
	if cards = append(cards, have); namedFirst {
		slices.Reverse(cards)
	}
	listed := func() (ids []string) {
		if err := (Item{Pool: app}).WriteSweep(t.Context(), func(tx domain.SweepTx) (err error) {
			ids, err = tx.IdeasOver(t.Context(), 9)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := listed(); len(ids) != 0 { // the rules would refuse it too, but it would fill the batch
		t.Errorf("listed with both cards open: %q", ids)
	}
	sweep := &itemsvc.Sweeper{Store: Item{Pool: app}, Log: slog.New(slog.DiscardHandler)}
	for i, c := range cards {
		err := Item{Pool: app}.Write(t.Context(), func(tx domain.ItemTx) error {
			_, err := tx.Apply(t.Context(), domain.ItemEvent{ItemID: c.ID, Op: domain.OpDrop, By: itOperator, Channel: "cli", At: idea.CreatedAt.Add(time.Hour), Data: domain.ItemData{Reason: "x"}})
			return err
		})
		if err != nil || itemState(t, svc, idea.ID) != domain.ItemWatching {
			t.Fatalf("the fixture: %v", err)
		}
		if ids := listed(); slices.Contains(ids, idea.ID) != (i == 1) {
			t.Errorf("listed after card %d: %q", i+1, ids)
		}
		res, err := sweep.Pass(t.Context())
		if last := i == 1; err != nil || slices.Contains(res.Closed, idea.ID) != last || (itemState(t, svc, idea.ID) == domain.ItemDone) != last {
			t.Errorf("after card %d: closed %q, idea %s, %v", i+1, res.Closed, itemState(t, svc, idea.ID), err)
		}
	}
	ideaVerified(t, svc)
}
