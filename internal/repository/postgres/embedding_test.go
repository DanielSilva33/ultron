package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

var testSpace = domain.EmbedSpace{Model: "m-a", Dim: 4}

// embedAll gives every pending chunk the vector vec(chunk) returns.
func embedAll(t *testing.T, e Embeddings, space domain.EmbedSpace, vec func(domain.EmbedChunk) []float32) int {
	t.Helper()
	ctx := context.Background()
	pend, err := e.PendingEmbeddings(ctx, space.Key(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var vs []domain.ChunkVector
	for _, c := range pend {
		vs = append(vs, domain.ChunkVector{ChunkID: c.ID, V: vec(c)})
	}
	if err := e.StoreEmbeddings(ctx, space, vs); err != nil {
		t.Fatal(err)
	}
	return len(pend)
}

func anchors(hs []domain.LexicalHit) []string {
	out := make([]string, 0, len(hs))
	for _, h := range hs {
		out = append(out, h.Anchor())
	}
	return out
}

func TestVectorSearchRanksSectionsInScopeAndPrunes(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	d, e, r := Docs{Pool: app}, Embeddings{Pool: app}, Reader{Pool: ro}
	upsert(t, d, "docs/a.md", "project:demo-app", "# Alpha\n\nnear text\n\n## Beta\n\nfar text\n")
	upsert(t, d, "docs/b.md", "project:other", "# Gamma\n\nnearest text\n")
	upsert(t, d, "docs/c.md", "shared:team", "# Delta\n\nStatus: superseded\n\nold text\n")
	near := map[string][]float32{"Alpha": {1, 0.1, 0, 0}, "Alpha > Beta": {0, 0, 1, 0}, "Gamma": {1, 0, 0, 0}, "Delta": {1, 0.05, 0, 0}}
	vec := func(c domain.EmbedChunk) []float32 { return near[c.Heading] }
	if n := embedAll(t, e, testSpace, vec); n != 4 {
		t.Fatalf("pending = %d chunks, want 4", n)
	}
	if n := embedAll(t, e, testSpace, vec); n != 0 {
		t.Fatalf("pending after the store = %d, want 0", n)
	}
	q := domain.VectorQuery{Space: testSpace, Vec: []float32{1, 0, 0, 0}, Scopes: []string{"project:demo-app", "global"}, Shared: true, Limit: 10}
	hits, err := r.SearchVector(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	// Gamma is nearest but in another project; Delta is superseded.
	if got, want := anchors(hits), []string{"docs/a.md#alpha", "docs/a.md#beta"}; !slices.Equal(got, want) {
		t.Fatalf("hits %v, want %v", got, want)
	}
	if hits[0].Score < 0.99 || hits[1].Score > 0.01 || hits[0].ChunkID == 0 {
		t.Errorf("scores %v / %v: want cosine similarity, best first", hits[0].Score, hits[1].Score)
	}
	q.Superseded = true
	if hits, err = r.SearchVector(ctx, q); err != nil || !slices.Equal(anchors(hits), []string{"docs/c.md#delta", "docs/a.md#alpha", "docs/a.md#beta"}) {
		t.Fatalf("with superseded: %v, %v", anchors(hits), err)
	}
	// Quarantined is out of a default search the same way.
	if _, err := su.Exec(ctx, `UPDATE chunk SET status = 'quarantined' WHERE heading = 'Alpha'`); err != nil {
		t.Fatal(err)
	}
	q.Superseded = false
	if hits, err = r.SearchVector(ctx, q); err != nil || !slices.Equal(anchors(hits), []string{"docs/a.md#beta"}) {
		t.Fatalf("quarantined: %v, %v", anchors(hits), err)
	}

	// A changed doc gets new chunks: the old vectors go with the old rows.
	upsert(t, d, "docs/a.md", "project:demo-app", "# Alpha\n\nrewritten\n")
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk_embedding`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("vectors after the doc changed = %d (%v), want 2 (b and c)", n, err)
	}
	if pend, _ := e.PendingEmbeddings(ctx, testSpace.Key(), 0, 100); len(pend) != 1 || pend[0].Heading != "Alpha" || pend[0].Header == "" {
		t.Fatalf("pending after the doc changed = %+v, want the new Alpha piece with its header", pend)
	}

	if have, all, err := e.EmbeddedShare(ctx, testSpace.Key()); err != nil || have != 2 || all != 3 {
		t.Fatalf("share = %d of %d (%v), want 2 of 3", have, all, err)
	}

	// Another model's vectors sit beside these until pruned, as ultron_app.
	other := domain.EmbedSpace{Model: "m-b", Dim: 4}
	embedAll(t, e, other, func(domain.EmbedChunk) []float32 { return []float32{0, 1, 0, 0} })
	gone, err := e.PruneEmbeddings(ctx, []string{other.Key()})
	if err != nil || gone != 2 {
		t.Fatalf("prune removed %d (%v), want the 2 m-a vectors", gone, err)
	}
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk_embedding WHERE model <> 'm-b'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("m-a vectors left = %d (%v)", n, err)
	}
}

func TestEmbeddingWriteRefusesAnotherDimension(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	e := Embeddings{Pool: app}
	upsert(t, Docs{Pool: app}, "docs/a.md", "global", "# Alpha\n\ntext\n")
	pend, err := e.PendingEmbeddings(ctx, testSpace.Key(), 0, 10)
	if err != nil || len(pend) != 1 {
		t.Fatalf("pending %v, %v", pend, err)
	}
	err = e.StoreEmbeddings(ctx, testSpace, []domain.ChunkVector{{ChunkID: pend[0].ID, V: []float32{1, 0, 0}}})
	if !errors.Is(err, domain.ErrEmbedSpace) {
		t.Fatalf("a 3-wide vector in a 4-wide space: %v, want ErrEmbedSpace", err)
	}
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk_embedding`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stored %d vectors (%v), want 0", n, err)
	}
	// A chunk deleted since it was read is skipped, not an FK error.
	if err := e.StoreEmbeddings(ctx, testSpace, []domain.ChunkVector{{ChunkID: pend[0].ID + 999, V: []float32{1, 0, 0, 0}}}); err != nil {
		t.Fatalf("vector of a deleted chunk: %v", err)
	}
}

func TestVectorSearchRefusesAnotherSpace(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	e, r := Embeddings{Pool: app}, Reader{Pool: ro}
	upsert(t, Docs{Pool: app}, "docs/a.md", "global", "# Alpha\n\ntext\n\n## Beta\n\nmore\n")
	q := domain.VectorQuery{Space: testSpace, Vec: []float32{1, 0, 0, 0}, Scopes: []string{"global"}, Limit: 10}
	// No vector at all yet: the first pass has not run.
	if hits, err := r.SearchVector(ctx, q); !errors.Is(err, domain.ErrEmbedSpace) {
		t.Fatalf("empty store: %v hits, err %v, want ErrEmbedSpace", len(hits), err)
	}
	other := domain.EmbedSpace{Model: "m-b", Dim: 4}
	embedAll(t, e, other, func(domain.EmbedChunk) []float32 { return []float32{1, 0, 0, 0} })

	// Model: only m-b is stored, the query is m-a.
	if hits, err := r.SearchVector(ctx, q); !errors.Is(err, domain.ErrEmbedSpace) {
		t.Fatalf("model mismatch: %v hits, err %v, want ErrEmbedSpace", len(hits), err)
	}
	// The anchor: the same query in the stored space ranks both sections.
	q.Space = other
	if hits, err := r.SearchVector(ctx, q); err != nil || len(hits) != 2 {
		t.Fatalf("matching space: %d hits, %v, want 2", len(hits), err)
	}
	// Dimension of the query vector.
	q.Vec = []float32{1, 0, 0}
	if _, err := r.SearchVector(ctx, q); !errors.Is(err, domain.ErrEmbedSpace) {
		t.Fatalf("3-wide query in a 4-wide space: %v, want ErrEmbedSpace", err)
	}
	// Dimension of a stored row: one m-b vector written 3 wide behind the repository.
	q.Vec = []float32{1, 0, 0, 0}
	if _, err := su.Exec(ctx, `UPDATE chunk_embedding SET dim = 3, v = '[1,0,0]'
WHERE chunk_id = (SELECT min(chunk_id) FROM chunk_embedding)`); err != nil {
		t.Fatal(err)
	}
	if hits, err := r.SearchVector(ctx, q); !errors.Is(err, domain.ErrEmbedSpace) {
		t.Fatalf("stored dim mismatch: %v hits, err %v, want ErrEmbedSpace", len(hits), err)
	}
}

// A doc upsert deletes a chunk while its vector is being stored: the FK
// check waits on the upsert, then fails. The batch reports ErrChunkGone.
func TestStoreEmbeddingsReportsAChunkDeletedInFlight(t *testing.T) {
	su, app, _ := docsDB(t)
	ctx := context.Background()
	e := Embeddings{Pool: app}
	upsert(t, Docs{Pool: app}, "docs/a.md", "global", "# Alpha\n\ntext\n")
	pend, err := e.PendingEmbeddings(ctx, testSpace.Key(), 0, 10)
	if err != nil || len(pend) != 1 {
		t.Fatalf("pending %v, %v", pend, err)
	}
	vs := []domain.ChunkVector{{ChunkID: pend[0].ID, V: []float32{1, 0, 0, 0}}}
	tx, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int32
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM chunk WHERE id = $1`, pend[0].ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.StoreEmbeddings(ctx, testSpace, vs) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := su.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the store never waited on the deleting upsert")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, domain.ErrChunkGone) {
		t.Fatalf("store after the chunk was deleted: %v, want ErrChunkGone", err)
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM chunk_embedding`).Scan(&n); err != nil || n != 0 {
		t.Errorf("chunk_embedding rows %d, %v: want none", n, err)
	}
}

// Every doc leg returns the section's heading path with the hit: the
// fusion matches item ids on the heading text, which no slug keeps (case,
// the slash of DEMO-130/DEMO-131). A section of several pieces has one path.
func TestDocLegsCarryTheHeadingPath(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	d, e, r := Docs{Pool: app}, Embeddings{Pool: app}, Reader{Pool: ro}
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 40)
	upsert(t, d, "docs/a.md", "global", "intro quasar\n\n# Alpha\n\nquasar near\n\n## DEMO-130/DEMO-131: Limiter\n\nquasar far\n\n# Long\n"+
		"quasar "+filler+"\n\nquasar "+filler+"\n\nquasar "+filler+"\n")
	want := map[string]string{"docs/a.md": "", "docs/a.md#alpha": "Alpha", "docs/a.md#demo-130demo-131-limiter": "Alpha > DEMO-130/DEMO-131: Limiter",
		"docs/a.md#long": "Long"}
	check := func(leg string, hits []domain.LexicalHit, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", leg, err)
		}
		got := map[string]string{}
		for _, h := range hits {
			got[h.Anchor()] = h.Title
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: heading paths %q, want %q", leg, got, want)
		}
	}
	q := domain.LexicalQuery{Text: "quasar", Scopes: []string{"global"}, Limit: 20}
	hits, err := r.SearchLexical(ctx, q)
	check("lexical", hits, err)
	q.BM25 = true
	hits, err = r.SearchLexical(ctx, q)
	check("bm25", hits, err)
	if n := embedAll(t, e, testSpace, func(domain.EmbedChunk) []float32 { return []float32{1, 0, 0, 0} }); n != 6 {
		t.Fatalf("pending = %d chunks, want 6", n)
	}
	hits, err = r.SearchVector(ctx, domain.VectorQuery{Space: testSpace, Vec: []float32{1, 0, 0, 0}, Scopes: []string{"global"}, Limit: 20})
	check("vector", hits, err)
}

// A root off the allowlist, or listed with another scope since, takes no
// slot: its rows rank first here and the limit is what the readable root
// holds. No list at all (nil) filters nothing, an empty one everything.
func TestHiddenRootsTakeNoSlot(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	d, e, r := Docs{Pool: app}, Embeddings{Pool: app}, Reader{Pool: ro}
	for i := range 6 {
		upsert(t, d, fmt.Sprintf("gone/n%d.md", i), "global", "# Walrus walrus\n\nwalrus walrus walrus\n")
		upsert(t, d, fmt.Sprintf("moved/n%d.md", i), "global", "# Walrus walrus\n\nwalrus walrus walrus\n")
	}
	upsert(t, d, "docs/a.md", "global", "# Alpha\n\none walrus in a longer line of text\n")
	upsert(t, d, "docs/b.md", "global", "# Beta\n\nanother walrus in a longer line of text again\n")
	embedAll(t, e, testSpace, func(c domain.EmbedChunk) []float32 {
		if c.Title == "Walrus walrus" {
			return []float32{1, 0, 0, 0}
		}
		return []float32{0.5, 1, 0, 0}
	})
	for name, leg := range map[string]func(domain.DocRoots) ([]domain.LexicalHit, error){
		"lexical": func(m domain.DocRoots) ([]domain.LexicalHit, error) {
			return r.SearchLexical(ctx, domain.LexicalQuery{Text: "walrus", Scopes: []string{"global"}, Limit: 2, Roots: m})
		},
		"bm25": func(m domain.DocRoots) ([]domain.LexicalHit, error) {
			return r.SearchLexical(ctx, domain.LexicalQuery{Text: "walrus", Scopes: []string{"global"}, Limit: 2, Roots: m, BM25: true})
		},
		"vector": func(m domain.DocRoots) ([]domain.LexicalHit, error) {
			return r.SearchVector(ctx, domain.VectorQuery{Space: testSpace, Vec: []float32{1, 0, 0, 0}, Scopes: []string{"global"}, Limit: 2, Roots: m})
		},
	} {
		for what, c := range map[string]struct {
			roots domain.DocRoots
			n     int
			under string
		}{
			"no list":    {nil, 2, "gone/"},
			"empty list": {domain.DocRoots{}, 0, ""},
			"docs only":  {domain.DocRoots{"docs": {Scope: "global"}, "moved": {Scope: "project:demo-app"}}, 2, "docs/"},
		} {
			hits, err := leg(c.roots)
			if err != nil || len(hits) != c.n || slices.ContainsFunc(hits, func(h domain.LexicalHit) bool { return !strings.HasPrefix(h.Path, c.under) }) {
				t.Errorf("%s, %s: %v, %v, want %d under %q", name, what, anchors(hits), err, c.n, c.under)
			}
		}
	}
}
