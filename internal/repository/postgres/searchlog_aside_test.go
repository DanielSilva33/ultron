package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Opening what stands beside the results, an item or the block's note, says
// nothing of the ranking: the search is neither opened nor missed.
func TestOpeningWhatStandsBesideIsNoVerdict(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	who := domain.SearchCaller{Project: "demo-app", Caller: "agent", Session: "s1"}
	const note = "mem/now.md#status"
	search := func(hours int, query string, ids ...string) {
		t.Helper()
		e := domain.SearchEntry{SearchCaller: who, At: slT0.Add(time.Duration(hours) * time.Hour), Query: query, Key: query, K: 5, IDs: ids, Aside: []string{note, "DEMO-7"}}
		for range ids {
			e.Classes = append(e.Classes, domain.ResultDoc)
		}
		if err := (SearchLog{Pool: app}).AddSearch(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	get := func(hours int, class, id string) {
		t.Helper()
		if err := (SearchLog{Pool: app}).AddGet(ctx, domain.GetEntry{SearchCaller: who, At: slT0.Add(time.Duration(hours)*time.Hour + time.Minute), What: id, Class: class}); err != nil {
			t.Fatal(err)
		}
	}
	search(0, "the note", "a.md")
	get(0, domain.ResultDoc, note)
	search(1, "the item", "a.md")
	get(1, domain.ResultItem, "DEMO-7")
	search(2, "an item it did not show", "a.md")
	get(2, domain.ResultItem, "DEMO-99")
	search(3, "the item, then a result", "a.md")
	get(3, domain.ResultItem, "DEMO-7")
	get(3, domain.ResultDoc, "a.md")
	search(4, "the note is a result too", "a.md", note)
	get(4, domain.ResultDoc, note)
	search(5, "a doc it did not list", "a.md")
	get(5, domain.ResultDoc, "b.md")

	r := Reader{Pool: ro}
	q := domain.SearchLogQuery{Project: "demo-app", Since: slT0, Settled: slT0.Add(24 * time.Hour), Limit: 50}
	list, err := r.Searches(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range list {
		got = append(got, fmt.Sprintf("%s: %s %d", s.Query, s.State, len(s.Opened)))
	}
	want := "a doc it did not list: opened 1|the note is a result too: opened 1|the item, then a result: opened 2|an item it did not show: missed 0|the item: aside 1|the note: aside 1"
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("searches %q\n    want %q", s, want)
	}
	s, err := r.SearchSummary(ctx, q)
	if err != nil || s.Searches != 6 || s.Opened != 3 || s.Missed != 1 || s.Aside != 2 || s.MedianRank == nil || *s.MedianRank != 1.5 {
		t.Errorf("summary %+v (%v)", s, err)
	}
	groups, err := r.SearchGroups(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if missed := g.Query == "an item it did not show"; (g.Missed == 1) != missed {
			t.Errorf("%s: missed %d", g.Query, g.Missed)
		}
		if strings.HasPrefix(g.Query, "the item") && strings.Contains(strings.Join(g.Opened, " "), "DEMO") || g.Query == "the note" && len(g.Opened) > 0 {
			t.Errorf("%s: %v would be drafted as its answer", g.Query, g.Opened)
		}
	}
}
