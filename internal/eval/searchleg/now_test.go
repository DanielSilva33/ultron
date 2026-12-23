package searchleg

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

func TestNowBlocksSaysWhichQuestionsTheBlockAnswers(t *testing.T) {
	pgtest.New(t) // skips without the test database
	day := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	files := []eval.Document{
		{Path: "mem/now.md", Scope: "project:demo-app", Written: day,
			Text: "# CURRENT STATE\nThe export runs on the new worker.\n\n## Waits\nThe mail provider has to be chosen first.\n\n## Older\n" +
				strings.Repeat("Notes about the past weeks. ", 40) + "\n\n## Deep\nThe walrus key rotates in March.\n"},
		{Path: "mem/before.md", Scope: "project:demo-app", Written: day.AddDate(0, 0, -9), Text: "# HANDOFF\nThe export waits for a worker.\n"},
		{Path: "work/plan.md", Scope: "project:demo-billing", Written: day, Text: "# STATUS\nThe invoices are late.\n"},
	}
	q := func(id, scope, expect, subset string) eval.Query {
		return eval.Query{ID: id, Query: "where does it stand", Scope: []string{"global", scope}, Expect: []string{expect}, Subset: subset}
	}
	set := &eval.Set{Queries: []eval.Query{
		q("first", "project:demo-app", "mem/now.md#current-state", eval.SubsetNow),
		q("second", "project:demo-app", "mem/now.md#waits", eval.SubsetNow),
		q("file", "project:demo-app", "mem/now.md", eval.SubsetNow),
		q("deep", "project:demo-app", "mem/now.md#deep", eval.SubsetNow),
		q("older", "project:demo-app", "mem/before.md#handoff", eval.SubsetNow),
		q("no-note", "project:demo-billing", "work/plan.md#status", eval.SubsetNow),
		q("other", "project:demo-app", "mem/now.md#current-state", "pt"),
	}}
	c, err := eval.NewCorpus(files)
	if err != nil {
		t.Fatal(err)
	}
	ix, err := NewIndex(t.Context(), c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ix.Classes = map[string]string{"mem": domain.RootMemory, "work": domain.RootSessions}
	got, err := ix.NowBlocks(t.Context(), set, files)
	want := map[string]bool{"first": true, "second": false, "file": true, "deep": false, "older": false, "no-note": false}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
}

func TestMissReportNowHits(t *testing.T) {
	set := &eval.Set{Queries: []eval.Query{{ID: "a", Subset: eval.SubsetNow, Expect: []string{"x"}}, {ID: "b", Subset: eval.SubsetNow, Expect: []string{"x"}},
		{ID: "c", Subset: eval.SubsetNow}, {ID: "d", Subset: "pt", Expect: []string{"x"}}}}
	got := (&MissReport{Rows: []Miss{{ID: "b"}, {ID: "d"}}}).NowHits(set)
	if !maps.Equal(got, map[string]bool{"a": true, "b": false}) {
		t.Errorf("got %v", got)
	}
}

func TestAShortSectionIsNotShownByChance(t *testing.T) {
	c, err := eval.NewCorpus([]eval.Document{{Path: "mem/x.md", Scope: "project:demo-app", Text: "# A\n\nup\n\n# Long\n\nThe export runs on the new worker.\n"}})
	if err != nil {
		t.Fatal(err)
	}
	note := &api.NowNote{ID: "mem/now.md", Text: "A up and down. Long The export runs on the new worker."}
	if shows(note, "mem/x.md#a", c) || !shows(note, "mem/x.md#long", c) {
		t.Errorf("short %v, long %v", shows(note, "mem/x.md#a", c), shows(note, "mem/x.md#long", c))
	}
}
