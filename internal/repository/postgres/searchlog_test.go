package postgres

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

var slT0 = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

func who(project, caller, session string) domain.SearchCaller {
	return domain.SearchCaller{Project: project, Caller: caller, Session: session}
}

// logged writes one search at slT0+at that listed ids (all docs).
func logged(t *testing.T, app *pgxpool.Pool, w domain.SearchCaller, at time.Duration, query string, ids ...string) {
	t.Helper()
	e := domain.SearchEntry{SearchCaller: w, At: slT0.Add(at), Query: query, Key: domain.QueryKey(query), K: 5, IDs: ids, Latency: 12 * time.Millisecond}
	for range ids {
		e.Classes = append(e.Classes, domain.ResultDoc)
	}
	if err := (SearchLog{Pool: app}).AddSearch(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func opened(t *testing.T, app *pgxpool.Pool, w domain.SearchCaller, at time.Duration, what string) {
	t.Helper()
	if err := (SearchLog{Pool: app}).AddGet(context.Background(), domain.GetEntry{SearchCaller: w, At: slT0.Add(at), What: what, Class: domain.ResultDoc}); err != nil {
		t.Fatal(err)
	}
}

func TestSearchLogKeepsTheOrderAndTheClasses(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	e := domain.SearchEntry{SearchCaller: who("demo-app", "agent", "s1"), At: slT0, Degraded: "no-vector", Query: "Key rotation?", Key: "key rotation",
		K: 3, IDs: []string{"b.md#x", "mem_1", "a.md"}, Classes: []string{"doc", "memory", "doc"}, Latency: 12500 * time.Microsecond}
	if err := (SearchLog{Pool: app}).AddSearch(ctx, e); err != nil {
		t.Fatal(err)
	}
	var got domain.SearchEntry
	var ms float64
	if err := ro.QueryRow(ctx, `SELECT project, caller, session, at, degraded, query, flagged, query_key, k, result_ids, result_classes, latency_ms::float8 FROM search_log`).
		Scan(&got.Project, &got.Caller, &got.Session, &got.At, &got.Degraded, &got.Query, &got.Flagged, &got.Key, &got.K, &got.IDs, &got.Classes, &ms); err != nil {
		t.Fatal(err)
	}
	got.At, got.Latency = got.At.UTC(), time.Duration(ms*1000)*time.Microsecond
	if !reflect.DeepEqual(got, e) {
		t.Errorf("stored %+v\n  want %+v", got, e)
	}
	// Five full lines and the titles behind them; not one more.
	e.K, e.IDs, e.Classes = api.SearchDefaultK, nil, nil
	for i := range api.SearchDefaultK + api.SearchIndexLines {
		e.IDs, e.Classes = append(e.IDs, fmt.Sprintf("a.md#%d", i)), append(e.Classes, "doc")
	}
	if err := (SearchLog{Pool: app}).AddSearch(ctx, e); err != nil {
		t.Errorf("a list with its titles: %v", err)
	}
	e.IDs, e.Classes = append(e.IDs, "one more"), append(e.Classes, "doc")
	if err := (SearchLog{Pool: app}).AddSearch(ctx, e); err == nil || !strings.Contains(err.Error(), "search_log_check") {
		t.Errorf("one more than an answer holds: %v", err)
	}
	// An empty answer is a row too: the clearest miss there is.
	logged(t, app, who("demo-app", "agent", "s1"), time.Second, "nothing")
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM search_log WHERE cardinality(result_ids) = 0`).Scan(&n); err != nil || n != 1 {
		t.Errorf("empty answers %d (%v), want 1", n, err)
	}
	for _, q := range []string{`UPDATE search_log SET query = 'x'`, `UPDATE get_log SET what = 'x'`} {
		if _, err := app.Exec(ctx, q); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("ultron_app ran %q: %v", q, err)
		}
	}
}

// The search a get follows: same project, same session (else same caller),
// within 30 minutes; the newest that listed the id, else the newest.
func TestGetFollowsItsSearch(t *testing.T) {
	s1, s2 := who("demo-app", "agent", "s1"), who("demo-app", "agent", "s2")
	bare := who("demo-app", "agent", "")
	for name, c := range map[string]struct {
		searches func(app *pgxpool.Pool, t *testing.T)
		get      domain.SearchCaller
		at       time.Duration
		what     string
		want     string // query of the followed search and the rank
	}{
		"rank in the newest that listed it": {func(app *pgxpool.Pool, t *testing.T) {
			logged(t, app, s1, 0, "first", "a", "b", "c")
			logged(t, app, s1, time.Minute, "second", "x", "c")
			logged(t, app, s1, 2*time.Minute, "third", "x")
		}, s1, 3 * time.Minute, "c", "second 2"},
		"listed nowhere: the newest, no rank": {func(app *pgxpool.Pool, t *testing.T) {
			logged(t, app, s1, 0, "first", "a")
			logged(t, app, s1, time.Minute, "second", "b")
		}, s1, 3 * time.Minute, "z", "second 0"},
		"another session": {func(app *pgxpool.Pool, t *testing.T) { logged(t, app, s2, 0, "first", "a") }, s1, time.Minute, "a", ""},
		"another project": {func(app *pgxpool.Pool, t *testing.T) {
			logged(t, app, who("demo-billing", "agent", "s1"), 0, "first", "a")
		}, s1, time.Minute, "a", ""},
		"no session: the caller": {func(app *pgxpool.Pool, t *testing.T) {
			logged(t, app, bare, 0, "bare", "a")
			logged(t, app, s1, time.Minute, "of a session", "a")
			logged(t, app, who("demo-app", "ui", ""), time.Minute, "of the ui", "a")
		}, bare, 2 * time.Minute, "a", "bare 1"},
		"at 30 minutes":   {func(app *pgxpool.Pool, t *testing.T) { logged(t, app, s1, 0, "first", "a") }, s1, 30 * time.Minute, "a", "first 1"},
		"past 30 minutes": {func(app *pgxpool.Pool, t *testing.T) { logged(t, app, s1, 0, "first", "a") }, s1, 30*time.Minute + time.Second, "a", ""},
		"a later search":  {func(app *pgxpool.Pool, t *testing.T) { logged(t, app, s1, time.Hour, "later", "a") }, s1, 45 * time.Minute, "a", ""},
	} {
		t.Run(name, func(t *testing.T) {
			app, ro := limitsDB(t)
			c.searches(app, t)
			opened(t, app, c.get, c.at, c.what)
			var got string
			if err := ro.QueryRow(context.Background(), `SELECT coalesce(s.query || ' ' || coalesce(g.rank, 0), '') FROM get_log g LEFT JOIN search_log s ON s.id = g.search_id`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("followed %q, want %q", got, c.want)
			}
		})
	}
}

func TestSearchLogSweepAndPurge(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	l := SearchLog{Pool: app}
	day := 24 * time.Hour
	a, b := who("demo-app", "agent", "s1"), who("demo-billing", "agent", "s1")
	for i := range 3 {
		logged(t, app, a, time.Duration(i)*time.Second, "old", "x")
	}
	opened(t, app, a, 5*time.Second, "x") // follows an old search
	opened(t, app, a, -2*time.Hour, "x")  // old, follows none
	logged(t, app, a, 10*day, "at the cutoff", "x")
	opened(t, app, a, 10*day+time.Second, "x")
	logged(t, app, b, 11*day, "other project", "x")
	opened(t, app, b, 11*day+time.Second, "x")
	var got []int64
	for {
		n, err := l.Sweep(ctx, slT0.Add(10*day), 2)
		if err != nil {
			t.Fatal(err)
		}
		if got = append(got, n); n < 2 {
			break
		}
	}
	// 3 searches (one get goes along), then the get on its own.
	if !reflect.DeepEqual(got, []int64{2, 2, 0}) {
		t.Errorf("batches %v, want [2 2 0]", got)
	}
	count := func() string {
		t.Helper()
		var s string
		if err := ro.QueryRow(ctx, `SELECT (SELECT count(*) FROM search_log) || ' ' || (SELECT count(*) FROM get_log)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if c := count(); c != "2 2" {
		t.Errorf("left %s searches and gets, want 2 2", c)
	}
	s, g, err := l.Purge(ctx, "demo-app")
	if err != nil || s != 1 || g != 1 || count() != "1 1" {
		t.Errorf("purged %d, %d (%v), left %s; want 1, 1, left 1 1", s, g, err, count())
	}
}

// ANALYZE samples whole values into pg_stats, which ultron_ro reads and no
// purge clears until the next ANALYZE.
func TestSearchLogLeavesNoSamplesInStatistics(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	w := who("demo-app", "agent", "s1")
	for i := range 40 {
		at := time.Duration(i) * time.Second
		logged(t, app, w, at, fmt.Sprintf("zebrafinch %d", i%4), "zebrafinch.md")
		opened(t, app, w, at, "zebrafinch.md")
	}
	if _, err := su.Exec(ctx, `ANALYZE search_log, get_log`); err != nil {
		t.Fatal(err)
	}
	if s, g, err := (SearchLog{Pool: app}).Purge(ctx, "demo-app"); err != nil || s != 40 || g != 40 {
		t.Fatalf("purged %d, %d, %v", s, g, err)
	}
	var columns string
	var tables int
	if err := ro.QueryRow(ctx, `SELECT coalesce(string_agg(tablename || '.' || attname, ' ' ORDER BY tablename, attname) FILTER (WHERE s::text LIKE '%zebrafinch%'
			OR attname IN ('query', 'query_key', 'result_ids', 'aside', 'what')), ''),
		count(DISTINCT tablename) FROM pg_stats s WHERE tablename IN ('search_log', 'get_log')`).Scan(&columns, &tables); err != nil {
		t.Fatal(err)
	}
	if columns != "" || tables != 2 {
		t.Errorf("statistics hold samples of %q (%d tables sampled, want 2)", columns, tables)
	}
}

func TestSearchLogPlans(t *testing.T) {
	_, app, su := itemDB(t)
	// 100 projects over two days: on an empty table every index costs the same.
	for _, q := range []string{
		`INSERT INTO search_log (at, project, caller, session, query, query_key, k, result_ids, result_classes, latency_ms)
			SELECT $1::timestamptz - make_interval(mins => i), 'demo-' || (i % 100), 'agent', 's' || (i % 7), 'q', 'q', 5, '{a}', '{doc}', 1 FROM generate_series(0, 2999) i`,
		`INSERT INTO get_log (at, project, caller, what, class, search_id, rank)
			SELECT at, project, caller, 'a', 'doc', id, 1 FROM search_log WHERE at <= $1 AND id % 2 = 0`,
	} {
		if _, err := su.Exec(context.Background(), q, slT0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := su.Exec(context.Background(), `ANALYZE search_log, get_log`); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		sql  string
		args []any
		want []string
	}{
		"get":        {addGetSQL, []any{slT0, "demo-1", "agent", "s1", "a", "doc", 1800.0}, []string{"search_log_project_idx"}},
		"sweep":      {sweepSearchSQL, []any{slT0.Add(-49 * time.Hour), 10}, []string{"search_log_at_idx", "search_log_pkey"}},
		"sweep gets": {sweepGetSQL, []any{slT0.Add(-49 * time.Hour), int64(10)}, []string{"get_log_at_idx", "get_log_pkey"}},
		"purge":      {purgeSearchSQL, []any{"demo-1"}, []string{"search_log_project_idx"}},
		"purge gets": {purgeGetSQL, []any{"demo-1"}, []string{"get_log_project_idx"}},
		"cascade":    {`DELETE FROM ONLY get_log WHERE $1::bigint OPERATOR(pg_catalog.=) search_id`, []any{int64(1)}, []string{"get_log_search_idx"}},
	} {
		wantPlan(t, app, name, c.sql, c.args, c.want...)
	}
}

// wantPlan: with sequential scans off, exactly the indexes in want are
// scanned, each under an Index Cond.
func wantPlan(t *testing.T, pool *pgxpool.Pool, name, sql string, args []any, want ...string) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+sql, args...)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		_, cond := indexScans(lines)
		exp := map[string]int{}
		for _, w := range want {
			exp[w]++
		}
		if !reflect.DeepEqual(cond, exp) || strings.Contains(fmt.Sprint(lines), "Seq Scan") {
			t.Errorf("%s: index conds %v, want %v\n%s", name, cond, exp, strings.Join(lines, "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}
