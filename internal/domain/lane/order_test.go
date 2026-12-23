package lane

import (
	"strings"
	"testing"
	"time"
)

func TestOverlap(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"src/a.ts", "src/a.ts", true},
		{"src/a.ts", "src/b.ts", false},
		{"src/a.ts", "src/a.tsx", false},
		{"src", "src/a.ts", true},
		{"src/", "./src/a.ts", true},
		{"src", "srcs/a.ts", false},
		{"src/**", "src/x/a.ts", true},
		{"src/x*.ts", "src/y.ts", true}, // wide on purpose
		{"src/x/*.ts", "src/y/a.ts", false},
		{"SRC/A.ts", "src/a.ts", true},
		{"**", "docs/a.md", true},
		{".", "docs/a.md", true},
	} {
		if got := Overlap([]string{"other", c.a}, []string{c.b, "third"}); got != c.want {
			t.Errorf("%q and %q: %v", c.a, c.b, got)
		}
		if got := Overlap([]string{c.b}, []string{c.a}); got != c.want {
			t.Errorf("%q and %q: %v", c.b, c.a, got)
		}
	}
	if Overlap(nil, []string{"**"}) || Overlap([]string{"**"}, nil) {
		t.Error("an item that names no path overlaps")
	}
}

// TestReadyItemStartsAfterOneOnTheSameFiles, and beside it when that one has
// nothing to do now: no row may leave the lane with a ready item and no step.
func TestReadyItemStartsAfterOneOnTheSameFiles(t *testing.T) {
	const same = "it starts beside PERCEPTR-5, which touches the same files and does not move now: "
	for _, c := range []struct {
		name, state string
		f           func(first, other *Item)
		item, why   string
	}{
		{"in review", StateReview, func(_, o *Item) { o.Green = true }, "PERCEPTR-5", ""},
		{"in review, a writer's round", StateReview, func(_, o *Item) { o.Verdict = VerdictChanges }, "PERCEPTR-5", ""},
		{"in landing, a new head", StateLanding, func(_, o *Item) { o.Approved, o.Green = false, true }, "PERCEPTR-5", ""},
		{"other files", StateReview, func(_, o *Item) { o.Green, o.Touches = true, []string{"docs"} }, "PERCEPTR-4", ""},
		{"it names none", StateReview, func(_, o *Item) { o.Green, o.Touches = true, nil }, "PERCEPTR-4", ""},
		{"its ok ended", StateReview, func(_, o *Item) { o.Green, o.Ok = true, t0 }, "PERCEPTR-4", same + "no ok of his on PERCEPTR-5"},
		{"its step failed just now", StateLanding, func(_, o *Item) { o.Wait = "main is busy" }, "PERCEPTR-4", same + "main is busy"},
		{"somebody else's", StateReview, func(_, o *Item) { o.Mine = false }, "PERCEPTR-4", same + "the lane does not hold it"},
		{"blocked", "blocked", func(_, o *Item) {}, "PERCEPTR-4", ""},
		{"dropped", "dropped", func(_, o *Item) {}, "PERCEPTR-4", ""},
		{"both wait for a session of their own", StateReview, func(f, o *Item) { f.State, f.Mine = StateReview, true }, "PERCEPTR-4", ""},
		{"both ready", StateReady, func(_, o *Item) { o.Mine = false }, "PERCEPTR-4", ""},
	} {
		first, other := item(StateReady, ""), item(c.state, "")
		other.ID = "PERCEPTR-5"
		first.Touches, other.Touches = []string{"src/a.ts"}, []string{"src/**"}
		c.f(&first, &other)
		a := Next(base(first, other))
		if a.Kind != Start && a.Kind != Review || a.Item != c.item || a.Why != c.why {
			t.Errorf("%s: %s of %s, %q", c.name, a.Kind, a.Item, a.Why)
		}
	}
	// Two in review ahead of it, one of which cannot move: it waits for the other.
	first, stuck, moves := item(StateReady, ""), item(StateReview, ""), item(StateReview, "")
	stuck.ID, stuck.Ok, moves.ID = "PERCEPTR-5", time.Time{}, "PERCEPTR-6"
	for _, i := range []*Item{&first, &stuck, &moves} {
		i.Touches = []string{"a.ts"}
	}
	if a := Next(base(first, stuck, moves)); a.Item != "PERCEPTR-6" || strings.Contains(a.Why, "beside") {
		t.Errorf("%+v", a)
	}
}
