package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

const weekSQL = `SELECT d.held, d.changed, q.n, t.held, t.quarantined FROM
	(SELECT count(*) AS held, count(*) FILTER (WHERE indexed_at >= $2) AS changed FROM doc
		WHERE chunks > 0 AND ($1 = '' OR scope = 'project:' || $1) AND ($3::text[] IS NULL OR split_part(path, '/', 1) || ' ' || scope = ANY($3::text[]))) d,
	(SELECT count(*) AS n FROM chunk c JOIN doc x ON x.id = c.doc_id
		WHERE c.status = 'quarantined' AND ($1 = '' OR x.scope = 'project:' || $1)
			AND ($3::text[] IS NULL OR split_part(x.path, '/', 1) || ' ' || x.scope = ANY($3::text[]))) q,
	(SELECT count(*) AS held, count(*) FILTER (WHERE status = 'quarantined') AS quarantined FROM turn
		WHERE ts >= $2 AND ($1 = '' OR project = $1)) t`

// weekTokensSQL reads usage by run, as the board does. A run counts for its
// item's project; one whose item has no row, for its own.
const weekTokensSQL = `SELECT coalesce(i.class, ''), i.id IS NULL, sum(u.tokens)::bigint AS tokens
	FROM agent_run r LEFT JOIN item i ON i.id = r.item_id CROSS JOIN LATERAL (
		SELECT sum(x.input_tokens + x.output_tokens + x.cache_read_tokens + x.cache_creation_tokens) AS tokens FROM (
			SELECT s.input_tokens, s.output_tokens, s.cache_read_tokens, s.cache_creation_tokens
			FROM api_usage s WHERE r.kind = 'subagent' AND s.agent_id = r.id
			UNION ALL
			SELECT m.input_tokens, m.output_tokens, m.cache_read_tokens, m.cache_creation_tokens
			FROM api_usage m WHERE r.kind = 'main' AND m.session_id = r.session_id AND m.agent_id IS NULL
		) x
	) u
	WHERE r.started_at >= $2 AND coalesce(r.item_id, r.item_ref) IS NOT NULL
		AND ($1 = '' OR coalesce(i.project, lower(r.project_slug)) = $1) AND NOT ` + orchestrates + `
	GROUP BY 1, 2 HAVING sum(u.tokens) > 0 ORDER BY 3 DESC, 1, 2`

// WeekReport counts what one project, or every one, holds and took in. A doc
// of a root that was switched off stays stored until its purge, and no search
// returns it.
func (r Reader) WeekReport(ctx context.Context, project string, since time.Time, roots domain.DocRoots) (w api.WeekReport, err error) {
	if err = r.Pool.QueryRow(ctx, weekSQL, project, since, rootKeys(roots)).Scan(&w.Docs, &w.DocsChanged, &w.QuarantinedSections, &w.Turns, &w.QuarantinedTurns); err != nil {
		return w, err
	}
	rows, err := r.Pool.Query(ctx, weekTokensSQL, project, since)
	if err != nil {
		return w, err
	}
	w.Tokens, err = pgx.CollectRows(rows, pgx.RowToStructByPos[api.ClassTokens])
	return w, err
}

// probePicksSQL takes one section per doc. A title without a letter or digit
// has no words to search by.
const probePicksSQL = `SELECT id, title, scope FROM (SELECT id, title, scope FROM (
		SELECT DISTINCT ON (d.id) CASE WHEN c.slug IS NULL THEN d.path ELSE d.path || '#' || c.slug END AS id,
			CASE WHEN c.heading IN ('', d.title) THEN d.title ELSE d.title || ' ' || c.heading END AS title, d.scope
		FROM doc d JOIN chunk c ON c.doc_id = d.id
		WHERE d.indexed_at >= $2 AND d.indexed_at < $3 AND c.status = 'active' AND c.part = 0 AND ($1 = '' OR d.scope = 'project:' || $1)
			AND ($4::text[] IS NULL OR split_part(d.path, '/', 1) || ' ' || d.scope = ANY($4::text[]))
		ORDER BY d.id, md5($5 || c.ord)) t WHERE title ~ '[[:alnum:]]'
	UNION ALL
	SELECT id, title, scope FROM memory
		WHERE status = 'active' AND recorded_at >= $2 AND recorded_at < $3 AND title ~ '[[:alnum:]]' AND ($1 = '' OR scope = 'project:' || $1)
	) p ORDER BY md5($5 || id), id LIMIT $6`

// ProbePicks picks pieces by the hash of the day and the id.
func (r Reader) ProbePicks(ctx context.Context, project string, from, to time.Time, roots domain.DocRoots, n int) ([]domain.ProbePick, error) {
	rows, err := r.Pool.Query(ctx, probePicksSQL, project, from, to, rootKeys(roots), from.Format(time.DateOnly), n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.ProbePick])
}

// harvestSQL calls a project logged when the log holds a search of it; a
// shared or global row is read from any project.
const harvestSQL = `WITH m AS MATERIALIZED (SELECT id, scope, status, recorded_at, tags FROM memory WHERE origin = 'harvester' AND ($1 = '' OR scope = 'project:' || $1)),
	unlogged AS MATERIALIZED (SELECT scope FROM (SELECT DISTINCT scope FROM m WHERE recorded_at < $4 AND scope LIKE 'project:%') s
		WHERE NOT EXISTS (SELECT 1 FROM search_log l WHERE l.project = substr(s.scope, 9))),
	h AS MATERIALIZED (SELECT m.*, m.recorded_at < $4 AS aged, m.scope IN (SELECT scope FROM unlogged) AS unlogged FROM m)
	SELECT count(*), count(*) FILTER (WHERE recorded_at >= $2), count(*) FILTER (WHERE recorded_at >= $2 AND 'proven' = ANY(tags)),
		(SELECT count(*) FROM (SELECT 1 FROM h WHERE recorded_at >= $3::timestamptz - interval '3 days' AND recorded_at < $3
			GROUP BY (recorded_at AT TIME ZONE 'UTC')::date HAVING count(*) > $5) o),
		count(*) FILTER (WHERE status = 'retired' AND recorded_at >= $2),
		count(*) FILTER (WHERE aged AND NOT unlogged),
		count(*) FILTER (WHERE aged AND unlogged),
		count(*) FILTER (WHERE aged AND NOT unlogged AND EXISTS (SELECT 1 FROM get_log g WHERE g.what = h.id))
	FROM h`

// Harvest counts the harvester's rows for the kill rules.
func (r Reader) Harvest(ctx context.Context, project string, since, now time.Time) (h api.Harvest, err error) {
	err = r.Pool.QueryRow(ctx, harvestSQL, project, since, now.UTC().Truncate(24*time.Hour), now.AddDate(0, 0, -28), api.HarvestBudget).
		Scan(&h.Rows, &h.Week, &h.Proven, &h.OverDays, &h.Retracted, &h.Aged, &h.Unlogged, &h.Used)
	return h, err
}

// HarvestLint reads what the authority lint refused and what it now reads.
func (r Reader) HarvestLint(ctx context.Context, project string, since time.Time) (refused int, ever bool, texts []string, err error) {
	err = r.Pool.QueryRow(ctx, `SELECT coalesce(sum((dropped ->> 'authority')::int) FILTER (WHERE at >= $2), 0), count(*) > 0
		FROM harvest_batch WHERE $1 = '' OR project = $1`, project, since).Scan(&refused, &ever)
	if err != nil {
		return 0, false, nil, err
	}
	rows, err := r.Pool.Query(ctx, `SELECT concat_ws(E'\n', title, body, evidence) FROM memory
		WHERE origin = 'harvester' AND status = 'active' AND ($1 = '' OR scope = 'project:' || $1)`, project)
	if err != nil {
		return 0, false, nil, err
	}
	texts, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return refused, ever, texts, err
}

// MemoryTexts reads the rows a secret rescan covers.
func (r Reader) MemoryTexts(ctx context.Context, project string) ([]domain.RescanText, error) {
	rows, err := r.Pool.Query(ctx, `SELECT id, concat_ws(E'\n', title, body, evidence) FROM memory
		WHERE status IN ('active', 'proposed') AND ($1 = '' OR scope = 'project:' || $1) ORDER BY id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.RescanText])
}
