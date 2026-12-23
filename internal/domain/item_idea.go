package domain

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/ident"
)

// An idea is the operator's own words, sent from the board. Sending it is his ok, for
// the idea and the cards made of it while it is worked on, and nothing else.

const (
	// IdeaCards is how many cards one ok covers.
	IdeaCards = 8
	// IdeaGrant is how long the ok holds.
	IdeaGrant = 7 * 24 * time.Hour
	ideaTitle = 80
)

// IdeaTitle is the first line of the text that says something, cut.
func IdeaTitle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	r := []rune(strings.TrimSpace(line))
	if len(r) > ideaTitle {
		r = append(r[:ideaTitle-1], '…')
	}
	return string(r)
}

func (d ItemData) onlyText() bool {
	return d.Parent == "" && d.Goal == nil && d.Accept == nil && d.OutOfScope == nil && d.Class == nil && d.Checks == nil && d.Deps == nil &&
		d.Touches == nil && d.SpecRef == nil && d.Source == nil
}

// ideaTakes keeps the ops of an idea and of every other item apart.
func (it Item) ideaTakes(op ItemOp) error {
	switch {
	case it.Kind == ItemIdea && slices.Contains([]ItemOp{OpAdopt, OpReview, OpLand, OpWatch, OpGit}, op):
		return itemConflict("%s does not apply to an idea: its cards are what is built", op)
	case it.Kind != ItemIdea && op == OpPlan:
		return itemConflict("only an idea is planned")
	}
	return nil
}

// adopt copies the idea's ok to one of its cards. The bounds are the ok's: of
// this idea, while it is worked on, and no more cards than it covers.
func (it *Item) adopt(ev ItemEvent, f ItemFacts) error {
	idea := f.Idea
	switch {
	case idea == nil || it.Kind != ItemTask || it.Parent != idea.ID || it.Project != idea.Project:
		return itemConflict("adopt needs a task of an idea in its own project")
	case idea.State != ItemRunning:
		return itemConflict("%s is in %s: its ok covers the cards made while it is worked on", idea.ID, idea.State)
	case idea.ApprovedAt == nil || !idea.LaneLive(ev.At):
		return itemConflict("the ok on %s ended", idea.ID)
	case f.Cards >= IdeaCards:
		return itemConflict("%s has %d cards, the most one ok covers", idea.ID, f.Cards)
	}
	if err := it.set(ItemFields{Class: ev.Data.Class, Checks: ev.Data.Checks}); err != nil {
		return err
	}
	at, until := *idea.ApprovedAt, *idea.LaneUntil
	it.ApprovedAt, it.LaneUntil, it.LaneBy = &at, &until, idea.LaneBy
	return nil
}

// IdeaAsk asks for what the ok on an idea does not cover: open cards that its
// plan named and that have no ok of their own.
func IdeaAsk(ids []string) string {
	is, waits, it := "is", "waits", "it"
	if len(ids) > 1 {
		is, waits, it = "are", "wait", "them"
	}
	return strings.Join(ids, ", ") + " " + is + " there already and " + waits + " for your ok: shall I build " + it +
		` as part of this idea? Answer "yes", or say what you want instead.`
}

// IdeaAsked are the cards that question names, nil for any other text.
func IdeaAsked(question string) []string {
	list, _, _ := strings.Cut(question, " there already ")
	list = strings.TrimSuffix(strings.TrimSuffix(list, " is"), " are")
	ids := strings.Split(list, ", ")
	if IdeaAsk(ids) != question || slices.ContainsFunc(ids, func(id string) bool { return !ident.IsItemID(id) }) {
		return nil
	}
	return ids
}

// SaidYes is a bare yes, in either of the operator's languages, with a polite word or two.
// One with a condition is none: any word outside the two lists is one.
func SaidYes(answer string) bool {
	if strings.Contains(answer, "?") {
		return false // the operator asks back
	}
	said := false
	for _, w := range strings.FieldsFunc(strings.ToLower(answer), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if !slices.Contains(yesWords, w) && !slices.Contains(politeWords, w) {
			return false
		}
		said = said || slices.Contains(yesWords, w)
	}
	return said
}

var (
	yesWords    = []string{"yes", "yep", "sure", "ok", "okay", "sim", "pode", "claro", "bora", "vambora"}
	politeWords = []string{"please", "thanks", "go", "ahead", "do", "it", "por", "favor", "ser", "seguir", "fazer", "tocar", "chat", "aí", "ai", "valeu", "obrigado"}
)

// NamedGap is what keeps a card an idea names from ever being ready, "" for
// nothing. class and checks stand in for those it lacks.
func (it Item) NamedGap(class string, checks []string) string {
	it.Class = or(it.Class, class)
	if len(it.Checks) == 0 {
		it.Checks = checks
	}
	return it.specGap()
}
