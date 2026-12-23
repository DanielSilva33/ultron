package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// SearchLog writes the search log as ultron_app.
type SearchLog struct{ Pool *pgxpool.Pool }

func (l SearchLog) AddSearch(ctx context.Context, e domain.SearchEntry) error {
	_, err := l.Pool.Exec(ctx, `INSERT INTO search_log
	(at, project, caller, session, degraded, query, flagged, query_key, k, result_ids, result_classes, latency_ms, aside)
	VALUES ($1, $2, $3, nullif($4, ''), nullif($5, ''), $6, $7, $8, $9, coalesce($10::text[], '{}'), coalesce($11::text[], '{}'), $12, $13)`,
		e.At, e.Project, e.Caller, e.Session, e.Degraded, e.Query, e.Flagged, e.Key, e.K, e.IDs, e.Classes,
		float64(e.Latency.Microseconds())/1000, e.Aside)
	return err
}

// followedSQL picks the search a get follows: the newest that listed the id,
// else the newest that showed it beside its results, else the newest. A caller with a session never takes a search of another
// one, nor of a caller without.
const followedSQL = `SELECT s.id, array_position(s.result_ids, $5) AS rank, coalesce($5 = ANY(s.aside), false) AS aside FROM search_log s
	WHERE s.project = $2 AND s.at <= $1 AND s.at >= $1 - make_interval(secs => $7)
	AND CASE WHEN $4 = '' THEN s.session IS NULL AND s.caller = $3 ELSE s.session = $4 END
	ORDER BY (array_position(s.result_ids, $5) IS NOT NULL) DESC, aside DESC, s.at DESC, s.id DESC LIMIT 1`

// An item that no search showed is not logged: it follows none.
const addGetSQL = `INSERT INTO get_log (at, project, caller, session, what, class, search_id, rank)
	SELECT $1::timestamptz, $2::text, $3::text, nullif($4::text, ''), $5::text, $6, f.id, f.rank
	FROM (SELECT) one LEFT JOIN LATERAL (` + followedSQL + `) f ON true
	WHERE $6 <> 'item' OR f.aside`

func (l SearchLog) AddGet(ctx context.Context, e domain.GetEntry) error {
	_, err := l.Pool.Exec(ctx, addGetSQL, e.At, e.Project, e.Caller, e.Session, e.What, e.Class, domain.SearchFollow.Seconds())
	return err
}

// Hit counts one use of a memory.
func (l SearchLog) Hit(ctx context.Context, memoryID string) error {
	return Memory{Pool: l.Pool}.Hit(ctx, memoryID)
}

const (
	sweepSearchSQL = `DELETE FROM search_log WHERE id = ANY(ARRAY(SELECT id FROM search_log WHERE at < $1 LIMIT $2))`
	sweepGetSQL    = `DELETE FROM get_log WHERE id = ANY(ARRAY(SELECT id FROM get_log WHERE at < $1 LIMIT $2))`
)

// Sweep deletes one batch of rows older than cutoff: searches with their
// gets, then the gets that follow no search. Fewer than limit means none is
// left.
func (l SearchLog) Sweep(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	tag, err := l.Pool.Exec(ctx, sweepSearchSQL, cutoff, limit)
	n := tag.RowsAffected()
	if err != nil || n >= int64(limit) {
		return n, err
	}
	tag, err = l.Pool.Exec(ctx, sweepGetSQL, cutoff, int64(limit)-n)
	return n + tag.RowsAffected(), err
}

const (
	purgeSearchSQL = `DELETE FROM search_log WHERE project = $1`
	purgeGetSQL    = `DELETE FROM get_log WHERE project = $1`
)

// Purge deletes every row of one project and returns how many searches and
// gets went. The gets go first, or the cascade would hide their count.
func (l SearchLog) Purge(ctx context.Context, project string) (searches, gets int64, err error) {
	tx, err := l.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	g, err := tx.Exec(ctx, purgeGetSQL, project)
	if err != nil {
		return 0, 0, err
	}
	s, err := tx.Exec(ctx, purgeSearchSQL, project)
	if err != nil {
		return 0, 0, err
	}
	return s.RowsAffected(), g.RowsAffected(), tx.Commit(ctx)
}

// inProject bounds a read by its parameters $1 (project) and $2 (since). Two
// texts, so a prepared plan never has to serve both.
func inProject(sql, project string) string {
	cond := "s.project = $1"
	if project == "" {
		cond = "$1 = ''"
	}
	return strings.Replace(sql, "@scope", cond+" AND s.at >= $2", 1)
}

// getsOf reads search s's gets with whether one is a verdict on the ranking:
// one of a ranked id, or of an id that did not stand beside the results.
const getsOf = `(SELECT *, rank IS NOT NULL OR what <> ALL (coalesce(s.aside, '{}')) AS verdict FROM get_log WHERE search_id = s.id) l`

const searchesSQL = `SELECT s.at, s.project, s.caller, coalesce(s.session, ''), coalesce(s.degraded, ''), s.query, s.flagged, s.k, s.latency_ms::float8,
	s.result_ids, s.result_classes, g.whats, g.ranks, g.ats,
	CASE WHEN g.verdict THEN 'opened' WHEN g.whats IS NOT NULL THEN 'aside' WHEN s.at <= $3 THEN 'missed' ELSE 'waiting' END
	FROM search_log s LEFT JOIN LATERAL (SELECT array_agg(what ORDER BY id) AS whats, array_agg(coalesce(rank, 0)::int ORDER BY id) AS ranks,
		array_agg(at ORDER BY id) AS ats, bool_or(verdict) AS verdict FROM ` + getsOf + `) g ON true
	WHERE @scope ORDER BY s.at DESC, s.id DESC LIMIT $4`

// Searches lists the newest searches first.
func (r Reader) Searches(ctx context.Context, q domain.SearchLogQuery) ([]api.LoggedSearch, error) {
	rows, err := r.Pool.Query(ctx, inProject(searchesSQL, q.Project), q.Project, q.Since, q.Settled, q.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (api.LoggedSearch, error) {
		s := api.LoggedSearch{Results: []api.LoggedResult{}, Opened: []api.LoggedGet{}}
		var ids, classes, whats []string
		var ranks []int
		var ats []time.Time
		err := row.Scan(&s.At, &s.Project, &s.Caller, &s.Session, &s.Degraded, &s.Query, &s.Flagged, &s.K, &s.LatencyMS, &ids, &classes, &whats, &ranks, &ats, &s.State)
		for i := range ids {
			s.Results = append(s.Results, api.LoggedResult{ID: ids[i], Class: classes[i]})
		}
		for i := range whats {
			s.Opened = append(s.Opened, api.LoggedGet{ID: whats[i], Rank: ranks[i], At: ats[i]})
		}
		return s, err
	})
}

// groupsSQL: a query with no letter or digit has an empty key and groups by
// its text.
const groupsSQL = `SELECT project, (array_agg(query ORDER BY at DESC, id DESC))[1], flagged, count(*), count(*) FILTER (WHERE gets = 0 AND at <= $3) AS missed, max(at) AS last,
	ARRAY(SELECT DISTINCT x FROM unnest(string_to_array(string_agg(array_to_string(whats, E'\n'), E'\n'), E'\n')) x ORDER BY x)
	FROM (SELECT s.*, coalesce(nullif(s.query_key, ''), s.query) AS key, g.whats, g.gets FROM search_log s
		LEFT JOIN LATERAL (SELECT array_agg(what) FILTER (WHERE verdict) AS whats, count(*) AS gets FROM ` + getsOf + `) g ON true WHERE @scope) t
	GROUP BY project, flagged, key HAVING NOT $4 OR count(*) FILTER (WHERE gets = 0 AND at <= $3) > 0
	ORDER BY missed DESC, last DESC, key LIMIT $5`

// SearchGroups groups near-equal queries, the most missed first.
func (r Reader) SearchGroups(ctx context.Context, q domain.SearchLogQuery) ([]api.SearchGroup, error) {
	rows, err := r.Pool.Query(ctx, inProject(groupsSQL, q.Project), q.Project, q.Since, q.Settled, q.MissedOnly, q.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (g api.SearchGroup, err error) {
		err = row.Scan(&g.Project, &g.Query, &g.Flagged, &g.Searches, &g.Missed, &g.Last, &g.Opened)
		return g, err
	})
}

const searchSummarySQL = `WITH s AS MATERIALIZED (SELECT s.at, g.n, g.verdicts, g.ranks FROM search_log s
		LEFT JOIN LATERAL (SELECT count(*) AS n, count(*) FILTER (WHERE verdict) AS verdicts, array_agg(rank) FILTER (WHERE rank IS NOT NULL) AS ranks FROM ` + getsOf + `) g ON true
		WHERE @scope)
	SELECT count(*), count(*) FILTER (WHERE verdicts > 0), count(*) FILTER (WHERE n = 0 AND at <= $3), count(*) FILTER (WHERE n > 0 AND verdicts = 0),
	(SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY r) FROM s, unnest(s.ranks) r) FROM s`

// SearchSummary counts the searches and what became of them.
func (r Reader) SearchSummary(ctx context.Context, q domain.SearchLogQuery) (s api.SearchSummary, err error) {
	err = r.Pool.QueryRow(ctx, inProject(searchSummarySQL, q.Project), q.Project, q.Since, q.Settled).Scan(&s.Searches, &s.Opened, &s.Missed, &s.Aside, &s.MedianRank)
	return s, err
}
