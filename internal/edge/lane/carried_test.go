package lane

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

func TestLiveItems(t *testing.T) {
	owed := func(id, head string) Entry { return Entry{Kind: EntryOwed, Head: head, Why: id} }
	also := func(id, head string) Entry { return Entry{Kind: EntryHeld, Head: head, Why: id} }
	again := func(head, holds string) Entry { // lane live's note
		return Entry{Kind: EntryLive, Head: head, Tip: holds, Exit: dlane.LiveArriving, Live: &dlane.Live{}}
	}
	sent := func(head string) Entry { return Entry{Kind: EntrySent, Head: head, Tip: head} }
	unseen := Entry{Kind: EntrySent, Head: "x"}
	says := func(head string, x dlane.Exit) Entry {
		return Entry{Kind: EntryLive, Head: head, Exit: x, Live: &dlane.Live{Answered: 1, First: time.Unix(1, 0)}}
	}
	pass, fail := dlane.LivePass, dlane.LiveFail
	for _, c := range []struct {
		name string
		es   []Entry
		want string
	}{
		{"nothing was sent", []Entry{owed("DEMO-1", "z")}, ""},
		{"no verdict yet", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", dlane.LiveRed)}, ""},
		{"all since the last", []Entry{owed("DEMO-1", "a"), owed("DEMO-2", "a"), sent("a"), says("a", pass)}, "DEMO-1 pass a, DEMO-2 pass a"},
		{"what lands after it is not in it", []Entry{owed("DEMO-1", "a"), sent("a"), owed("DEMO-2", "b"), says("a", pass)}, "DEMO-1 pass a"},
		{"a pass, and the next is sent at once", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", pass), owed("DEMO-2", "b"), sent("b")}, "DEMO-1 pass a"},
		{"a pass ends it", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", pass), owed("DEMO-2", "b"), sent("b"), says("b", fail)}, "DEMO-1 pass a, DEMO-2 fail b"},
		{"red, then the fix", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), owed("DEMO-2", "b"), sent("b"), says("b", pass)}, "DEMO-1 pass b, DEMO-2 pass b"},
		{"red, then he looks again and it passes", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), says("a", dlane.LiveArriving), says("a", pass)}, "DEMO-1 pass a"},
		{"overtaken", []Entry{owed("DEMO-1", "a"), sent("a"), owed("DEMO-2", "b"), sent("b"), says("a", dlane.LiveOvertaken), says("b", pass)}, "DEMO-1 pass b, DEMO-2 pass b"},
		{"a word about another commit", []Entry{owed("DEMO-1", "a"), sent("a"), says("b", pass)}, ""},
		{"no live block then", []Entry{owed("DEMO-1", "x"), unseen}, ""},
		{"nor for what is sent after", []Entry{owed("DEMO-1", "x"), unseen, owed("DEMO-2", "a"), sent("a"), says("a", pass)}, "DEMO-2 pass a"},
		{"two in one send", []Entry{owed("DEMO-1", "a"), owed("DEMO-2", "b"), sent("b"), says("b", pass)}, "DEMO-1 pass b, DEMO-2 pass b"},
		{"one lands while it runs", []Entry{owed("DEMO-1", "a"), owed("DEMO-2", "b"), sent("a"), says("a", pass)}, "DEMO-1 pass a"},
		{"and goes with the next", []Entry{owed("DEMO-1", "a"), owed("DEMO-2", "b"), sent("a"), says("a", pass), sent("b"), says("b", fail)}, "DEMO-1 pass a, DEMO-2 fail b"},
		{"the address was put back", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), owed("DEMO-2", "b"), sent("b"), says("b", fail), again("a", "a"), says("a", pass)}, "DEMO-1 pass a, DEMO-2 fail b"},
		{"put back, and then the fix", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), owed("DEMO-2", "b"), sent("b"), says("b", fail), again("a", "a"), says("a", pass),
			owed("DEMO-3", "c"), sent("c"), says("c", pass)}, "DEMO-1 pass a, DEMO-2 pass c, DEMO-3 pass c"},
		{"his own push, which holds it", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), again("d", "a"), says("d", pass)}, "DEMO-1 pass d"},
		{"his own, which holds only the first", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), owed("DEMO-2", "b"), sent("b"), says("b", fail), again("d", "a"), says("d", pass)}, "DEMO-1 pass d, DEMO-2 fail b"},
		{"his own, which holds nobody knows what", []Entry{owed("DEMO-1", "a"), sent("a"), says("a", fail), again("d", ""), says("d", pass)}, "DEMO-1 fail a"},
		{"noted late, its commit is owed", []Entry{owed("DEMO-2", "b"), also("DEMO-1", "b"), sent("b"), says("b", pass)}, "DEMO-1 pass b, DEMO-2 pass b"},
		{"noted late, its commit is sent", []Entry{owed("DEMO-2", "b"), sent("b"), also("DEMO-1", "b"), says("b", fail)}, "DEMO-1 fail b, DEMO-2 fail b"},
		{"noted late, the verdict is there", []Entry{owed("DEMO-2", "b"), sent("b"), says("b", pass), also("DEMO-1", "b")}, "DEMO-1 pass b, DEMO-2 pass b"},
		{"no item's", []Entry{owed("by hand", "a"), sent("a"), says("a", pass)}, ""},
	} {
		dir := t.TempDir()
		for i, e := range c.es {
			e.At = time.Unix(int64(1000+i), 0)
			if err := (Journal{Path: filepath.Join(dir, "journal.jsonl")}).Append(e); err != nil {
				t.Fatal(err)
			}
		}
		read := func(since int64) string {
			its, err := LiveItems(dir, time.Unix(since, 0))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range its {
				got = append(got, fmt.Sprintf("%s %s %s", l.Item, l.State, l.Head))
			}
			return strings.Join(got, ", ")
		}
		if got := read(0); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if got := read(2000); got != "" {
			t.Errorf("%s: %q is older than what was asked for", c.name, got)
		}
	}
}
