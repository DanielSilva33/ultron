package lane

import (
	"maps"
	"slices"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// ItemLive is the newest verdict on a send that carried an item.
type ItemLive struct {
	Item, Head string
	State      dlane.Exit
	At         time.Time
}

// foldCarried is what each item's send came to. An item is told of a verdict
// only when the commit that was looked at holds it: that of its own send, of a
// later one, or one that lane live found to hold such a send. An item whose
// send did not pass goes on with the next, and its verdict is the first good
// word about them. All verdicts count, not only the last: the next send may
// start seconds after a pass.
func foldCarried(es []Entry) map[string]ItemLive {
	type cargo struct {
		item   string
		n      int // the send that took it
		passed bool
	}
	var owed []Entry
	var carried []cargo
	held := map[string][]string{} // by head: the items noted late
	for _, e := range es {
		if e.Kind == EntryHeld {
			held[e.Head] = append(held[e.Head], e.Why)
		}
	}
	at := map[string]int{} // by commit: the newest send it holds, from 1
	all := map[string]ItemLive{}
	sent := 0
	for i, e := range es {
		switch {
		case e.Kind == EntryOwed:
			owed = append(owed, e)
		case e.Kind == EntrySent:
			sent = i
			carried = slices.DeleteFunc(carried, func(c cargo) bool { return c.passed || e.Tip == "" })
			took := 0
			for n, o := range owed {
				if o.Head == e.Head {
					took = n + 1 // what landed while it ran waits for the next
				}
			}
			for _, o := range owed[:took] {
				for _, id := range append([]string{o.Why}, held[o.Head]...) {
					if ident.IsItemID(id) && e.Tip != "" {
						carried = append(carried, cargo{item: id, n: i + 1})
					}
				}
			}
			owed = owed[took:]
			if e.Tip != "" {
				at[e.Tip] = i + 1
			}
		case e.Kind == EntryLive:
			if e.Tip != "" {
				at[e.Head] = max(at[e.Head], at[e.Tip])
			}
			l := foldLive(es[sent : i+1])
			if !l.Verdict() {
				continue
			}
			for k, c := range carried {
				if c.n <= at[l.Head] {
					carried[k].passed = l.State == dlane.LivePass
					all[c.item] = ItemLive{Item: c.item, Head: l.Head, State: l.State, At: e.At.UTC()}
				}
			}
		}
	}
	return all
}

// LiveItems is the newest verdict of each item that got one after since.
func LiveItems(dir string, since time.Time) ([]ItemLive, error) {
	es, err := journalOf(dir).Read()
	all := foldCarried(es)
	var out []ItemLive
	for _, id := range slices.Sorted(maps.Keys(all)) {
		if all[id].At.After(since) {
			out = append(out, all[id])
		}
	}
	return out, err
}
