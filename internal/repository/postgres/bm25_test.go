package postgres

import (
	"context"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// Each piece's lengths are the positions of each field's own vector, and a
// doc's are its chunks' sums, after a create and after a rewrite.
func TestChunkLengthsAndDocTotals(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p := Docs{Pool: app}
	check := func(step string) {
		t.Helper()
		var bad int
		err := ro.QueryRow(ctx, `WITH l AS (
	SELECT c.doc_id, c.len_a, c.len_b, c.len_d,
		(SELECT count(*) FROM unnest(to_tsvector('english', d.title || E'\n' || d.summary)) u, unnest(u.positions)) AS a,
		(SELECT count(*) FROM unnest(to_tsvector('english', c.heading)) u, unnest(u.positions)) AS b,
		(SELECT count(*) FROM unnest(to_tsvector('english', c.body)) u, unnest(u.positions)) AS d
	FROM chunk c JOIN doc d ON d.id = c.doc_id
)
SELECT (SELECT count(*) FROM l WHERE (len_a, len_b, len_d) <> (a, b, d) OR len_d = 0)
	+ (SELECT count(*) FROM doc d WHERE (d.len_a, d.len_b, d.len_d) IS DISTINCT FROM
		(SELECT (sum(len_a), sum(len_b), sum(len_d)) FROM chunk WHERE doc_id = d.id))`).Scan(&bad)
		if err != nil || bad != 0 {
			t.Fatalf("%s: %d rows with lengths off their vectors (%v)", step, bad, err)
		}
	}
	upsert(t, p, "app/a.md", "global", "---\nname: Vacuum notes\ndescription: How autovacuum is tuned here.\n---\n"+
		"Intro text.\n# Vacuum tuning\nPostgres vacuum settings for large tables.\n## Freeze\nFreeze age.\n")
	upsert(t, p, "app/b.md", "global", "# Backups\nNightly backups.\n")
	check("created")
	var a, d int64
	if err := ro.QueryRow(ctx, `SELECT len_a, len_d FROM doc WHERE path = 'app/a.md'`).Scan(&a, &d); err != nil || a != 3*4 || d == 0 {
		t.Fatalf("app/a.md totals: len_a %d (want 3 chunks x 4 title and summary stems) len_d %d (%v)", a, d, err)
	}
	upsert(t, p, "app/a.md", "global", "# Vacuum\nShorter.\n")
	check("rewritten")
}

// IDF: a rare term outranks three hits of a common one, which step 1, with
// no IDF, puts first. The BM25 score is the formula over what the index
// holds: chunk count, document frequency, field lengths and their averages.
func TestLexicalBM25WeighsRareTermsAndScoresFromTheIndex(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	for i := range 40 {
		upsert(t, p, fmt.Sprintf("app/f%d.md", i), "global", fmt.Sprintf("# Filler %d\nZeta filler text number %d.\n", i, i))
	}
	for i := range 5 {
		upsert(t, p, fmt.Sprintf("app/a%d.md", i), "global", fmt.Sprintf("# Memo %d\nAlpha memo.\n", i))
	}
	upsert(t, p, "app/x.md", "global", "# Report\nAlpha alpha alpha report.\n")
	upsert(t, p, "app/y.md", "global", "# Guide\nBeta report.\n")
	upsert(t, p, "app/g.md", "global", "# Gamma guide\nGamma notes.\n")
	rank := func(text string, bm25 bool) []domain.LexicalHit {
		t.Helper()
		hits, err := r.SearchLexical(ctx, domain.LexicalQuery{Text: text, Idents: ident.Tokens(text),
			Scopes: []string{"global"}, Limit: 3, BM25: bm25})
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	anchors := func(hs []domain.LexicalHit) (out []string) {
		for _, h := range hs {
			out = append(out, h.Anchor())
		}
		return out
	}
	if got := anchors(rank("alpha beta", false)); !slices.Equal(got[:2], []string{"app/x.md#report", "app/y.md#guide"}) {
		t.Fatalf("fixture: step 1 ranks %v, want x then y", got)
	}
	if got := anchors(rank("alpha beta", true)); !slices.Equal(got[:2], []string{"app/y.md#guide", "app/x.md#report"}) {
		t.Fatalf("bm25 ranks %v, want y (rare beta) before x", got)
	}

	// g holds gamma once in its title (A), heading (B) and twice in its body
	// (D: the heading line, then the text).
	hits := rank("gamma", true)
	var n, df float64
	var avg, length [3]float64
	if err := ro.QueryRow(ctx, `SELECT count(*), avg(len_a), avg(len_b), avg(len_d),
	count(*) FILTER (WHERE tsv_en @@ 'gamma'::tsquery) FROM chunk`).Scan(&n, &avg[0], &avg[1], &avg[2], &df); err != nil {
		t.Fatal(err)
	}
	if err := ro.QueryRow(ctx, `SELECT len_a, len_b, len_d FROM chunk WHERE id = $1`, hits[0].ChunkID).
		Scan(&length[0], &length[1], &length[2]); err != nil {
		t.Fatal(err)
	}
	x := 0.0
	for f, tf := range []float64{1, 1, 2} {
		x += FieldWeights[f] * tf / (1 - BM25B + BM25B*length[f]/avg[f])
	}
	want := math.Log(1+(n-df+0.5)/(df+0.5)) * x * (BM25K1 + 1) / (BM25K1 + x)
	if df != 1 || len(hits) != 1 || math.Abs(hits[0].Score-want) > 1e-9 {
		t.Fatalf("g score %.9f, want %.9f (df %v)", hits[0].Score, want, df)
	}
}

// A title hit outranks a body hit of the same term at equal lengths: the
// title field weighs more. Every piece has a 1-lexeme title and a 3-lexeme
// body, so equal weights tie, and a.md sorts first: a tie fails too.
func TestLexicalBM25TitleBeatsBody(t *testing.T) {
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	for i := range 6 {
		upsert(t, p, fmt.Sprintf("app/n%d.md", i), "global", "# Memo\nZeta filler.\n")
	}
	upsert(t, p, "app/a.md", "global", "---\nname: Notes\n---\n# Notes\nKappa words here.\n")
	upsert(t, p, "app/t.md", "global", "---\nname: Kappa\n---\n# Notes\nFiller words here.\n")
	hits, err := r.SearchLexical(context.Background(), domain.LexicalQuery{Text: "kappa", Scopes: []string{"global"}, Limit: 5, BM25: true})
	if err != nil || len(hits) != 2 || hits[0].Path != "app/t.md" || hits[0].Score <= hits[1].Score {
		t.Fatalf("hits %+v %v, want app/t.md (title) strictly first", hits, err)
	}
}

// An identifier match scores its IDF (IdentBM25Weight 1). The two pieces
// have the same lengths and share demo in both vectors, so one.md leads by the
// english -123 plus the identifiers demo-123 and 123, each in one chunk. Both
// pieces are average length, where one body hit scores its IDF whatever k1
// and b: the lead is 3 IDFs, and 1 + 2w for any other identifier weight w.
func TestLexicalBM25IdentifierIDF(t *testing.T) {
	ctx := context.Background()
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	for i := range 12 {
		upsert(t, p, fmt.Sprintf("app/n%d.md", i), "global", fmt.Sprintf("# Note %d\nZeta filler %d.\n", i, i))
	}
	upsert(t, p, "app/one.md", "global", "# Rollout\nShip DEMO-123 first.\n")
	upsert(t, p, "app/two.md", "global", "# Rollout\nShip DEMO-9 first.\n")
	hits, err := r.SearchLexical(context.Background(), domain.LexicalQuery{Text: "DEMO-123", Idents: ident.Tokens("DEMO-123"),
		Scopes: []string{"global"}, Limit: 5, BM25: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Path != "app/one.md" {
		t.Fatalf("hits %+v, want app/one.md first", hits)
	}
	var n, df, lenD, avgD float64
	if err := ro.QueryRow(ctx, `SELECT count(*), avg(len_d), count(*) FILTER (WHERE '-123' = ANY(tsvector_to_array(tsv_en))),
	(SELECT len_d FROM chunk WHERE id = $1) FROM chunk`, hits[0].ChunkID).Scan(&n, &avgD, &df, &lenD); err != nil {
		t.Fatal(err)
	}
	want := 3 * math.Log(1+(n-1+0.5)/(1+0.5))
	if lead := hits[0].Score - hits[1].Score; n != 14 || df != 1 || lenD != avgD || math.Abs(lead-want) > 1e-9 {
		t.Fatalf("lead %.9f, want %.9f (n %v, df %v, len_d %v avg %v)", lead, want, n, df, lenD, avgD)
	}
}

// Accept (ULT-19f): a frontmatter-only note is found by its name and by its
// description, at the bare anchor, with an empty snippet body.
func TestDocFrontmatterOnlyIsSearchable(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	upsert(t, p, "memory/quota.md", "global", "---\nname: Quarterly quota\ndescription: Overage billed monthly.\ntype: project\n---\n")
	for _, q := range []string{"quarterly", "overage"} {
		hits, err := r.SearchLexical(ctx, domain.LexicalQuery{Text: q, Scopes: []string{"global"}, Limit: 5})
		if err != nil || len(hits) != 1 || hits[0].Anchor() != "memory/quota.md" {
			t.Fatalf("%s: %+v %v", q, hits, err)
		}
		snip, err := r.DocSnippets(ctx, []int64{hits[0].ChunkID}, 200)
		if s := snip[hits[0].ChunkID]; err != nil || s.Title != "Quarterly quota" || s.Body != "" {
			t.Fatalf("%s: snippet %+v %v", q, s, err)
		}
	}
}

// Accept (ULT-19e B): a memory note is titled by its name, its description
// is stored and searched at title weight, and its snippet is body text.
func TestDocFrontmatterTitleSummaryAndSnippet(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	upsert(t, p, "memory/repo_layout.md", "global", "---\nname: Repo layout\ndescription: Four repos; qa is local-only.\n"+
		"type: project\noriginSessionId: 0b6f2a2e-1c1d-4a57-9e43-7a0d1c2f9b11\n---\n\nEverything lives on main.\n")
	var summary string
	var weights string
	if err := ro.QueryRow(ctx, `SELECT d.summary, coalesce((SELECT string_agg(DISTINCT w, '') FROM unnest(c.tsv_en) u, unnest(u.weights) w
	WHERE u.lexeme = 'local-on'), '') FROM doc d JOIN chunk c ON c.doc_id = d.id WHERE d.path = 'memory/repo_layout.md'`).
		Scan(&summary, &weights); err != nil {
		t.Fatal(err)
	}
	if summary != "Four repos; qa is local-only." || weights != "A" {
		t.Fatalf("summary %q, local-only at weights %q, want A", summary, weights)
	}
	hits, err := r.SearchLexical(ctx, domain.LexicalQuery{Text: "local-only", Scopes: []string{"global"}, Limit: 5})
	if err != nil || len(hits) != 1 {
		t.Fatalf("summary term: %+v %v", hits, err)
	}
	snip, err := r.DocSnippets(ctx, []int64{hits[0].ChunkID}, 200)
	if err != nil {
		t.Fatal(err)
	}
	if s := snip[hits[0].ChunkID]; s.Title != "Repo layout" || s.Body != "Everything lives on main." {
		t.Fatalf("snippet %+v", s)
	}
}
