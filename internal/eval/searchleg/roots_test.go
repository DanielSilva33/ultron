package searchleg

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

func fixtureIndex(t *testing.T) (*eval.Source, *Index) {
	t.Helper()
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	ix, err := NewIndex(context.Background(), c, &Embedder{Model: FakeModel, E: Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ix.Close)
	return src, ix
}

// The live search over the fixture set gives the order main gave before
// discovered roots existed: with no new root enabled, nothing moves.
// testdata/live-order.txt is this loop's output on main's code
// (ULTRON_WRITE_LIVE_ORDER=<file>); a change of ranking on purpose rewrites it.
func TestLiveOrderOnTheFixtureIsMains(t *testing.T) {
	src, ix := fixtureIndex(t)
	ctx := context.Background()
	leg, err := ix.Ranker(ctx, Config{Name: "live", Vector: true})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, q := range src.Set.Queries {
		hits, err := leg.Rank(ctx, q.Request(), 10)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s", q.ID)
		for _, h := range hits {
			fmt.Fprintf(&b, " %s", h.Anchor)
		}
		b.WriteByte('\n')
	}
	if f := os.Getenv("ULTRON_WRITE_LIVE_ORDER"); f != "" {
		if err := os.WriteFile(f, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/live-order.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, old := strings.Split(b.String(), "\n"), strings.Split(string(want), "\n")
	if len(got) != len(old) || len(got) < 20 {
		t.Fatalf("%d queries, main had %d", len(got), len(old))
	}
	for i := range got {
		if got[i] != old[i] {
			t.Errorf("order moved\n got %s\nmain %s", got[i], old[i])
		}
	}
}

// A root is indexed, disabled, then purged. Enabled, it moves the ranking.
// Disabled, it is in no leg and takes no slot, but its words still count in
// the lexical statistics. Purged, every leg is back to the rows, the order
// and the scores of before the root existed.
func TestPurgeRestoresTheRanking(t *testing.T) {
	src, ix := fixtureIndex(t)
	ctx := context.Background()
	em, err := ix.vector(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	old := ix.Docs().Allowed()
	with := ix.Docs().Allowed()
	with["vault"] = domain.DocRoot{Scope: "shared:demo"} // every fixture query reads it
	const depth = 20
	// Per query: the lexical leg, the vector leg and the fused order.
	rank := func(roots domain.DocRoots) (out [3][]string, vault int) {
		t.Helper()
		leg, err := ix.Ranker(ctx, Config{Name: "live", Vector: true})
		if err != nil {
			t.Fatal(err)
		}
		d := ix.Docs()
		d.Live = roots
		svc := leg.svc
		svc.Docs = d
		for _, q := range src.Set.Queries {
			sq := search.Query{Text: q.Query, Scopes: q.Scope, K: 10}
			legs, err := svc.Legs(ctx, sq, depth)
			if err != nil {
				t.Fatal(err)
			}
			fused, err := svc.Rank(ctx, sq)
			if err != nil {
				t.Fatal(err)
			}
			lex, err := d.Query(ctx, domain.LexicalQuery{Text: q.Query, Scopes: q.Scope, Limit: depth})
			if err != nil {
				t.Fatal(err)
			}
			scored := q.ID
			for _, h := range lex {
				scored += fmt.Sprintf(" %s=%.12g", h.Anchor(), h.Score)
			}
			out[0] = append(out[0], scored)
			for i, hits := range [][]domain.SearchHit{legs.Vector, fused} {
				line := q.ID
				for _, h := range hits {
					line += " " + h.ID
					if strings.HasPrefix(h.ID, "vault/") {
						vault++
					}
				}
				out[i+1] = append(out[i+1], line)
			}
		}
		return out, vault
	}
	before, _ := rank(old)

	d := ix.Docs()
	d.Live = with
	var words strings.Builder
	for _, q := range src.Set.Queries {
		words.WriteString(q.Query + "\n")
	}
	n := 0
	for _, q := range src.Set.Queries { // each more relevant to its query than any fixture doc
		for i := range 2 {
			if _, err := d.Upsert(ctx, api.DocRequest{Path: fmt.Sprintf("vault/%s-%d.md", strings.ToLower(q.ID), i),
				Body: "# " + q.Query + "\n\n" + q.Query + "\n\n## All\n\n" + words.String()}); err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	if n < 2*depth {
		t.Fatalf("%d new docs do not fill a leg of %d", n, depth)
	}
	if _, err := em.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if on, vault := rank(with); vault == 0 || slices.Equal(on[2], before[2]) {
		t.Fatal("the new root did not move the ranking: this test proves nothing")
	}

	off, vault := rank(old)
	if vault != 0 {
		t.Errorf("a disabled root holds %d places", vault)
	}
	if !slices.Equal(off[1], before[1]) {
		t.Error("the vector leg moved with the root disabled")
	}
	if slices.Equal(off[0], before[0]) {
		t.Error("the disabled root's words moved no lexical score: the purge below proves nothing")
	}

	d.Live = old
	res, err := d.Root(ctx, api.DocRootRequest{Root: "vault", Purge: true})
	if err != nil || res.Removed != n || len(res.Docs) != 0 {
		t.Fatalf("purge: removed %d of %d, %d left, %v", res.Removed, n, len(res.Docs), err)
	}
	after, _ := rank(old)
	for i, name := range []string{"lexical", "vector", "fused"} {
		for j := range before[i] {
			if after[i][j] != before[i][j] {
				t.Errorf("%s after the purge\n got %s\nwant %s", name, after[i][j], before[i][j])
			}
		}
	}
}
