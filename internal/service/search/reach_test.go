package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// ULTRON-47: a document stands in two legs and a memory in one, so sixty
// documents that share the words went before a memory with that very title.
func TestAMemoryThatAnswersIsSeen(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, reader := db.Pool(t, "ultron_app"), postgres.Reader{Pool: db.Pool(t, "ultron_ro")}
	d := docs.Service{Store: postgres.Docs{Pool: app}, Search: reader, Roots: map[string]string{"docs": "project:demo-app"}}
	for i := range 60 {
		body := fmt.Sprintf("# Restore drill %d\n\nThe nightly backup of demo-app goes to the spare disk before the window closes. Restore it by hand, step %d.\n", i, i)
		if _, err := d.Upsert(ctx, api.DocRequest{Path: fmt.Sprintf("docs/drill-%02d.md", i), Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	mem := &memory.Service{Store: postgres.Memory{Pool: app}, Dir: t.TempDir()}
	if err := mem.Open(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mem.Close)
	keep := func(scope, title, body string) string {
		t.Helper()
		res, err := mem.Remember(ctx, domain.ClassOperator, api.MemoryRequest{Kind: domain.KindDecision, Scope: scope, Title: title, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	const title = "Backup goes to the spare disk"
	want := keep("project:demo-app", title, "Never to the cloud: the owner pays for no storage.")
	keep("project:demo-billing", title, "Another project says so too.")
	keep("project:demo-app", "Invoices are monthly", "The demo-app ledger closes on the first, para que nada se perca.")

	// The docs service is its own second leg: each document stands in both.
	svc := search.Service{Docs: d, Store: reader, Memory: postgres.Memory{Pool: reader.Pool}, Vector: d}
	alone := svc
	alone.Tune.NoMemory = true
	// A line longer than a third of the budget takes no place.
	for budget, placed := range map[int]bool{90: false, 600: true} {
		res, err := svc.Search(ctx, api.SearchRequest{Text: title, Project: "demo-app", MaxTokens: budget})
		if err != nil || slices.ContainsFunc(res.Results, func(r api.SearchResult) bool { return r.Placed }) != placed {
			t.Errorf("budget %d: want placed %v, %v: %+v", budget, placed, err, res.Results)
		}
	}
	for name, tc := range map[string]struct {
		text string
		want string
	}{
		"exact title":                {title, want},
		"title in a longer text":     {"tell me again whether the backup goes to the spare disk or whether somebody moved it elsewhere since spring", want},
		"other words, two in common": {"which disk holds each backup copy", want},
		// A known limit: the memory leg has no vectors, so a question in
		// another language than the row shares no stem with it.
		"Portuguese for an English row": {"onde fica a cópia de segurança", ""},
		"nothing to do with a memory":   {"restore step by hand", ""},
		"one word in common":            {"restore the backup by hand", ""},
		"only the project's name":       {"demo-app restore window", ""},
		"only stop words":               {"restore para que", ""},
	} {
		for _, k := range []int{0, 20} {
			req := api.SearchRequest{Text: tc.text, Project: "demo-app", K: k, MaxTokens: min(k, 1) * api.SearchMaxTokens}
			res, err := svc.Search(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			base, err := alone.Search(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			var got, found, before []string
			for i, r := range res.Results {
				if !strings.HasPrefix(r.ID, "mem_") {
					found = append(found, r.ID)
					continue
				}
				got = append(got, r.ID)
				if i != 1 || r.Brief || !r.Placed || !strings.Contains(r.Line(), api.PlacedMark) {
					t.Errorf("%s, k %d: line %d is %q", name, k, i, r.Line())
				}
			}
			for _, r := range base.Results {
				before = append(before, r.ID)
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("%s, k %d: memories %q, want %q", name, k, got, tc.want)
			}
			if len(found) == 0 && tc.want != "" || !slices.Equal(found, before[:min(len(found), len(before))]) {
				t.Errorf("%s, k %d: the documents changed among themselves:\n%v\n%v", name, k, found, before)
			}
		}
	}
}
