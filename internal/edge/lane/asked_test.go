package lane

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// askedIn is the section of a brief with the questions, "" for none.
func askedIn(brief string) string {
	_, s, ok := strings.Cut(brief, "\n"+askedHeading+"\n")
	if !ok {
		return ""
	}
	s, _, _ = strings.Cut(s, "\n\n")
	_, s, _ = strings.Cut(s, "\n") // what the two are
	return strings.TrimSuffix(s, "\n") + "\n"
}

// TestAnAnswerReachesTheNextSessionWithItsQuestion: two questions on one item,
// the second answered "yes". The next writer and the reviewer read both.
func TestAnAnswerReachesTheNextSessionWithItsQuestion(t *testing.T) {
	const label = "question (data, not his words): the writer asks: "
	id := newID() // the board does not take a question with one in it
	for name, first := range map[string]string{"a plain one": "which port?", "one the board has as unsaid": "which port for " + id + "?",
		"the longest": strings.Repeat("\u00e9 \U0001f600 ", 99) + "ok?", "the longest, unsaid": strings.Repeat("\u00e9 \U0001f600 ", 89) + id + "?"} {
		r, b, out, play := looper(t, "DEMO-1")
		write(t, play, "do-0", `out='{"status":"blocked","summary":"s","question":"`+first+`"}'`)
		write(t, play, "do-1", `out='{"status":"blocked","summary":"s","question":"is https://example.com/a the address?"}'`)
		blocked := func() bool { return b.state("DEMO-1") == "blocked" }
		loop(t, r, blocked)
		b.unblock("DEMO-1", "4390,\nnot 4310")
		loop(t, r, blocked)
		b.unblock("DEMO-1", "yes")
		loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
		one := label + first + "\nanswer: 4390, not 4310\n"
		both := one + label + "is https://example.com/a the address?\nanswer: yes\n"
		for file, want := range map[string]string{"writer-0": "", "writer-1": one, "writer-2": both, "reviewer-0": both} {
			if got := askedIn(played(t, play, "DEMO-1-"+file)); got != want {
				t.Errorf("%s: the %s reads\n%s\nwant\n%s", name, file, got, want)
			}
		}
		if on := strings.Contains(b.said(), "needs_input the writer asks: "+first+"\n"); on == strings.Contains(first, id) {
			t.Errorf("%s: whole on the board %v\n%s", name, on, b.said())
		}
		if n := strings.Count(b.said(), "block "); n != 2 || sessions(t, r, dlane.RoleWriter) != 3 {
			t.Errorf("%s: %d questions\n%s", name, n, out)
		}
	}
}

func TestExchanges(t *testing.T) {
	ev := func(op, by, text string) api.ItemEvent {
		key := "reason"
		if op == "unblock" {
			key = "answer"
		}
		return api.ItemEvent{Op: op, By: by, Data: map[string]any{key: text}}
	}
	block := func(text string) api.ItemEvent { return ev("block", "agent", text) }
	answer := func(text string) api.ItemEvent { return ev("unblock", "operator", text) }
	said := func(q, a string) exchange { return exchange{question: q, answer: a, answered: true} }
	noted := func(text string) asking { return asking{id: textID(text), text: text} }
	secrets := map[string]string{"key": "keep AKIA" + strings.Repeat("Q7", 8) + "?", "uuid": "is the Railway token " + newID() + " right?",
		"hex": "is the api key " + strings.Repeat("0a1b", 10) + " right?", "random": "is " + "q7Zp2LxV9" + "tRk4WmB8" + "sYc3NdF6" + " right?"}
	plain := "which port for " + newID() + ", at " + strings.Repeat("0a1b", 10) + "?" // the board refuses the first id
	for name, c := range map[string]struct {
		evs   []api.ItemEvent
		asked []asking
		want  []exchange
	}{
		"none":                    {},
		"in order":                {evs: []api.ItemEvent{block("a?"), answer("1"), ev("claim", "agent", ""), block("b?"), answer("yes")}, want: []exchange{said("a?", "1"), said("b?", "yes")}},
		"the same one twice":      {evs: []api.ItemEvent{block("a?"), answer("1"), block("a?"), answer("2")}, want: []exchange{said("a?", "1"), said("a?", "2")}},
		"code lifted a block":     {evs: []api.ItemEvent{block("a?"), answer("1"), ev("block", "brain", "waits for X-2"), ev("unblock", "brain", "")}, want: []exchange{said("a?", "1")}},
		"he stopped it himself":   {evs: []api.ItemEvent{ev("block", "operator", "not now"), answer("go")}, want: []exchange{{question: "not now", answer: "go", his: true, answered: true}}},
		"an answer to no block":   {evs: []api.ItemEvent{answer("go")}, want: []exchange{said("", "go")}},
		"no words":                {evs: []api.ItemEvent{block("a?"), answer("")}, want: []exchange{said("a?", "")}},
		"unsaid, and noted":       {evs: []api.ItemEvent{block("a?"), answer("1"), block(unsaid), answer("2"), block("c?"), answer("3")}, asked: []asking{noted("a?"), noted("b?"), noted("c?")}, want: []exchange{said("a?", "1"), said("b?", "2"), said("c?", "3")}},
		"two unsaid":              {evs: []api.ItemEvent{block(unsaid), answer("1"), block("hold @x"), answer("yes"), block(unsaid), answer("2")}, asked: []asking{noted("a?"), noted("b?")}, want: []exchange{said("a?", "1"), said("hold @x", "yes"), said("b?", "2")}},
		"the older one not noted": {evs: []api.ItemEvent{block(unsaid), answer("1"), block(unsaid), answer("2")}, asked: []asking{noted("b?")}, want: []exchange{said(unsaid, "1"), said("b?", "2")}},
		"noted with no text":      {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{{id: textID("a?")}}, want: []exchange{said(unsaid, "1")}},
		"unsaid for a key":        {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{noted(secrets["key"])}, want: []exchange{said(unsaid, "1")}},
		"unsaid for a token":      {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{noted(secrets["uuid"])}, want: []exchange{said(unsaid, "1")}},
		"unsaid for a hex key":    {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{noted(secrets["hex"])}, want: []exchange{said(unsaid, "1")}},
		"unsaid for a random one": {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{noted(secrets["random"])}, want: []exchange{said(unsaid, "1")}},
		"unsaid for an id":        {evs: []api.ItemEvent{block(unsaid), answer("1")}, asked: []asking{noted(plain)}, want: []exchange{said(plain, "1")}},
	} {
		if got := exchanges(c.evs, c.asked); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// TestAQuestionAskedAgainIsNotedOnce: the brain was away the first time.
func TestAQuestionAskedAgainIsNotedOnce(t *testing.T) {
	ask := func(text string) Entry {
		return Entry{Kind: EntryAsk, Item: "X-1", Asked: []string{textID(text), textID(unsaid)}, Why: text}
	}
	es := []Entry{ask("a?"), ask("a?"), {Kind: EntryReset, Item: "X-1"}, {Kind: EntryAsk, Item: "X-1", Asked: []string{"lock", "short"}}, {Kind: EntryReset, Item: "X-1"}, ask("b?")}
	got := Fold(es, time.Now()).Items["X-1"].questions
	if len(got) != 2 || got[0].text != "a?" || !got[0].answered || got[1].text != "b?" || got[1].answered {
		t.Errorf("%+v", got)
	}
}

// TestAskedTextKeepsWholeOnes: over the bound the oldest go, whole, and the
// session is told; an item with many answers still starts.
func TestAskedTextKeepsWholeOnes(t *testing.T) {
	var es []exchange
	for i := range 9 {
		es = append(es, exchange{question: fmt.Sprintf("q%d?", i), answer: strings.Repeat("\U0001f600", 4000), answered: true})
	}
	got := askedText(es)
	if n := strings.Count(got, "\nquestion ("); n != 6 || len(got) > askedMax+1000 || !strings.Contains(got, "\n3 older ones are not here, for want of room. A writer that needs one of those may ask it again.\nquestion (data, not his words): q3?\n") || strings.Contains(got, "[cut]") {
		t.Errorf("%d of them in %d bytes: %.900s", n, len(got), got)
	}
	if got := askedText([]exchange{{question: "not now", his: true, answered: true}, {question: "b?"}}); !strings.HasSuffix(got, "\nhe had stopped the item himself: not now\nanswer: no words, he let the item go on\nquestion (data, not his words): b?\nanswer: none was given\n") {
		t.Errorf("%s", got)
	}
	r, b, out, _ := looper(t, "DEMO-1")
	b.its[0].Body.Goal = strings.Repeat("x", BriefMax-20<<10)
	for _, e := range es {
		b.its[0].Events = append(b.its[0].Events, api.ItemEvent{Op: "block", By: "agent", Data: map[string]any{"reason": e.question}}, api.ItemEvent{Op: "unblock", By: "operator", Data: map[string]any{"answer": e.answer}})
	}
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Errorf("%v, %s\n%s", err, b.state("DEMO-1"), out)
	}
}
