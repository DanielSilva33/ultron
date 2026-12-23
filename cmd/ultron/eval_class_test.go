package main

import (
	"context"
	"io"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/searchleg"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// The class of a set's root reaches the fusion of a config that weighs it:
// two equal sections, and only the class prior puts the memory one first.
func TestEvalRootClassReachesTheRanking(t *testing.T) {
	pgtest.New(t) // skips without the test database
	t.Setenv(searchleg.EnvURL, "")
	t.Setenv(searchleg.EnvModel, "")
	ctx := context.Background()
	body := "# Rotation\n\nRotate the walrus key.\n"
	c, err := eval.NewCorpus([]eval.Document{
		{Path: "a/n.md", Scope: "project:demo-app", Text: body}, {Path: "b/n.md", Scope: "project:demo-app", Text: body}})
	if err != nil {
		t.Fatal(err)
	}
	set := &eval.Set{Corpus: []eval.Root{{Name: "a", Class: domain.RootSessions}, {Name: "b", Class: domain.RootMemory}}}
	e := &legEnv{ctx: ctx, src: &eval.Source{Set: set}, c: c, home: t.TempDir(), out: io.Discard}
	ix, err := e.index()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for strength, want := range map[float64]string{0: "a/n.md#rotation", 1: "b/n.md#rotation"} {
		leg, err := ix.Ranker(ctx, searchleg.Config{Name: "x", Tune: search.Tuning{Fuse: domain.FuseConfig{RootStrength: strength}}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := leg.Rank(ctx, eval.Request{Text: "walrus rotation key", Scope: []string{"project:demo-app"}}, 5)
		if err != nil || len(got) != 2 || got[0].Anchor != want {
			t.Errorf("strength %g: %v, %v, want %s first", strength, got, err, want)
		}
	}
}
