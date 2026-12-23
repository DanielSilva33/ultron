package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func docsDB(t testing.TB) (su, app, ro *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	su = db.Pool(t, "")
	if _, err := Migrate(context.Background(), su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return su, db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
}

func upsert(t *testing.T, p Docs, path, scope, body string) domain.DocStatus {
	t.Helper()
	d, err := docs.Build(api.DocRequest{Path: path, Scope: scope, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	st, err := p.UpsertDoc(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func search(t *testing.T, r Reader, text string, scopes ...string) []string {
	t.Helper()
	hits, err := r.SearchLexical(context.Background(), domain.LexicalQuery{
		Text: text, Idents: ident.Tokens(text), Scopes: scopes, Limit: 20, Superseded: true})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range hits {
		out = append(out, h.Anchor())
	}
	return out
}

func stats(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT field || ':' || lexeme, ndoc FROM lexeme_stat`)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatal(err)
		}
		m[k] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return m
}

// The incremental lexeme_stat must equal a rebuild from scratch after every
// kind of upsert; the app role writes, the ro role reads and cannot write.
func TestDocUpsertKeepsLexemeStatExact(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	p := Docs{Pool: app}
	check := func(step string) {
		t.Helper()
		got := stats(t, ro)
		if err := (Docs{Pool: su}).RebuildLexemeStats(ctx); err != nil {
			t.Fatal(err)
		}
		if want := stats(t, ro); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: incremental lexeme_stat\n%v\nwant the rebuild\n%v", step, got, want)
		}
	}
	a := "# Sessions\nMove sessions to Postgres (DEMO-123).\n## Rollback\nKeep the MySQL table for a week.\n"
	if st := upsert(t, p, "app/decisions/DA-12.md", "project:demo-app", a); st != domain.DocCreated {
		t.Fatalf("first upsert %s", st)
	}
	upsert(t, p, "app/lessons/db.md", "project:demo-app", "# Postgres tests\nRun the real Postgres suite.\n")
	check("created")
	if st := upsert(t, p, "app/decisions/DA-12.md", "project:demo-app", a); st != domain.DocUnchanged {
		t.Fatalf("same body %s, want unchanged", st)
	}
	b := "# Sessions\nSessions stay in Redis now.\n"
	if st := upsert(t, p, "app/decisions/DA-12.md", "project:demo-app", b); st != domain.DocUpdated {
		t.Fatalf("new body %s", st)
	}
	check("updated")
	if s := stats(t, ro); s["en:mysql"] != 0 || s["en:redi"] != 1 || s["en:postgr"] != 1 {
		t.Fatalf("stats after the update: mysql %d redi %d postgr %d", s["en:mysql"], s["en:redi"], s["en:postgr"])
	}
	if st := upsert(t, p, "app/decisions/DA-12.md", "shared:demo", b); st != domain.DocUpdated {
		t.Fatalf("new scope %s, want updated", st)
	}
	check("rescoped")
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk c JOIN doc d ON d.id = c.doc_id WHERE d.path = 'app/decisions/DA-12.md'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("chunks of the rewritten doc: %d %v", n, err)
	}
	if _, err := ro.Exec(ctx, `DELETE FROM chunk`); err == nil {
		t.Fatal("ultron_ro deleted chunks")
	}
}

// Two equal headings past the slug cap insert under UNIQUE (doc_id, slug)
// and the chunk.slug CHECK.
func TestDocUpsertStoresLongEqualHeadings(t *testing.T) {
	_, app, _ := docsDB(t)
	h := "## " + strings.Repeat("é", 600) + "\n"
	if st := upsert(t, Docs{Pool: app}, "demo-app/long.md", "global", h+"a\n"+h+"b\n"); st != domain.DocCreated {
		t.Fatalf("status %v", st)
	}
	var n int
	if err := app.QueryRow(context.Background(), `SELECT count(DISTINCT slug) FROM chunk`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("distinct slugs %d %v", n, err)
	}
}

// A section over the token cap is stored as parts under one slug, each
// with its header; lexeme_stat stays exact, and the same body again
// rewrites no row (0019 replaced UNIQUE (doc_id, slug) with one on part).
func TestDocUpsertStoresPiecesUnderOneAnchor(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	p := Docs{Pool: app}
	var paras []string
	for i := range 40 {
		paras = append(paras, fmt.Sprintf("Paragraph %d about the session rollout and its rollback plan.", i))
	}
	body := "# Rollout\n" + strings.Join(paras, "\n\n") + "\n## Short\nOne line.\n"
	if st := upsert(t, p, "app/rollout.md", "global", body); st != domain.DocCreated {
		t.Fatalf("status %s", st)
	}
	rows, err := ro.Query(ctx, `SELECT coalesce(slug, ''), part, header, tokens FROM chunk ORDER BY ord`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		slug, header string
		part, tokens int
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.slug, &x.part, &x.header, &x.tokens)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 3 || got[len(got)-1].slug != "short" || got[len(got)-1].part != 0 {
		t.Fatalf("rows %+v", got)
	}
	for i, x := range got[:len(got)-1] {
		if x.slug != "rollout" || x.part != i || x.tokens > 380 {
			t.Fatalf("piece %d: %+v", i, x)
		}
		if want := fmt.Sprintf("app/rollout.md · Rollout · Rollout · part %d/%d", i+1, len(got)-1); x.header != want {
			t.Fatalf("header %q, want %q", x.header, want)
		}
	}
	got1 := stats(t, ro)
	if err := (Docs{Pool: su}).RebuildLexemeStats(ctx); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got1) != fmt.Sprint(stats(t, ro)) {
		t.Fatal("lexeme_stat after pieces differs from the rebuild")
	}
	before := rowVersions(t, ro)
	if st := upsert(t, p, "app/rollout.md", "global", body); st != domain.DocUnchanged {
		t.Fatalf("second upsert %s", st)
	}
	if after := rowVersions(t, ro); after != before {
		t.Fatalf("an unchanged doc rewrote rows:\n%s\n%s", before, after)
	}
	var uniq []string
	if err := ro.QueryRow(ctx, `SELECT array_agg(conname::text ORDER BY conname) FROM pg_constraint
WHERE conrelid = 'chunk'::regclass AND contype = 'u'`).Scan(&uniq); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(uniq, []string{"chunk_doc_id_ord_key"}) {
		t.Fatalf("unique constraints %v, want only (doc_id, ord)", uniq)
	}
	if _, err := su.Exec(ctx, `INSERT INTO chunk (doc_id, ord, slug, heading, body, tokens, tsv_en, tsv_ident, part)
SELECT doc_id, 99, slug, heading, body, tokens, tsv_en, tsv_ident, part FROM chunk WHERE slug IS NULL OR ord = 0 LIMIT 1`); err == nil {
		t.Fatal("a second (doc, slug, part) row was accepted")
	}
}

// rowVersions is every doc, chunk and lexeme_stat row's xmin: equal before
// and after means no row was inserted, updated or deleted.
func rowVersions(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT concat_ws(' | ',
	(SELECT string_agg(id || ':' || xmin, ',' ORDER BY id) FROM doc),
	(SELECT string_agg(id || ':' || xmin, ',' ORDER BY id) FROM chunk),
	(SELECT string_agg(field || lexeme || ':' || xmin, ',' ORDER BY field, lexeme) FROM lexeme_stat))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDocUpsertRecordsANewGitSHAOnly(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	req := api.DocRequest{Path: "app/a.md", Scope: "global", Body: "# A\nx\n"}
	for i, sha := range []string{"", strings.Repeat("a", 40)} {
		req.GitSHA = sha
		d, err := docs.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		st, err := Docs{Pool: app}.UpsertDoc(ctx, d)
		if err != nil || (i == 1 && st != domain.DocUnchanged) {
			t.Fatalf("upsert %d: %s %v", i, st, err)
		}
	}
	var sha *string
	if err := ro.QueryRow(ctx, `SELECT git_sha FROM doc`).Scan(&sha); err != nil || sha == nil || *sha != strings.Repeat("a", 40) {
		t.Fatalf("git_sha %v %v", sha, err)
	}
}

func TestLexicalMatchesIdentifiers(t *testing.T) {
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	upsert(t, p, "app/items.md", "global", "# Items\n## Ledger\nCF-123 shipped the export.\n## Next\nULT-22a adds the guard_bash check in hooks/guard_bash.sh.\n")
	upsert(t, p, "app/other.md", "global", "# Other\nCF-124 is a different item about exports.\n")
	// The english parser alone reads DEMO-123 as demo and -123; it must still
	// match through the identifier vector, and rank above DEMO-124.
	for q, want := range map[string]string{
		"DEMO-123":               "app/items.md#ledger",
		"what did ULT-22a do":    "app/items.md#next",
		"guard_bash":             "app/items.md#next",
		"hooks/guard_bash.sh":    "app/items.md#next",
		"where is app/other.md?": "app/other.md#other",
	} {
		got := search(t, r, q, "global")
		if len(got) == 0 || got[0] != want {
			t.Errorf("%q: top %v, want %s first", q, got, want)
		}
	}
}

func TestLexicalIsORAndDropsFrequentLexemes(t *testing.T) {
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	for i := range 9 {
		upsert(t, p, fmt.Sprintf("app/n%d.md", i), "global", fmt.Sprintf("# Note %d\nPostgres note number %d.\n", i, i))
	}
	upsert(t, p, "app/vacuum.md", "global", "# Vacuum\nPostgres vacuum settings.\n")
	// OR: a term no chunk has does not empty the result (an AND would).
	if got := search(t, r, "vacuum zeppelin"); got != nil {
		t.Fatalf("no scope given, got %v", got)
	}
	if got := search(t, r, "vacuum zeppelin", "global"); !slices.Equal(got, []string{"app/vacuum.md#vacuum"}) {
		t.Fatalf("OR query: %v", got)
	}
	// postgres is in every chunk: it drops, so only the vacuum chunk matches.
	if got := search(t, r, "postgres vacuum", "global"); !slices.Equal(got, []string{"app/vacuum.md#vacuum"}) {
		t.Fatalf("frequent postgres kept: %v", got)
	}
	// Every term frequent: nothing is dropped.
	if got := search(t, r, "postgres", "global"); len(got) != 10 {
		t.Fatalf("all-frequent query: %d hits, want 10", len(got))
	}
	// A term no chunk holds does not count as a survivor: postgres stays.
	if got := search(t, r, "postgres zeppelin", "global"); len(got) != 10 {
		t.Fatalf("frequent plus absent: %d hits, want 10", len(got))
	}
}

// ULT-19c: step 1 ranks sections. A long section's other pieces add
// SiblingWeight of their english score, so three matching pieces outrank one
// shorter, better piece that max alone would put first; each section is one
// hit carrying its best piece.
func TestLexicalRanksSectionsAndReturnsTheBestPiece(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 40)
	long := "# Long\n" + filler + "rollback once.\n\n" + filler + "rollback and rollback again.\n\n" + filler + "rollback last.\n"
	upsert(t, p, "app/long.md", "global", long)
	upsert(t, p, "app/short.md", "global", "# Short\n"+strings.Repeat("lorem ipsum dolor sit amet ", 25)+"rollback and rollback again.\n")
	var parts int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk WHERE slug = 'long'`).Scan(&parts); err != nil || parts != 3 {
		t.Fatalf("long section: %d pieces (%v), want 3", parts, err)
	}
	hits, err := r.SearchLexical(ctx, domain.LexicalQuery{Text: "rollback", Idents: ident.Tokens("rollback"), Scopes: []string{"global"}, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Anchor() != "app/long.md#long" || hits[1].Anchor() != "app/short.md#short" {
		t.Fatalf("hits %+v, want one per section, long first", hits)
	}
	type piece struct {
		part, tokens int
		en           float64
	}
	rows, err := ro.Query(ctx, `SELECT c.part, c.tokens, ts_rank_cd(c.tsv_en, 'rollback'::tsquery, 1)
FROM chunk c JOIN doc d ON d.id = c.doc_id WHERE d.path = $1 ORDER BY c.part`, "app/long.md")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (piece, error) {
		var x piece
		return x, row.Scan(&x.part, &x.tokens, &x.en)
	})
	if err != nil {
		t.Fatal(err)
	}
	best, sum := ps[0], 0.0
	for _, x := range ps {
		sum += x.en
		if x.en > best.en {
			best = x
		}
	}
	short := hits[1].Score
	if best.part != 1 || best.en >= short {
		t.Fatalf("fixture: best piece %+v, short section %.4f; want part 1 below the short one", best, short)
	}
	want := best.en + SiblingWeight*(sum-best.en)
	if h := hits[0]; h.Part != best.part || h.Tokens != best.tokens || math.Abs(h.Score-want) > 1e-6 {
		t.Fatalf("long hit %+v, want part %d, %d tokens, score %.6f", h, best.part, best.tokens, want)
	}
}

func TestLexicalHonoursScopeAndQuotesLexemes(t *testing.T) {
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	upsert(t, p, "a/x.md", "project:demo-app", "# Backups\nNightly backups.\n")
	upsert(t, p, "b/y.md", "project:demo-billing", "# Backups\nWeekly backups.\n")
	if got := search(t, r, "backups", "project:demo-app"); !slices.Equal(got, []string{"a/x.md#backups"}) {
		t.Fatalf("scope: %v", got)
	}
	for _, q := range []string{`it's a \ test & | ! <-> ( ) : * 'x'`, `o''brien\\'`, "", "   "} {
		if _, err := r.SearchLexical(context.Background(), domain.LexicalQuery{
			Text: q, Idents: []string{`a'b`, `c\d`}, Scopes: []string{"project:demo-app"}, Limit: 5}); err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
}

var (
	reBitmapIdx = regexp.MustCompile(`Bitmap Index Scan on (chunk_tsv_\w+)`)
	reIndexCond = regexp.MustCompile(`Index Cond: \((tsv_\w+) @@`)
)

// Each UNION arm must reach its own GIN index through an Index Cond. Seq
// scans are disabled because on a tiny table the planner prefers them; a
// shape the index cannot serve still plans a (disabled) seq scan.
// The BM25 query (ULT-19e) reads its candidates through the same arms.
func TestLexicalPlanUsesEachGINIndex(t *testing.T) {
	_, app, ro := docsDB(t)
	p := Docs{Pool: app}
	for i := range 30 {
		upsert(t, p, fmt.Sprintf("app/d%d.md", i), "global", fmt.Sprintf("# Doc %d\nCF-%d rollout of postgres sessions.\n", i, i))
	}
	for name, sql := range map[string]string{"step 1": lexicalSQL, "bm25": rescoreSQL} {
		t.Run(name, func(t *testing.T) { checkGINPlan(t, explainLexical(t, ro, sql, "postgres session rollout DEMO-7")) })
	}
}

func checkGINPlan(t *testing.T, plan string) {
	t.Helper()
	idx := reBitmapIdx.FindAllStringSubmatch(plan, -1)
	conds := reIndexCond.FindAllStringSubmatch(plan, -1)
	var gotIdx, gotCond []string
	for _, m := range idx {
		gotIdx = append(gotIdx, m[1])
	}
	for _, m := range conds {
		gotCond = append(gotCond, m[1])
	}
	slices.Sort(gotIdx)
	slices.Sort(gotCond)
	if !slices.Equal(gotIdx, []string{"chunk_tsv_en_idx", "chunk_tsv_ident_idx"}) ||
		!slices.Equal(gotCond, []string{"tsv_en", "tsv_ident"}) {
		t.Fatalf("want one bitmap scan with an Index Cond per GIN index; indexes %v conds %v\n%s", gotIdx, gotCond, plan)
	}
	if strings.Contains(plan, "Seq Scan on chunk") {
		t.Fatalf("seq scan on chunk:\n%s", plan)
	}
}

func explainLexical(t *testing.T, pool *pgxpool.Pool, sql, text string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN `+sql, text, ident.Tokens(text), []string{"global"}, 20, FrequentShare, IdentWeight, SiblingWeight, true, false,
			[]string{"docs global", "mem global"})
		if err != nil {
			return err
		}
		lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func TestChunkEmbeddingChecksDimAndCascades(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	upsert(t, Docs{Pool: app}, "app/e.md", "global", "# E\nx\n")
	var id int64
	if err := ro.QueryRow(ctx, `SELECT id FROM chunk`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO chunk_embedding (chunk_id, model, dim, v) VALUES ($1, 'm', $2, $3::halfvec)`
	if _, err := app.Exec(ctx, ins, id, 3, "[0.1,0.2,0.3]"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, ins, id, 4, "[0.1,0.2,0.3]"); err == nil {
		t.Fatal("a 3-d vector stored with dim 4")
	}
	upsert(t, Docs{Pool: app}, "app/e.md", "global", "# E\ny\n")
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM chunk_embedding`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("embeddings of a replaced chunk: %d %v", n, err)
	}
}

// A removed doc leaves search and the root's list, its lexeme counts go with
// it, and the same file coming back is indexed again. All as ultron_app,
// which may not DELETE a doc row. A root name is a prefix, never a pattern.
func TestRemoveDocsEmptiesADocAndFollowsItsReturn(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	upsert(t, p, "a_b/keep.md", "global", "# Keep\n\nheron stays\n")
	upsert(t, p, "axb/other.md", "global", "# Other\n\nwalrus elsewhere\n")
	before := stats(t, su)
	// The lengths BM25 averages over, and what the tombstone still says.
	totals := func() (n string) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT concat_ws(' ', sum(chunks), sum(len_a), sum(len_b), sum(len_d), string_agg(title || summary, '|' ORDER BY path)
			FILTER (WHERE title || summary <> '')) FROM doc`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	lengths := totals()
	body := "---\ndescription: a quokka note\n---\n# Gone\n\nquokka leaves\n"
	upsert(t, p, "a_b/gone.md", "global", body)
	if totals() == lengths {
		t.Fatal("the new doc moved no total")
	}
	if n, err := p.RemoveDocs(ctx, "axb", []string{"a_b/gone.md"}); err != nil || n != 0 {
		t.Fatalf("a path of another root: removed %d, %v", n, err)
	}
	if n, err := p.RemoveDocs(ctx, "a_b", []string{"a_b/gone.md", "a_b/never.md"}); err != nil || n != 1 {
		t.Fatalf("removed %d, %v", n, err)
	}
	if got := search(t, r, "quokka", "global"); len(got) != 0 {
		t.Errorf("a removed doc still answers: %v", got)
	}
	if got := stats(t, su); !maps.Equal(got, before) {
		t.Errorf("lexeme_stat after the removal differs from before the doc existed")
	}
	if got := totals(); got != lengths {
		t.Errorf("chunks, field lengths and titles after the removal: %q, before the doc existed %q", got, lengths)
	}
	refs, err := p.ListDocs(ctx, "a_b")
	if err != nil || len(refs) != 1 || refs[0].Path != "a_b/keep.md" || refs[0].Scope != "global" {
		t.Fatalf("list: %v %v", refs, err)
	}
	if want := domain.DocHash("# Keep\n\nheron stays\n", false); refs[0].Hash != hex.EncodeToString(want[:]) {
		t.Errorf("listed hash %s is not the edge's DocHash", refs[0].Hash)
	}
	if n, err := p.RemoveDocs(ctx, "a_b", []string{"a_b/gone.md"}); err != nil || n != 0 {
		t.Errorf("second removal: %d, %v", n, err)
	}
	if st := upsert(t, p, "a_b/gone.md", "global", body); st != domain.DocUpdated {
		t.Errorf("the same file back: %s, want updated", st)
	}
	if got := search(t, r, "quokka", "global"); len(got) != 1 {
		t.Errorf("a returned doc does not answer: %v", got)
	}
}

// Behind a reader (a pg_dump), 0026 gives up instead of queueing every
// search behind its lock, and leaves nothing half done.
func TestQuarantinedMigrationGivesUpOnALock(t *testing.T) {
	su, _, _ := docsDB(t)
	ctx := context.Background()
	b, err := migrations.FS.ReadFile("0026_chunk_quarantined.sql")
	if err != nil {
		t.Fatal(err)
	}
	const wait = "SET LOCAL lock_timeout = '5s';"
	sql := string(b)
	if strings.Count(sql, wait) != 1 || strings.Index(sql, wait) > strings.Index(sql, "\nALTER") {
		t.Fatalf("0026 does not bound its lock wait before the first ALTER:\n%s", sql)
	}
	apply := func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, su, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, strings.Replace(sql, "'5s'", "'200ms'", 1)) // the test need not wait 5 s
			return err
		})
	}
	reader, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `SELECT count(*) FROM chunk`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var pg *pgconn.PgError
	if err := apply(bounded); !errors.As(err, &pg) || pg.Code != "55P03" { // lock_not_available
		t.Fatalf("behind a reader: %v, want lock_not_available", err)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := apply(ctx); err != nil {
		t.Fatalf("with no reader: %v", err)
	}
}
