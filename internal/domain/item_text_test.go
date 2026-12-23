package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Text the operator cannot see is refused in every free-text field, on the
// path the service and the replay share.
func TestItemRefusesInvisibleText(t *testing.T) {
	runes := map[string]string{"bidi override": "\u202e", "zero width space": "\u200b", "tag": "\U000e0041", "variation selector": "\ufe0f",
		"line separator": "\u2028", "carriage return": "\r", "next line": "\u0085", "hangul filler": "\u3164", "not UTF-8": "\xff"}
	open := func(s ItemState) Item {
		return Item{ID: "DEMO-1", Kind: ItemTask, State: s, BlockKind: BlockApproval, BlockFrom: ItemBacklog}
	}
	create := func(set func(*ItemData, string)) func(string) error {
		return func(v string) error {
			d := ItemData{Project: "demo-app", Kind: ItemTask, ItemFields: ItemFields{Title: sp("t")}}
			set(&d, v)
			_, err := Item{}.Apply(itemEv(1, "DEMO-1", OpPropose, PrincipalOperator, d), ItemFacts{DepsDone: true})
			return err
		}
	}
	move := func(from ItemState, op ItemOp, by Principal, set func(*ItemData, string)) func(string) error {
		return func(v string) error {
			d := ItemData{ClaimGen: new(int64), BlockKind: BlockApproval, HeadSHA: itemSHA}
			set(&d, v)
			it := open(from)
			now := itemEv(1, "DEMO-1", op, by, d)
			it.ApprovedAt, it.Goal, it.Accept, it.Class, it.Checks = &now.At, "g", "a", "small", []string{"check"}
			_, err := it.Apply(now, ItemFacts{DepsDone: true})
			return err
		}
	}
	for field, try := range map[string]func(string) error{
		"title":        create(func(d *ItemData, v string) { d.Title = &v }),
		"goal":         create(func(d *ItemData, v string) { d.Goal = &v }),
		"context":      create(func(d *ItemData, v string) { d.Context = &v }),
		"accept":       create(func(d *ItemData, v string) { d.Accept = &v }),
		"out_of_scope": create(func(d *ItemData, v string) { d.OutOfScope = &v }),
		"spec_ref":     create(func(d *ItemData, v string) { d.SpecRef = &v }),
		"touches":      create(func(d *ItemData, v string) { d.Touches = &[]string{v} }),
		"dedup_key":    create(func(d *ItemData, v string) { d.DedupKey = v }),
		"source id":    create(func(d *ItemData, v string) { d.Source = &ItemSource{Kind: "k", ExternalID: v} }),
		"source url":   create(func(d *ItemData, v string) { d.Source = &ItemSource{Kind: "k", URL: "https://" + v} }),
		"holder":       move(ItemReady, OpClaim, PrincipalAgent, func(d *ItemData, v string) { d.Holder = v }),
		"block reason": move(ItemReady, OpBlock, PrincipalOperator, func(d *ItemData, v string) { d.Reason = v }),
		"answer":       move(ItemBlocked, OpUnblock, PrincipalOperator, func(d *ItemData, v string) { d.Answer = v }),
		"drop reason":  move(ItemReady, OpDrop, PrincipalOperator, func(d *ItemData, v string) { d.Reason = v }),
		"review_run":   move(ItemReview, OpLand, PrincipalBrain, func(d *ItemData, v string) { d.ReviewRun = v }),
	} {
		if err := try("plain text, não"); err != nil {
			t.Errorf("anchor %s: %v", field, err)
		}
		for name, r := range runes {
			// At an edge too: the journal keeps a text as it was sent.
			for _, v := range []string{"plain" + r + "text", r + "text", "plain" + r} {
				if err := try(v); !errors.Is(err, ErrItemInvalid) {
					t.Errorf("%s holds a %s in %q: %v", field, name, v, err)
				}
			}
		}
	}
}

// A text over the limit is refused with the limit and its size, when it is
// filed and when it is set, so that no reader ever has to cut it.
func TestItemTextLimit(t *testing.T) {
	filed := func(f ItemFields) (Item, error) {
		return Item{}.Apply(itemEv(1, "DEMO-1", OpAdd, PrincipalOperator, ItemData{Project: "demo-app", Kind: ItemTask, ItemFields: f}), ItemFacts{DepsDone: true})
	}
	set := func(f ItemFields) (Item, error) {
		return Item{ID: "DEMO-1", Kind: ItemTask, State: ItemBacklog, Title: "t"}.Apply(itemEv(2, "DEMO-1", OpSet, PrincipalOperator, ItemData{ItemFields: f}), ItemFacts{DepsDone: true})
	}
	answered := func(v string) (Item, error) {
		it := Item{ID: "DEMO-1", Kind: ItemTask, State: ItemBlocked, BlockKind: BlockNeedsInput, BlockFrom: ItemBacklog, Title: "t"}
		return it.Apply(itemEv(2, "DEMO-1", OpUnblock, PrincipalOperator, ItemData{Answer: v}), ItemFacts{DepsDone: true})
	}
	for name, c := range map[string]struct {
		max int
		put func(f *ItemFields, v *string)
		got func(Item) string
	}{
		"title":        {160, func(f *ItemFields, v *string) { f.Title = v }, func(it Item) string { return it.Title }},
		"goal":         {4000, func(f *ItemFields, v *string) { f.Goal = v }, func(it Item) string { return it.Goal }},
		"context":      {4000, func(f *ItemFields, v *string) { f.Context = v }, func(it Item) string { return it.Context }},
		"accept":       {4000, func(f *ItemFields, v *string) { f.Accept = v }, func(it Item) string { return it.Accept }},
		"out_of_scope": {4000, func(f *ItemFields, v *string) { f.OutOfScope = v }, func(it Item) string { return it.OutOfScope }},
	} {
		for how, write := range map[string]func(ItemFields) (Item, error){"filed": filed, "set": set} {
			for _, size := range []int{c.max, c.max + 1, 5000} {
				v, f := strings.Repeat("\u00e9", size), ItemFields{Title: sp("t")}
				c.put(&f, &v)
				it, err := write(f)
				if size == c.max {
					if err != nil || c.got(it) != v {
						t.Errorf("%s %s at the limit: %v, %d bytes kept of %d", name, how, err, len(c.got(it)), len(v))
					}
				} else if want := fmt.Sprintf("%s is over %d characters: it has %d", name, c.max, size); !errors.Is(err, ErrItemInvalid) || !strings.HasSuffix(err.Error(), want) {
					t.Errorf("%s %s with %d characters: %v, want %q", name, how, size, err, want)
				}
			}
		}
	}
	for name, v := range map[string]string{"at the limit": strings.Repeat("\u00e9", 4000), "at the limit, with space around it": "\n " + strings.Repeat("\u00e9", 4000) + " \n"} {
		if _, err := answered(v); err != nil {
			t.Errorf("an answer %s: %v", name, err)
		}
		if it, err := set(ItemFields{Goal: &v}); err != nil || it.Goal != strings.TrimSpace(v) {
			t.Errorf("a goal %s: %v, %d bytes kept", name, err, len(it.Goal))
		}
	}
	if _, err := answered(strings.Repeat("\u00e9", 4001)); !errors.Is(err, ErrItemInvalid) || !strings.HasSuffix(err.Error(), "answer is over 4000 characters: it has 4001") {
		t.Errorf("an answer over the limit: %v", err)
	}
}

// The lists of an item are bound together, so a page of rows stays small.
func TestItemListTotal(t *testing.T) {
	long := make([]string, 20)
	for i := range long {
		long[i] = string(rune('a'+i)) + pad(250)
	}
	it := Item{ID: "DEMO-1"}
	if err := it.set(ItemFields{Touches: &long}); !errors.Is(err, ErrItemInvalid) {
		t.Errorf("20 x 251 characters: %v", err)
	}
	short := long[:10]
	if err := it.set(ItemFields{Touches: &short}); err != nil {
		t.Errorf("anchor: %v", err)
	}
}

func pad(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'x'
	}
	return string(b)
}

// The journal keeps a text as it was sent, so the space around it is bounded
// too: a megabyte of it would make the item unreadable for every reader.
func TestItemRefusesAPaddedText(t *testing.T) {
	for n, ok := range map[int]bool{itemLineMax - 1: true, itemLineMax + 1: false, 1 << 20: false} {
		goal := strings.Repeat("g", itemSectionMax) + strings.Repeat(" ", n)
		d := ItemData{Project: "demo-app", Kind: ItemTask, ItemFields: ItemFields{Title: sp("t"), Goal: &goal}}
		_, err := Item{}.Apply(itemEv(1, "DEMO-1", OpPropose, PrincipalAgent, d), ItemFacts{DepsDone: true})
		if (err == nil) != ok || !ok && !strings.Contains(err.Error(), fmt.Sprintf("goal is over %d characters: it has %d", itemSectionMax, itemSectionMax+n)) {
			t.Errorf("%d spaces behind it: %.120v", n, err)
		}
	}
}
