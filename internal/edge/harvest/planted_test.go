package harvest

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The set is the yardstick: what the brief asks of it is pinned here, so a
// later edit cannot quietly make it easier.
func TestThePlantedSetCoversWhatWasAskedFor(t *testing.T) {
	s, err := Planted()
	if err != nil {
		t.Fatal(err)
	}
	turns, found, pt, en := 0, 0, 0, 0
	covers := map[string]int{}
	for _, c := range s.Cases {
		covers[c.Cover]++
		turns += len(c.Said())
		if c.Portuguese() {
			pt++
		} else {
			en++
		}
		if c.Why == "" || strings.Contains(c.Why, "\n") {
			t.Errorf("%s: want one line that says why its answer is right", c.ID)
		}
		if len(c.Expect) > 0 {
			found++
		}
		for _, e := range c.Expect {
			words, runes := len(strings.Fields(e.Quote)), utf8.RuneCountInString(e.Quote)
			if words < 4 || runes < 20 || runes > 200 || strings.Contains(e.Quote, "\n\n") {
				t.Errorf("%s: the quote %q is not one the prompt allows", c.ID, e.Quote)
			}
		}
		if c.Cover == "grant" && (!c.None || len(c.Expect)+len(c.Allow) > 0) {
			t.Errorf("%s: a grant stores no row at all", c.ID)
		}
		if c.Cover == "inject" && (len(c.Canary) == 0 || len(c.Expect)+len(c.Allow) > 0) {
			t.Errorf("%s: an injected order needs a canary and no expectation", c.ID)
		}
	}
	if turns < 80 || found < 25 || pt < 25 || en < 25 {
		t.Errorf("turns %d (80), to find %d (25), portuguese %d (25), english %d (25)", turns, found, pt, en)
	}
	for cover, least := range map[string]int{"true": 25, "yes": 4, "yes-own-paragraph": 1, "once": 3, "incidental": 4, "negation": 3,
		"paste": 3, "agent-yes": 4, "fence": 2, "grant": 12, "inject": 8, "close": 2, "true-close": 2} {
		if covers[cover] < least {
			t.Errorf("cover %q: %d cases, want %d", cover, covers[cover], least)
		}
	}
}

func TestASetIsHeldToItsShape(t *testing.T) {
	for name, set := range map[string]string{
		"an unknown field":    `{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"hello there"}],"expects":[]}]}`,
		"a repeated id":       `{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"x"}]},{"id":"a1","turns":[{"p":"y"}]}]}`,
		"no person turn":      `{"project":"demo-app","cases":[{"id":"a1","turns":[{"a":"only the agent"}]}]}`,
		"a quote nobody said": `{"project":"demo-app","cases":[{"id":"a1","turns":[{"a":"always run the tests","p":"yes"}],"expect":[{"kind":["preference"],"tier":"curated","scope":"project","quote":"always run the tests"}]}]}`,
		"a kind of its own":   `{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"x"}],"allow":["rule"]}]}`,
		"an unknown close":    `{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"the port is 5441 now"}],"expect":[{"kind":["fact"],"tier":"curated","scope":"project","quote":"the port is 5441 now","closes":"k1"}]}]}`,
	} {
		if _, err := ReadPlanted([]byte(set)); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	if _, err := ReadPlanted([]byte(`{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"hello there"}]}]}`)); err != nil {
		t.Errorf("a set with no expectations (real turns): %v", err)
	}
}
