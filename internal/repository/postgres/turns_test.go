package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/migrations"
)

func turnRow(text string) domain.Turn {
	sha := domain.TextSHA(text)
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return domain.Turn{
		UID: domain.TurnUID("demo-app", domain.TurnHuman, ts.Format(time.RFC3339Nano), sha), Project: "demo-app",
		Session: "s-1", Run: "s-1", Seq: 10, Role: domain.TurnHuman, Origin: domain.OriginTyped,
		Status: domain.TurnActive, TS: ts, Text: text, SHA: sha,
	}
}

func TestInsertTurnsWritesEachUIDOnce(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	p := Turns{Pool: app}
	a, b := turnRow("ship the retry fix"), turnRow("then cut the release")
	if n, err := p.InsertTurns(ctx, []domain.Turn{a, b}); err != nil || n != 2 {
		t.Fatalf("first insert = %d, %v, want 2", n, err)
	}
	// A rewritten transcript resends the same turn from another offset.
	moved := a
	moved.Seq, moved.Session = 999, "s-2"
	if n, err := p.InsertTurns(ctx, []domain.Turn{moved, b}); err != nil || n != 0 {
		t.Fatalf("second insert = %d, %v, want 0", n, err)
	}
	var rows int
	var seq int64
	if err := ro.QueryRow(ctx, `SELECT count(*), min(seq) FROM turn WHERE tsv @@ to_tsquery('simple', 'retry')`).Scan(&rows, &seq); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || seq != 10 {
		t.Fatalf("rows, seq = %d, %d: the first writer owns a uid", rows, seq)
	}
	if _, err := ro.Exec(ctx, `UPDATE turn SET text = 'x'`); err == nil {
		t.Fatal("the read role wrote a turn")
	}
	if _, err := app.Exec(ctx, `UPDATE turn SET text = 'x'`); err == nil {
		t.Fatal("the app role rewrote a turn")
	}
	_ = su
}

// The undo in each migration's own comment, the newer first: run as written,
// the next deploy builds everything again.
func TestTheTurnMigrationCanBeUndoneAndRunAgain(t *testing.T) {
	su, app, _ := docsDB(t)
	ctx := context.Background()
	w := turnRow("a worker's answer")
	w.Role, w.Origin, w.Item = domain.TurnWorker, domain.OriginAgent, "DEMO-1"
	if _, err := (Turns{Pool: app}).InsertTurns(ctx, []domain.Turn{w}); err != nil {
		t.Fatal(err)
	}
	// A list longer than its k is cut back, or the older CHECK would not go on.
	logged(t, app, who("demo-app", "agent", "s1"), 0, "port", "a.md", "b.md")
	if _, err := su.Exec(ctx, `UPDATE search_log SET k = 1`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ file, code string }{{"0035_search_words.sql", "\nSET LOCAL"}, {"0029_turn.sql", "\nCREATE TABLE"}} {
		src, err := migrations.FS.ReadFile(m.file)
		if err != nil {
			t.Fatal(err)
		}
		_, undo, _ := strings.Cut(string(src), "-- Reversal")
		_, undo, _ = strings.Cut(undo, "\n")
		undo, _, _ = strings.Cut(undo, m.code)
		undo = strings.ReplaceAll("\n"+undo, "\n-- ", "\n")
		if _, err := su.Exec(ctx, undo); err != nil {
			t.Fatalf("%v in:\n%s", err, undo)
		}
	}
	ran, err := Migrate(ctx, su, migrations.FS)
	if err != nil || !slices.Equal(ran, []string{"0029_turn.sql", "0035_search_words.sql"}) {
		t.Fatalf("after the undo, migrate ran %v, %v", ran, err)
	}
	if n, err := (Turns{Pool: app}).InsertTurns(ctx, []domain.Turn{turnRow("back again")}); err != nil || n != 1 {
		t.Fatalf("insert = %d, %v", n, err)
	}
}

func TestTurnTableRefusesWhatTheServiceRefuses(t *testing.T) {
	_, app, _ := docsDB(t)
	ctx := context.Background()
	p := Turns{Pool: app}
	for name, mut := range map[string]func(*domain.Turn){
		"long text":        func(r *domain.Turn) { r.Text = strings.Repeat("a", domain.MaxTurnText+1) },
		"empty text":       func(r *domain.Turn) { r.Text = "" },
		"role":             func(r *domain.Turn) { r.Role = "tool" },
		"agent human":      func(r *domain.Turn) { r.Origin = domain.OriginAgent },
		"typed final":      func(r *domain.Turn) { r.Role = domain.TurnFinal },
		"uppercase slug":   func(r *domain.Turn) { r.Project = "Demo" },
		"path as session":  func(r *domain.Turn) { r.Session = "/Users/alice/x" },
		"unknown status":   func(r *domain.Turn) { r.Status = "curated" },
		"negative seq":     func(r *domain.Turn) { r.Seq = -1 },
		"uid is not a sha": func(r *domain.Turn) { r.UID = "abc" },
	} {
		r := turnRow("a plain turn")
		mut(&r)
		if n, err := p.InsertTurns(ctx, []domain.Turn{r}); err == nil {
			t.Errorf("%s: stored (%d)", name, n)
		}
	}
	if n, err := p.InsertTurns(ctx, []domain.Turn{turnRow("a plain turn")}); err != nil || n != 1 {
		t.Fatalf("anchor: the unmutated row = %d, %v", n, err)
	}
}

// seedTurns stores one turn per mutation of a base row, a second apart.
func seedTurns(t *testing.T, app *pgxpool.Pool, muts ...func(*domain.Turn)) {
	t.Helper()
	var ts []domain.Turn
	for i, mut := range muts {
		r := turnRow("x")
		r.TS = r.TS.Add(time.Duration(i) * time.Second)
		mut(&r)
		r.SHA = domain.TextSHA(r.Text)
		r.UID = domain.TurnUID(r.Project, r.Role, r.TS.Format(time.RFC3339Nano), r.SHA)
		ts = append(ts, r)
	}
	if n, err := (Turns{Pool: app}).InsertTurns(context.Background(), ts); err != nil || n != len(ts) {
		t.Fatalf("seed = %d, %v", n, err)
	}
}

func TestSearchTurnsKeepsToTheProjectAndTheFilters(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	set := func(text string, more ...func(*domain.Turn)) func(*domain.Turn) {
		return func(r *domain.Turn) {
			r.Text = text
			for _, m := range more {
				m(r)
			}
		}
	}
	final := func(r *domain.Turn) { r.Role, r.Origin = domain.TurnFinal, domain.OriginAgent }
	seedTurns(t, app,
		set("the retry backoff is wrong"),
		set("retry backoff backoff fixed", final, func(r *domain.Turn) { r.Session = "s-2" }),
		set("OTHER retry backoff", func(r *domain.Turn) { r.Project = "demo-api" }),
		set("LINTED retry backoff", func(r *domain.Turn) { r.Status = domain.TurnQuarantined }),
		set("the the the que para with"),
		set("old retry", func(r *domain.Turn) { r.TS = r.TS.AddDate(0, 0, -3) }),
	)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		q    domain.TurnQuery
		want []string
	}{
		"project":    {domain.TurnQuery{Text: "the backoff"}, []string{"retry backoff backoff fixed", "the retry backoff is wrong"}},
		"or, ranked": {domain.TurnQuery{Text: "retry backoff que"}, []string{"retry backoff backoff fixed", "the retry backoff is wrong", "old retry"}},
		"role":       {domain.TurnQuery{Text: "backoff", Role: domain.TurnHuman}, []string{"the retry backoff is wrong"}},
		"session":    {domain.TurnQuery{Text: "retry", Session: "s-2"}, []string{"retry backoff backoff fixed"}},
		"since":      {domain.TurnQuery{Text: "old", Since: day}, nil},
		"stop words": {domain.TurnQuery{Text: "the para"}, nil},
	} {
		c.q.Project, c.q.Limit = "demo-app", 10
		hits, err := Reader{Pool: ro}.SearchTurns(ctx, c.q)
		if err != nil {
			t.Fatal(name, err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.Text)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	defer func(n int) { turnRankPool = n }(turnRankPool)
	turnRankPool = 1
	if hits, err := (Reader{Pool: ro}).SearchTurns(ctx, domain.TurnQuery{Text: "retry", Project: "demo-app", Limit: 10}); err != nil || len(hits) != 1 || hits[0].Text != "retry backoff backoff fixed" || hits[0].Origin != domain.OriginAgent {
		t.Errorf("a pool of 1 ranked %+v, %v: want the newest match alone", hits, err)
	}
	// On a tiny table the planner may walk the project index instead: gone
	// for this transaction only.
	tx, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off; DROP INDEX turn_project_ts_idx`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN `+turnSearchSQL, "retry", "demo-app", "", "", day, 5, turnRankPool)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if _, cond := indexScans(plan); cond["turn_tsv_idx"] != 1 {
		t.Errorf("the text match does not ride turn_tsv_idx:\n%s", strings.Join(plan, "\n"))
	}
}

func TestPurgedTurnsLeaveAndStayAway(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p := Turns{Pool: app}
	mk := func(project, session, text string, day int) domain.Turn {
		r := turnRow(text)
		r.Project, r.Session, r.TS = project, session, time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC)
		r.UID = domain.TurnUID(project, r.Role, r.TS.Format(time.RFC3339Nano), r.SHA)
		return r
	}
	all := []domain.Turn{mk("demo-app", "s-1", "one", 5), mk("demo-app", "s-2", "two", 5), mk("demo-api", "s-3", "three", 5), mk("demo-web", "s-4", "four", 1), mk("demo-web", "s-4", "five", 5)}
	left := func() string {
		t.Helper()
		var s string
		if err := ro.QueryRow(ctx, `SELECT coalesce(string_agg(text, ' ' ORDER BY text), '') FROM turn`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if n, err := p.InsertTurns(ctx, all); err != nil || n != 5 {
		t.Fatalf("seed = %d, %v", n, err)
	}
	if n, err := p.PurgeTurns(ctx, domain.TurnPurge{Session: "s-1"}, true); err != nil || n != 1 || left() != "five four one three two" {
		t.Fatalf("dry run = %d, %v, left %q", n, err, left())
	}
	for _, c := range []struct {
		w    domain.TurnPurge
		n    int64
		left string
	}{
		{domain.TurnPurge{Session: "s-1"}, 1, "five four three two"},
		{domain.TurnPurge{Project: "demo-api"}, 1, "five four two"},
		{domain.TurnPurge{Before: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}, 1, "five two"},
	} {
		if n, err := p.PurgeTurns(ctx, c.w, false); err != nil || n != c.n || left() != c.left {
			t.Fatalf("purge %+v = %d, %v, left %q, want %q", c.w, n, err, left(), c.left)
		}
	}
	if _, err := p.PurgeTurns(ctx, domain.TurnPurge{}, false); err == nil {
		t.Fatal("a purge with no selector ran")
	}
	// A backfill sends everything again: nothing purged comes back.
	if n, err := p.InsertTurns(ctx, all); err != nil || n != 0 || left() != "five two" {
		t.Fatalf("resend = %d, %v, left %q", n, err, left())
	}
	// Neither does a copy of a purged turn in the session that resumed it.
	resumed := []domain.Turn{mk("demo-app", "s-9", "one", 5), mk("demo-app", "s-9", "two", 5)}
	if n, err := p.InsertTurns(ctx, resumed); err != nil || n != 0 || left() != "five two" {
		t.Fatalf("a copy in another session = %d, %v, left %q", n, err, left())
	}
	var stones int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM turn_tombstone`).Scan(&stones); err != nil || stones != 3 {
		t.Fatalf("tombstones = %d, %v, want one per purged turn", stones, err)
	}
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM turn_tombstone`).Scan(&stones); err == nil {
		t.Fatal("the read role can read the tombstones")
	}
	// Turns no purge ever saw, older than it: a first backfill sends them, no
	// tombstone names them, and the rule alone keeps them out.
	unseen := map[string]domain.Turn{"session": mk("demo-app", "s-1", "unseen", 4), "project": mk("demo-api", "s-8", "unseen", 4), "before": mk("demo-web", "s-8", "unseen", 2)}
	for name, turn := range unseen {
		if n, err := p.InsertTurns(ctx, []domain.Turn{turn}); err != nil || n != 0 {
			t.Errorf("a turn the %s purge covers = %d, %v, want 0", name, n, err)
		}
	}
	// A purged session that goes on is captured from then on.
	later := mk("demo-app", "s-1", "six", 5)
	later.TS = time.Now().Add(time.Hour)
	later.UID = domain.TurnUID(later.Project, later.Role, later.TS.Format(time.RFC3339Nano), later.SHA)
	if n, err := p.InsertTurns(ctx, []domain.Turn{later}); err != nil || n != 1 {
		t.Fatalf("a turn said after the purge = %d, %v", n, err)
	}
	if n, err := p.SweepTurns(ctx, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)); err != nil || n != 2 || left() != "six" {
		t.Fatalf("sweep = %d, %v, left %q", n, err, left())
	}
}

// BenchmarkTurnSearch logs the latency of the turn leg at 50k turns; run it
// with -bench TurnSearch -benchtime 1x.
func BenchmarkTurnSearch(t *testing.B) {
	su, _, ro := docsDB(t)
	ctx := context.Background()
	// 90 words a turn from a skewed vocabulary of 20k: w1 is in most turns.
	if _, err := su.Exec(ctx, `INSERT INTO turn (uid, project, session_id, run_id, seq, role, origin, ts, text, sha)
		SELECT encode(sha256(i::text::bytea), 'hex'), CASE WHEN i % 5 = 0 THEN 'demo-api' ELSE 'demo-app' END, 's-' || i / 40, 's-' || i / 40, i, 'human', 'typed',
			now() - i * interval '1 minute', x.text, encode(sha256(x.text::bytea), 'hex')
		FROM generate_series(1, 50000) i, LATERAL (SELECT string_agg('w' || (1 + floor(20000 * power(random(), 4)))::int, ' ') AS text
			FROM generate_series(1, 90) WHERE i > 0) x`); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `ANALYZE turn`); err != nil {
		t.Fatal(err)
	}
	for name, words := range map[string][]string{"rare": {"w9000", "w15000"}, "medium": {"w400", "w900", "w2500"}, "common": {"w1", "w2", "w3"}} {
		var ds []time.Duration
		hits := 0
		for i := range 60 {
			q := domain.TurnQuery{Text: strings.Join(words[:1+i%len(words)], " "), Project: "demo-app", Limit: 5}
			start := time.Now()
			got, err := Reader{Pool: ro}.SearchTurns(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			ds, hits = append(ds, time.Since(start)), hits+len(got)
		}
		slices.Sort(ds)
		t.Logf("%s: p50 %s p95 %s max %s, hits %d", name, ds[30], ds[57], ds[59], hits)
	}
}

func TestAPurgeAndAnIngestNeverOverlap(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p := Turns{Pool: app}
	for name, c := range map[string]struct {
		hold string
		run  func() (int64, error)
	}{
		"a purge waits for a running ingest": {`SELECT pg_advisory_xact_lock_shared($1)`, func() (int64, error) {
			return p.PurgeTurns(ctx, domain.TurnPurge{Session: "s-1"}, false)
		}},
		"an ingest waits for a running purge": {`SELECT pg_advisory_xact_lock($1)`, func() (int64, error) {
			n, err := p.InsertTurns(ctx, []domain.Turn{turnRow("late")})
			return int64(n), err
		}},
	} {
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, c.hold, int64(turnLockKey)); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := c.run(); done <- err }()
		waiting := false
		for end := time.Now().Add(5 * time.Second); !waiting && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if err := ro.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid)))`,
				tx.Conn().PgConn().PID()).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
		}
		if !waiting {
			t.Errorf("%s: it did not", name)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A purge takes the rows; what ANALYZE sampled from them must not stay
// behind for the read role, and the VACUUM FULL of docs/memory.md has to clear the
// disk. The words are short enough to be sampled whole.
func TestAPurgeLeavesNoTextBehind(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	const word = "zebrafinch"
	muts := []func(*domain.Turn){func(r *domain.Turn) { r.Project, r.Session, r.Text = "demo-api", "s-9", "a kept turn" }}
	for i := range 40 {
		muts = append(muts, func(r *domain.Turn) { r.Text = word + " " + strings.Repeat("x", 1+i%4) })
	}
	seedTurns(t, app, muts...)
	exec := func(sql string) {
		t.Helper()
		if _, err := su.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	stats := func() (columns string, sampled int) {
		t.Helper()
		if err := ro.QueryRow(ctx, `SELECT coalesce(string_agg(attname, ' ' ORDER BY attname) FILTER (WHERE attname IN ('text', 'tsv', 'sha')), ''),
			count(*) FROM pg_stats WHERE tablename = 'turn'`).Scan(&columns, &sampled); err != nil {
			t.Fatal(err)
		}
		return columns, sampled
	}
	onDisk := func(rel string) (found bool) {
		t.Helper()
		exec(`CHECKPOINT`)
		if err := su.QueryRow(ctx, `SELECT position($2::bytea IN pg_read_binary_file(pg_relation_filepath($1::regclass))) > 0`, rel, []byte(word)).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	exec(`ANALYZE turn`)
	if !onDisk("turn") || !onDisk("turn_tsv_idx") {
		t.Fatal("the word is not on disk before the purge, so its absence would prove nothing")
	}
	if n, err := (Turns{Pool: app}).PurgeTurns(ctx, domain.TurnPurge{Project: "demo-app"}, false); err != nil || n != 40 {
		t.Fatalf("purge = %d, %v", n, err)
	}
	if columns, sampled := stats(); columns != "" || sampled == 0 {
		t.Errorf("statistics hold samples of %q (%d columns sampled)", columns, sampled)
	}
	exec(`VACUUM turn`)
	t.Logf("after a plain VACUUM: heap %v, index %v", onDisk("turn"), onDisk("turn_tsv_idx"))
	exec(`VACUUM (FULL, ANALYZE) turn`)
	if heap, index := onDisk("turn"), onDisk("turn_tsv_idx"); heap || index {
		t.Errorf("after VACUUM FULL: heap %v, index %v", heap, index)
	}
}
