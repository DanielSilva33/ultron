package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

func memOp(seq int64, op, id, ref, prev string, rec *domain.Memory) domain.MemoryOp {
	return domain.MemoryOp{Seq: seq, At: time.Date(2026, 12, 1, 10, 0, int(seq), 0, time.UTC), Op: op, ID: id, Ref: ref,
		Rec: rec, Prev: prev, Sum: strings.Repeat(string(rune('a'+seq)), 64)}
}

func memRec(id, body string) *domain.Memory {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return &domain.Memory{ID: id, Kind: domain.KindLesson, Scope: "project:demo-app", Title: "T", Body: body, Lang: "en",
		Origin: "operator", Tier: domain.TierRecord, Status: domain.MemoryActive, AuthorPrincipal: "class:operator",
		RecordedAt: at, ValidFrom: at}
}

const (
	memA = "mem_01JFA0000000000000000000AA"
	memB = "mem_01JFA0000000000000000000BB"
)

func memoryDB(t *testing.T) (su, app, ro *pgxpool.Pool, ops []domain.MemoryOp) {
	t.Helper()
	su, app, ro = docsDB(t)
	b := memRec(memB, "second body")
	b.Links = []domain.MemoryLink{{Kind: domain.LinkSupersedes, To: memA}}
	ops = []domain.MemoryOp{memOp(1, journal.OpRemember, memA, "", "", memRec(memA, "first body"))}
	ops = append(ops, memOp(2, journal.OpSupersede, memB, memA, ops[0].Sum, b))
	if err := (Memory{Pool: app}).Apply(context.Background(), ops, nil, false); err != nil {
		t.Fatal(err)
	}
	return su, app, ro, ops
}

func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// The head moves with the rows in one transaction, and only a line that
// follows it is applied.
func TestMemoryApplyFollowsTheHead(t *testing.T) {
	ctx := context.Background()
	_, app, _, ops := memoryDB(t)
	p := Memory{Pool: app}
	if seq, sum, err := p.Head(ctx); err != nil || seq != 2 || sum != ops[1].Sum {
		t.Fatalf("head %d %s %v", seq, sum, err)
	}
	rows, _ := p.Dump(ctx)
	if len(rows) != 2 || rows[0].Status != domain.MemorySuperseded || rows[0].SupersededBy != memB || rows[0].ValidTo == nil ||
		len(rows[1].Links) != 1 || rows[1].RecordedAt.Location() != time.UTC {
		t.Fatalf("rows %+v", rows)
	}
	c := memRec("mem_01JFA0000000000000000000CC", "third body")
	for name, op := range map[string]domain.MemoryOp{
		"replayed line": ops[1],
		"gap":           memOp(4, journal.OpRemember, c.ID, "", ops[1].Sum, c),
		"other chain":   memOp(3, journal.OpRemember, c.ID, "", strings.Repeat("0", 64), c),
	} {
		if err := p.Apply(ctx, []domain.MemoryOp{op}, nil, false); !errors.Is(err, ErrMemoryHead) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A failing op rolls the whole batch back, head included.
	bad := []domain.MemoryOp{memOp(3, journal.OpRemember, c.ID, "", ops[1].Sum, c)}
	bad = append(bad, memOp(4, journal.OpForget, "mem_01JFA0000000000000000000ZZ", "", bad[0].Sum, nil))
	if err := p.Apply(ctx, bad, nil, false); err == nil || !strings.Contains(err.Error(), "not active") {
		t.Fatalf("forget of a missing memory: %v", err)
	}
	if seq, _, _ := p.Head(ctx); seq != 2 {
		t.Fatalf("head moved to %d on a failed batch", seq)
	}
	if rows, _ := p.Dump(ctx); len(rows) != 2 {
		t.Fatalf("a failed batch left %d rows", len(rows))
	}
	// The same missing id is tolerated once a purge names it.
	if err := p.Apply(ctx, bad, map[string]bool{"mem_01JFA0000000000000000000ZZ": true}, false); err != nil {
		t.Fatal(err)
	}
	if id, err := p.Duplicate(ctx, "project:demo-app", domain.KindLesson, domain.MemoryContentHash("SECOND  body")); err != nil || id != memB {
		t.Errorf("duplicate lookup: %q %v", id, err)
	}
	if id, _ := p.Duplicate(ctx, "project:demo-app", domain.KindLesson, domain.MemoryContentHash("first body")); id != "" {
		t.Errorf("a superseded body counts as a duplicate: %s", id)
	}
}

// Identity, content and provenance cannot be rewritten, by ultron_app or by
// the owner; ultron_app cannot remove the guard; ultron_ro cannot write.
func TestMemoryRowsAreImmutableWhereItMatters(t *testing.T) {
	ctx := context.Background()
	su, app, ro, _ := memoryDB(t)
	for _, set := range []string{"origin = 'harvester'", "attested = true", "author_principal = 'class:agent'", "body = 'edited'",
		"title = 'edited'", "scope = 'global'", "kind = 'fact'", "source_run_id = 'run-9'", "source_ref = 'a@0123abc'",
		"evidence = 'made up'", "recorded_at = now()", "content_hash = sha256('x')", "id = 'mem_01JFA0000000000000000000ZZ'"} {
		for role, pool := range map[string]*pgxpool.Pool{"ultron_app": app, "owner": su} {
			if _, err := pool.Exec(ctx, `UPDATE memory SET `+set+` WHERE id = $1`, memB); sqlState(err) != "23000" {
				t.Errorf("%s: SET %s: %v", role, set, err)
			}
		}
	}
	if _, err := app.Exec(ctx, `UPDATE memory SET pinned = true, tier = 'quarantined' WHERE id = $1`, memB); err != nil {
		t.Errorf("anchor: a mutable column must update: %v", err)
	}
	for _, sql := range []string{`DROP TRIGGER memory_immutable ON memory`, `ALTER TABLE memory DISABLE TRIGGER memory_immutable`,
		`TRUNCATE memory CASCADE`, `DELETE FROM memory_journal_head`, `DELETE FROM memory_link`, `INSERT INTO memory_journal_head (one, seq, sum) VALUES (false, 0, '')`} {
		if _, err := app.Exec(ctx, sql); sqlState(err) != "42501" && sqlState(err) != "23514" {
			t.Errorf("ultron_app ran %q: %v", sql, err)
		}
	}
	for _, sql := range []string{`UPDATE memory SET pinned = true`, `DELETE FROM memory`, `UPDATE memory_journal_head SET seq = 0`,
		`INSERT INTO memory_link (from_id, to_id, kind, seq) VALUES ('` + memA + `', '` + memB + `', 'relates_to', 9)`} {
		if _, err := ro.Exec(ctx, sql); sqlState(err) != "42501" {
			t.Errorf("ultron_ro ran %q: %v", sql, err)
		}
	}
	if rows, err := (Memory{Pool: ro}).Dump(ctx); err != nil || len(rows) != 2 {
		t.Errorf("anchor: ultron_ro reads: %d %v", len(rows), err)
	}
	// The table refuses what Validate refuses: a 601-character lesson, a
	// second active copy of a body, an active row with an end.
	long := memRec("mem_01JFA0000000000000000000CC", strings.Repeat("a", 601))
	dup := memRec("mem_01JFA0000000000000000000CC", "Second  BODY")
	ended := memRec("mem_01JFA0000000000000000000CC", "third body")
	ended.ValidTo = &ended.ValidFrom
	for name, tc := range map[string]struct {
		rec  *domain.Memory
		code string
	}{"body cap": {long, "23514"}, "active duplicate": {dup, "23505"}, "active with valid_to": {ended, "23514"}} {
		err := (Memory{Pool: app}).Apply(ctx, []domain.MemoryOp{memOp(3, journal.OpRemember, tc.rec.ID, "", strings.Repeat("c", 64), tc.rec)}, nil, false)
		if sqlState(err) != tc.code {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The dedup lookup reads the partial unique index.
func TestMemoryDuplicateUsesItsIndex(t *testing.T) {
	ctx := context.Background()
	su, _, _, _ := memoryDB(t)
	rows, err := su.Query(ctx, `EXPLAIN SELECT id FROM memory WHERE scope = $1 AND kind = $2 AND content_hash = $3 AND status = 'active'`,
		"project:demo-app", domain.KindLesson, domain.MemoryContentHash("second body"))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		plan = append(plan, l)
	}
	p := strings.Join(plan, "\n")
	if !strings.Contains(p, "memory_active_content_idx") || !strings.Contains(p, "Index Cond") || !strings.Contains(p, "content_hash =") {
		t.Fatalf("plan:\n%s", p)
	}
}

// ULT-22b1: the queries of propose and flag, on real rows. B is active
// ("second body"), A superseded ("first body").
func TestMemoryProposalQueries(t *testing.T) {
	ctx := context.Background()
	su, app, _, ops := memoryDB(t)
	p := Memory{Pool: app}
	prop := func(id, scope, body string) *domain.Memory {
		m := memRec(id, body)
		m.Scope, m.Origin, m.AuthorPrincipal = scope, "agent", "class:agent"
		m.Tier, m.Status, m.Suspicious = domain.TierQuarantined, domain.MemoryProposed, true
		return m
	}
	const (
		memC = "mem_01JFA0000000000000000000CC"
		memD = "mem_01JFA0000000000000000000DD"
		memE = "mem_01JFA0000000000000000000EE"
	)
	prev := ops[1].Sum
	op := func(seq int64, kind, id string, rec *domain.Memory) domain.MemoryOp {
		o := memOp(seq, kind, id, "", prev, rec)
		o.Sum = strings.Repeat(string("0123456789abcdef"[seq]), 64)
		prev = o.Sum
		return o
	}
	next := []domain.MemoryOp{op(3, journal.OpPropose, memC, prop(memC, "project:demo-app", "third body"))}
	next = append(next, op(4, journal.OpPropose, memD, prop(memD, "project:other-app", "third body")))
	next = append(next, op(5, journal.OpPropose, memE, prop(memE, "project:demo-app", "second body")))
	rev := &domain.MemoryReview{ID: "rev_01JFA0000000000000000000AA", Memory: memB, Reason: "stale", Note: "moved",
		Project: "demo-app", AuthorPrincipal: "class:agent", RecordedAt: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC), Suspicious: true}
	flag := op(6, journal.OpFlag, memB, nil)
	flag.Review = rev
	next = append(next, flag)
	if err := p.Apply(ctx, next, nil, false); err != nil {
		t.Fatal(err)
	}
	hash := domain.MemoryContentHash
	for name, c := range map[string]struct {
		scope, body, want string
	}{
		"proposed":            {"project:demo-app", "third body", memC},
		"active before":       {"project:demo-app", "second body", memB},
		"other scope":         {"project:other-app", "third body", memD},
		"superseded is not":   {"project:demo-app", "first body", ""},
		"unknown":             {"project:demo-app", "fourth body", ""},
		"other scope, active": {"project:other-app", "second body", ""},
	} {
		if got, err := p.ProposalDuplicate(ctx, c.scope, domain.KindLesson, hash(c.body)); err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", name, got, err, c.want)
		}
	}
	if _, err := su.Exec(ctx, `UPDATE memory SET status = 'rejected' WHERE id = $1`, memC); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.ProposalDuplicate(ctx, "project:demo-app", domain.KindLesson, hash("third body")); got != "" {
		t.Errorf("a rejected row is a duplicate: %q", got)
	}
	bodies, err := p.Bodies(ctx, "project:demo-app", domain.KindLesson)
	if err != nil || len(bodies) != 2 || bodies[0].ID != memB || bodies[1].ID != memE || bodies[1].Body != "second body" {
		t.Fatalf("bodies: %+v %v", bodies, err)
	}
	if err := p.Hit(ctx, memE); err != nil {
		t.Fatal(err)
	}
	var hits int
	if err := su.QueryRow(ctx, `SELECT hits FROM memory WHERE id = $1`, memE).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("hits %d %v", hits, err)
	}
	if m, ok, _ := p.Get(ctx, memE); !ok || !m.Suspicious {
		t.Fatalf("suspicious did not round-trip: %+v", m)
	}
	reviews, err := p.Reviews(ctx, memB)
	if err != nil || len(reviews) != 1 || reviews[0] != *rev {
		t.Fatalf("reviews: %+v %v", reviews, err)
	}
	purge := op(7, journal.OpPurge, memB, nil)
	if err := p.Apply(ctx, []domain.MemoryOp{purge}, map[string]bool{memB: true}, false); err != nil {
		t.Fatal(err)
	}
	if reviews, err := p.Reviews(ctx, memB); err != nil || len(reviews) != 0 {
		t.Fatalf("a purge left the review: %+v %v", reviews, err)
	}
}

// ProjectKnown matches a projector-made row by slug, case folded, as the
// brain role; a prefix or an unknown slug is not a project.
func TestMemoryProjectKnown(t *testing.T) {
	ctx := context.Background()
	su, app, _, _ := memoryDB(t)
	if _, err := su.Exec(ctx, `INSERT INTO project (slug) VALUES ('Demo-App'), ('other-app')`); err != nil {
		t.Fatal(err)
	}
	p := Memory{Pool: app}
	for slug, want := range map[string]bool{"demo-app": true, "other-app": true, "demo-ap": false, "demo-app2": false, "": false} {
		got, err := p.ProjectKnown(ctx, slug)
		if err != nil || got != want {
			t.Errorf("ProjectKnown(%q) = %v, %v; want %v", slug, got, err, want)
		}
	}
}
