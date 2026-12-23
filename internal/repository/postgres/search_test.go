package postgres

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

func memID(n int) string { return fmt.Sprintf("mem_01JFA00000000000000000%04d", n) }

// seedMemories applies one remember per record, ids memID(1..n) in order.
func seedMemories(t *testing.T, app *pgxpool.Pool, recs ...func(m *domain.Memory)) {
	t.Helper()
	var ops []domain.MemoryOp
	prev := ""
	for i, edit := range recs {
		m := memRec(memID(i+1), fmt.Sprintf("body %d", i+1))
		edit(m)
		op := domain.MemoryOp{Seq: int64(i + 1), At: m.RecordedAt, Op: journal.OpRemember, ID: m.ID, Rec: m, Prev: prev,
			Sum: fmt.Sprintf("%064x", i+1)}
		prev = op.Sum
		ops = append(ops, op)
	}
	if err := (Memory{Pool: app}).Apply(context.Background(), ops, nil, false); err != nil {
		t.Fatal(err)
	}
}

func memSearch(t *testing.T, ro *pgxpool.Pool, q domain.MemoryQuery) []string {
	t.Helper()
	if q.Limit == 0 {
		q.Limit = 50
	}
	hits, err := Reader{Pool: ro}.SearchMemory(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range hits {
		out = append(out, h.ID)
	}
	return out
}

// The memory leg's leak trap and validity filter: every row below matches
// the query, and only scope, tier and status decide what comes back.
func TestMemorySearchScopeTierAndValidity(t *testing.T) {
	_, app, ro := docsDB(t)
	gone := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	body := func(scope string, more ...func(*domain.Memory)) func(*domain.Memory) {
		return func(m *domain.Memory) {
			m.Scope, m.Body = scope, "Rotate the signing key before a deploy. "+m.ID
			for _, f := range more {
				f(m)
			}
		}
	}
	status := func(s string) func(*domain.Memory) {
		return func(m *domain.Memory) { m.Status, m.ValidTo = s, &gone }
	}
	seedMemories(t, app,
		body("project:demo-app"),     // 1
		body("project:demo-billing"), // 2: the trap
		body("shared:demo"),          // 3
		body("global"),               // 4
		body("project:demo-app", func(m *domain.Memory) { m.Tier = "quarantined" }),                  // 5
		body("project:demo-app", status(domain.MemorySuperseded)),                                    // 6
		body("project:demo-app", status(domain.MemoryRetired)),                                       // 7
		body("project:demo-app", func(m *domain.Memory) { m.Status = "proposed" }),                   // 8
		body("project:demo-app", func(m *domain.Memory) { m.Status, m.ValidTo = "rejected", &gone }), // 9
		body("shared:other"), // 10
	)
	const q = "signing keys rotation"
	app1 := []string{"project:demo-app", "global"}
	for name, tc := range map[string]struct {
		q    domain.MemoryQuery
		want []int
	}{
		"project + shared + global": {domain.MemoryQuery{Text: q, Scopes: app1, Shared: true}, []int{1, 3, 4, 10}},
		"exact scopes only":         {domain.MemoryQuery{Text: q, Scopes: app1}, []int{1, 4}},
		"include stale":             {domain.MemoryQuery{Text: q, Scopes: []string{"project:demo-app"}, Stale: true}, []int{1, 6, 7}},
		"no project":                {domain.MemoryQuery{Text: q, Scopes: []string{"global"}, Shared: true}, []int{3, 4, 10}},
		"unknown project":           {domain.MemoryQuery{Text: q, Scopes: []string{"project:nope", "global"}, Shared: true}, []int{3, 4, 10}},
		"no stem in common":         {domain.MemoryQuery{Text: "zebra", Scopes: app1, Shared: true}, nil},
		"no lexeme at all":          {domain.MemoryQuery{Text: "the of", Scopes: app1, Shared: true}, nil},
	} {
		var want []string
		for _, n := range tc.want {
			want = append(want, memID(n))
		}
		got := memSearch(t, ro, tc.q)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	for _, text := range []string{`it's a \ test & | ! <-> ( ) : * 'x'`, `o''brien\\'`, "   "} {
		if _, err := (Reader{Pool: ro}).SearchMemory(context.Background(), domain.MemoryQuery{Text: text, Scopes: app1, Limit: 5}); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// Title stems weigh more than body stems, the limit holds, and the hit
// carries what a result line prints, the drift flag included.
func TestMemorySearchRanksAndFillsTheHit(t *testing.T) {
	su, app, ro := docsDB(t)
	seedMemories(t, app,
		func(m *domain.Memory) { m.Title, m.Body = "Deploy checklist", "Mentions backups once." },
		func(m *domain.Memory) {
			m.Title, m.Body, m.SourceItem, m.Pinned, m.Kind = "Backups run nightly", "Restic to the homelab.", "ULT-13", true, domain.KindDecision
		},
		func(m *domain.Memory) {
			m.Title, m.Body, m.SourceRef = "Unrelated", "Backup drills.", "README.md@0123abcd"
		},
		func(m *domain.Memory) { m.Title, m.Body, m.Origin = "Zebra", "One.", domain.OriginHarvester },
		func(m *domain.Memory) {
			m.Title, m.Body, m.Origin, m.ClaimedOrigin = "Zebra", "Two.", domain.OriginImport, domain.OriginHarvester
		},
		func(m *domain.Memory) {
			m.Title, m.Body, m.Origin, m.ClaimedOrigin, m.SourceRef = "Zebra", "Three.", domain.OriginImport, "agent", "README.md@0123abcd"
		},
	)
	if _, err := su.Exec(context.Background(), `UPDATE memory SET stale_suspect = true WHERE id = $1`, memID(2)); err != nil {
		t.Fatal(err)
	}
	hits, err := Reader{Pool: ro}.SearchMemory(context.Background(), domain.MemoryQuery{Text: "backup", Scopes: []string{"project:demo-app"}, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ID != memID(2) {
		t.Fatalf("want 2 hits, the title match first: %+v", hits)
	}
	h := hits[0]
	if h.Kind != domain.KindDecision || h.Scope != "project:demo-app" || h.Title != "Backups run nightly" || h.Body != "Restic to the homelab." ||
		h.Tier != domain.TierRecord || h.Status != domain.MemoryActive || h.Source != "ULT-13" || !h.Pinned || !h.Suspect ||
		!h.Date.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || h.Doc != "" {
		t.Errorf("hit: %+v", h)
	}
	all, _ := Reader{Pool: ro}.SearchMemory(context.Background(), domain.MemoryQuery{Text: "backup", Scopes: []string{"project:demo-app"}, Limit: 50})
	if len(all) != 3 || all[2].Source == "" && all[1].Source == "" {
		t.Errorf("want the source ref when there is no item: %+v", all)
	}
	for id, want := range map[string]string{memID(4): "harvested", memID(5): "harvested", memID(6): "README.md@0123abcd"} {
		hits, err := Reader{Pool: ro}.SearchMemory(context.Background(), domain.MemoryQuery{Text: "zebra", Scopes: []string{"project:demo-app"}, Limit: 9})
		if i := slices.IndexFunc(hits, func(h domain.SearchHit) bool { return h.ID == id }); err != nil || i < 0 || hits[i].Source != want {
			t.Errorf("source of %s: %+v, %v, want %s", id, hits, err, want)
		}
	}
	if stale, err := (Reader{Pool: ro}).MemoryStale(context.Background(), memID(2)); err != nil || !stale {
		t.Errorf("MemoryStale: %v %v", stale, err)
	}
	if by, err := (Reader{Pool: ro}).MemoryContradicted(context.Background(), memID(9), []string{"global"}); err != nil || by != nil {
		t.Errorf("a missing id is contradicted by %v, %v", by, err)
	}
	if stale, err := (Reader{Pool: ro}).MemoryStale(context.Background(), memID(9)); err != nil || stale {
		t.Errorf("MemoryStale of a missing id: %v %v", stale, err)
	}
}

var (
	reMemIdx  = regexp.MustCompile(`Bitmap Index Scan on (\w+)`)
	reMemCond = regexp.MustCompile(`Index Cond: \(\(?(?:m\.)?(tsv) @@`)
)

// The memory query must reach memory_tsv_idx through an Index Cond, with
// and without stale rows. On a tiny table the planner prefers a seq scan,
// then a walk of the partial dedup index (every row is active), so the
// first is off and the second is dropped inside a transaction that rolls
// back; a shape the GIN index cannot serve then plans a (disabled) seq scan.
func TestMemorySearchPlanUsesTheGINIndex(t *testing.T) {
	su, app, _ := docsDB(t)
	var recs []func(*domain.Memory)
	for i := range 30 {
		recs = append(recs, func(m *domain.Memory) { m.Body = fmt.Sprintf("Lesson %d about postgres sessions.", i) })
	}
	seedMemories(t, app, recs...)
	ctx := context.Background()
	for _, stale := range []bool{false, true} {
		var lines []string
		tx, err := su.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = func() error {
			if _, err := tx.Exec(ctx, `DROP INDEX memory_active_content_idx; SET LOCAL enable_seqscan = off`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `EXPLAIN `+memorySearchSQL, "postgres session", []string{"project:demo-app"}, true, stale, 50, domain.StopWordsPT)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}()
		if rerr := tx.Rollback(ctx); err != nil || rerr != nil {
			t.Fatal(err, rerr)
		}
		plan := strings.Join(lines, "\n")
		idx, cond := reMemIdx.FindAllStringSubmatch(plan, -1), reMemCond.FindAllStringSubmatch(plan, -1)
		if len(idx) != 1 || idx[0][1] != "memory_tsv_idx" || len(cond) != 1 || strings.Contains(plan, "Seq Scan on memory") {
			t.Fatalf("stale %v: want one bitmap scan on memory_tsv_idx with an Index Cond on tsv:\n%s", stale, plan)
		}
	}
	var kept bool
	if err := su.QueryRow(ctx, `SELECT to_regclass('memory_active_content_idx') IS NOT NULL`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the dedup index did not survive the rollback: %v", err)
	}
}

// The doc leg's side of search: the status filter, the shared flag, and the
// piece id the snippet and the section read-back hang on.
func TestLexicalStatusSharedAndReadBack(t *testing.T) {
	_, app, ro := docsDB(t)
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	ctx := context.Background()
	upsert(t, p, "app/old.md", "project:demo-app", "# Sessions in MySQL\n\nStatus: superseded by DA-12.\n\n## Decision\nSessions live in MySQL.\n")
	upsert(t, p, "app/new.md", "project:demo-app", "# Sessions in Postgres\n\n## Decision\nSessions live in Postgres.\n")
	upsert(t, p, "app/idea.md", "project:demo-app", "# Sessions in Redis\n\nStatus: proposal\n")
	upsert(t, p, "bill/x.md", "project:demo-billing", "# Sessions\nBilling sessions live elsewhere.\n")
	upsert(t, p, "shared/s.md", "shared:demo", "# Sessions\nShared sessions policy.\n")
	upsert(t, p, "g/g.md", "global", "# Sessions\nGlobal sessions note.\n")
	docsOf := func(q domain.LexicalQuery) []string {
		t.Helper()
		q.Text, q.Limit = "sessions", 50
		hits, err := r.SearchLexical(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.Path+":"+h.Status)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	app1 := []string{"project:demo-app", "global"}
	for name, tc := range map[string]struct {
		q    domain.LexicalQuery
		want []string
	}{
		"default":         {domain.LexicalQuery{Scopes: app1, Shared: true}, []string{"app/idea.md:proposed", "app/new.md:active", "g/g.md:active", "shared/s.md:active"}},
		"with superseded": {domain.LexicalQuery{Scopes: []string{"project:demo-app"}, Superseded: true}, []string{"app/idea.md:proposed", "app/new.md:active", "app/old.md:superseded"}},
		"no shared flag":  {domain.LexicalQuery{Scopes: app1}, []string{"app/idea.md:proposed", "app/new.md:active", "g/g.md:active"}},
		"no project":      {domain.LexicalQuery{Scopes: []string{"global"}, Shared: true}, []string{"g/g.md:active", "shared/s.md:active"}},
	} {
		if got := docsOf(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}

	long := "# Long\n\n## Big\n" + strings.Repeat("Sessions are kept in the store for a day.\n\n", 120)
	upsert(t, p, "app/long.md", "project:demo-app", long)
	hits, err := r.SearchLexical(ctx, domain.LexicalQuery{Text: "sessions store", Scopes: []string{"project:demo-app"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	byID := map[int64]domain.LexicalHit{}
	for _, h := range hits {
		ids = append(ids, h.ChunkID)
		byID[h.ChunkID] = h
	}
	snips, err := r.DocSnippets(ctx, ids, 40)
	if err != nil || len(snips) != len(hits) || len(hits) == 0 {
		t.Fatalf("snippets %d for %d hits: %v", len(snips), len(hits), err)
	}
	for id, s := range snips {
		h := byID[id]
		var slug, path, part string
		if err := ro.QueryRow(ctx, `SELECT coalesce(c.slug, ''), d.path, c.part::text FROM chunk c JOIN doc d ON d.id = c.doc_id WHERE c.id = $1`, id).
			Scan(&slug, &path, &part); err != nil || slug != h.Slug || path != h.Path || part != fmt.Sprint(h.Part) {
			t.Errorf("chunk %d is %s#%s part %s, the hit says %s part %d (%v)", id, path, slug, part, h.Anchor(), h.Part, err)
		}
		if len([]rune(s.Body)) > 40 || s.Title == "" || s.IndexedAt.IsZero() {
			t.Errorf("snippet of %s: %+v", h.Anchor(), s)
		}
	}

	big := "big"
	sec, ok, err := r.DocSection(ctx, "app/long.md", &big, 100000)
	if err != nil || !ok || sec.Truncated || sec.Scope != "project:demo-app" || sec.Heading != "Long > Big" || sec.Status != "active" ||
		strings.Count(sec.Body, "Sessions are kept") != 120 {
		t.Errorf("whole section: ok %v err %v truncated %v heading %q, %d sentences", ok, err, sec.Truncated, sec.Heading, strings.Count(sec.Body, "Sessions are kept"))
	}
	if sec, _, _ := r.DocSection(ctx, "app/long.md", &big, 500); !sec.Truncated || len([]rune(sec.Body)) != 500 {
		t.Errorf("capped section: truncated %v, %d characters", sec.Truncated, len([]rune(sec.Body)))
	}
	dec := "decision"
	if sec, ok, _ := r.DocSection(ctx, "app/old.md", &dec, 1000); !ok || sec.Status != "superseded" {
		t.Errorf("a superseded section reads back with its status: %v %+v", ok, sec)
	}
	for _, miss := range []struct {
		path string
		slug *string
	}{{"app/long.md", nil}, {"app/none.md", &big}, {"app/new.md", &big}} {
		if _, ok, err := r.DocSection(ctx, miss.path, miss.slug, 1000); ok || err != nil {
			t.Errorf("%s: ok %v err %v", miss.path, ok, err)
		}
	}
}

// 0020 on a table that already holds rows: the vector is filled for them.
func TestMemoryVectorIsGenerated(t *testing.T) {
	su, app, _ := docsDB(t)
	seedMemories(t, app, func(m *domain.Memory) { m.Title, m.Body = "Rotating keys", "Deploys wait." })
	var tsv string
	if err := su.QueryRow(context.Background(), `SELECT tsv::text FROM memory`).Scan(&tsv); err != nil {
		t.Fatal(err)
	}
	if tsv != `'deploy':3 'key':2A 'rotat':1A 'wait':4` {
		t.Errorf("tsv %s", tsv)
	}
	if _, err := app.Exec(context.Background(), `UPDATE memory SET tsv = ''`); err == nil {
		t.Error("the app role rewrote a generated vector")
	}
}

// A row says which active ones speak against it, and only those the caller
// may read.
func TestMemoryContradicted(t *testing.T) {
	ctx := context.Background()
	su, app, ro := docsDB(t)
	against := func(scope, kind string) func(*domain.Memory) {
		return func(m *domain.Memory) { m.Scope, m.Links = scope, []domain.MemoryLink{{Kind: kind, To: memID(1)}} }
	}
	const own = "project:demo-app"
	seedMemories(t, app, func(m *domain.Memory) { m.Scope = "global" }, against(own, domain.LinkContradicts), against("project:demo-billing", domain.LinkContradicts),
		against(own, "relates_to"), against(own, domain.LinkContradicts), func(m *domain.Memory) {
			against("global", domain.LinkContradicts)(m)
			m.Origin = "harvester"
		})
	if _, err := su.Exec(ctx, `UPDATE memory SET status = 'retired', valid_to = now() WHERE id = $1`, memID(5)); err != nil {
		t.Fatal(err)
	}
	by, err := Reader{Pool: ro}.MemoryContradicted(ctx, memID(1), []string{own, "global"})
	if want := []domain.Contradiction{{ID: memID(6), Harvested: true, Tier: domain.TierRecord}, {ID: memID(2), Tier: domain.TierRecord}}; err != nil || !slices.Equal(by, want) {
		t.Errorf("contradicted by %v, %v, want %v", by, err, want)
	}
}

// What of the query a row holds: stop words of both languages and the
// project's name are not counted, and a title counts whole or not at all.
func TestMemorySearchSaysHowMuchOfTheQueryARowHolds(t *testing.T) {
	_, app, ro := docsDB(t)
	seedMemories(t, app,
		func(m *domain.Memory) {
			m.Title, m.Body = "Backup goes to the spare disk", "Para que demo-app survives."
		},
		func(m *domain.Memory) { m.Title, m.Body = "Backup", "One word is no title." },
		func(m *domain.Memory) { m.Title, m.Body = "The", "Backup." },
	)
	type row struct {
		asked, held int
		titled      bool
	}
	for text, want := range map[string][3]row{
		"Backup goes to the spare disk":            {{4, 4, true}, {4, 1, false}, {4, 1, false}},
		"does the spare disk hold every backup":    {{5, 3, false}, {5, 1, false}, {5, 1, false}},
		"para que demo-app backup":                 {{1, 1, false}, {1, 1, false}, {1, 1, false}},
		"it's a \\ backup | o''clock":              {{2, 1, false}, {2, 1, false}, {2, 1, false}},
		"spare disk where the backup goes at nine": {{5, 4, true}, {5, 1, false}, {5, 1, false}},
	} {
		hits, err := Reader{Pool: ro}.SearchMemory(context.Background(), domain.MemoryQuery{Text: text, Scopes: []string{"project:demo-app", "global"}, Limit: 9})
		if err != nil || len(hits) != 3 {
			t.Fatalf("%q: %d hits, %v", text, len(hits), err)
		}
		for _, h := range hits {
			for i, w := range want {
				if got := (row{h.Asked, h.Held, h.Titled}); h.ID == memID(i+1) && got != w {
					t.Errorf("%q, row %d: %+v, want %+v", text, i+1, got, w)
				}
			}
		}
	}
}

// ULTRON-47, the review: what a title or a half of the question is made of.
func TestAMemoryAnswersOnlyWithTwoWordsThatSaySomething(t *testing.T) {
	_, app, ro := docsDB(t)
	cases := []struct {
		name, title, body, question string
		want                        bool
	}{
		{"the project's name is no title word", "Demo-app backup", "Every night.", "restore the backup of demo-app by hand", false},
		{"a stop word is no title word", "Para o backup", "Every night.", "para onde vai o backup restaurado do disco", false},
		{"one compound is one word of the title", "Rate-limit", "Ten a second.", "how does the rate-limit key work for webhooks", false},
		{"one compound is one word of the question", "Rate-limit of the gateway", "Ten a second.", "is the rate-limit for webhooks", false},
		{"a compound and its part are one word", "Rate-limit of the gateway", "Ten a second.", "which rate is the rate-limit", false},
		{"common words in a body", "Prices in cents", "Reports still use floats.", "is MySQL still used for sessions", false},
		{"half, none of it in the title", "Nightly job", "The backup goes to the spare disk.", "backup on which disk", false},

		{"a title of two words", "Backup disk", "The spare one.", "please say again where the nightly backup went and what disk somebody chose", true},
		{"a title without the project's name", "Demo-app backup disk", "The spare one.", "please say again where the nightly backup went and what disk somebody chose", true},
		{"a title with a Portuguese stop word", "Disco para o backup", "O reserva.", "diga de novo qual disco guarda o backup feito toda noite", true},
		{"half, one word in the title", "Nightly backup", "It goes to the spare disk.", "which disk holds each backup copy", true},
		{"a compound and one word more", "Rate-limit of the gateway", "Ten a second per key.", "which key has the rate-limit for webhooks", true},
		{"a compound written apart", "Rate limit of the gateway", "Ten a second per key.", "which key has the rate-limit for webhooks", true},
	}
	var recs []func(*domain.Memory)
	for i, c := range cases {
		recs = append(recs, func(m *domain.Memory) { m.Title, m.Body = c.title, fmt.Sprintf("%s Row %d.", c.body, i) })
	}
	seedMemories(t, app, recs...)
	for i, c := range cases {
		hits, err := Reader{Pool: ro}.SearchMemory(context.Background(), domain.MemoryQuery{Text: c.question, Scopes: []string{"project:demo-app"}, Limit: 50})
		at := slices.IndexFunc(hits, func(h domain.SearchHit) bool { return h.ID == memID(i+1) })
		if err != nil || at < 0 {
			t.Fatalf("%s: row not found in %d, %v", c.name, len(hits), err)
		}
		if h := hits[at]; h.Answers() != c.want {
			t.Errorf("%s: answers %v, want %v: %+v", c.name, h.Answers(), c.want, h)
		}
	}
}

// Functions planned at 1000 rows each once made every search 370 ms: the
// planner had it compiled.
func TestMemorySearchIsPlannedWithoutTheJIT(t *testing.T) {
	su, app, _ := docsDB(t)
	var recs []func(*domain.Memory)
	for i := range 200 {
		recs = append(recs, func(m *domain.Memory) { m.Title, m.Body = "Backup disk", fmt.Sprintf("The spare one, %d.", i) })
	}
	seedMemories(t, app, recs...)
	if _, err := su.Exec(t.Context(), `ANALYZE memory`); err != nil {
		t.Fatal(err)
	}
	rows, err := su.Query(t.Context(), `EXPLAIN `+memorySearchSQL, "which backup disk", []string{"project:demo-app"}, true, false, 50, domain.StopWordsPT)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(plan) == 0 || slices.Contains(plan, "JIT:") {
		t.Errorf("%v:\n%s", err, strings.Join(plan, "\n"))
	}
}
