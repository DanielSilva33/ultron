package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// memorySearchSQL: $1 query text, $2 exact scopes, $3 add every shared:*
// scope, $4 add superseded and retired, $5 limit, $6 words that say nothing.
// An OR of the query's stems, quoted, as in lexicalSQL. Quarantined, proposed
// and rejected memories are never searchable. The last four columns count
// telling words: the query's, those the row holds, those its title holds, and
// whether the query holds the whole title (of two or more).
var memorySearchSQL = `WITH q AS (
	SELECT string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''', ' | ' ORDER BY lexeme)::tsquery AS tq,
		array_agg(lexeme) AS words
	FROM unnest(to_tsvector('english'::regconfig, $1))
), w AS MATERIALIZED (` + tellingWords("$1") + `
), found AS MATERIALIZED (
	SELECT m.*, ts_rank_cd(m.tsv, (SELECT tq FROM q), 1) AS rank
	FROM memory m
	WHERE m.tsv @@ (SELECT tq FROM q)
		AND (m.scope = ANY($2::text[]) OR $3::bool AND starts_with(m.scope, 'shared:'))
		AND m.tier <> 'quarantined'
		AND (m.status = 'active' AND m.valid_to IS NULL OR $4::bool AND m.status IN ('superseded', 'retired'))
	ORDER BY rank DESC, m.id
	LIMIT $5
)
SELECT m.id, m.kind, m.scope, m.title, m.body, m.tier, m.status,
	CASE WHEN 'harvester' IN (m.origin, m.claimed_origin) THEN 'harvested' ELSE coalesce(m.source_item, m.source_ref, '') END,
	m.recorded_at, m.pinned, m.stale_suspect,
	(SELECT count(*) FROM w), (SELECT count(*) FROM w WHERE stems <@ tsvector_to_array(m.tsv)),
	(SELECT count(*) FROM w WHERE stems <@ tsvector_to_array(ts_filter(m.tsv, '{a}'))),
	(SELECT count(*) > 1 AND bool_and(stems <@ (SELECT words FROM q)) FROM (` + tellingWords("m.title") + `) t)
FROM found m
ORDER BY m.rank DESC, m.id`

// tellingWords selects the words of a text that say something, one row of
// stems each: no stop word of either language nor a word of $6. A word is what
// stands between spaces, so "rate-limit" is one, told by its parts, and one
// that a longer word of the text holds is not counted beside it. No ts_parse
// and no regexp_split_to_table: planned at 1000 rows each, they had every
// search compiled by the JIT (11 ms became 370).
func tellingWords(text string) string {
	return `
	WITH s AS (
		SELECT array_agg(e.lexeme ORDER BY e.lexeme) AS stems
		FROM unnest(regexp_split_to_array(` + text + `, '\s+')) WITH ORDINALITY AS t(word, n), unnest(to_tsvector('english'::regconfig, t.word)) e
		WHERE e.lexeme !~ '^[^/.@:]+-[^/.@:]+$' -- the compound whole
			AND to_tsvector('portuguese'::regconfig, t.word) <> ''::tsvector
			AND e.lexeme NOT IN (SELECT lexeme FROM unnest(to_tsvector('english'::regconfig, $6)))
		GROUP BY t.n
	)
	SELECT DISTINCT stems FROM s WHERE NOT EXISTS (SELECT 1 FROM s l WHERE s.stems <@ l.stems AND s.stems <> l.stems)`
}

// SearchMemory runs the memory leg: best first.
func (r Reader) SearchMemory(ctx context.Context, q domain.MemoryQuery) ([]domain.SearchHit, error) {
	rows, err := r.Pool.Query(ctx, memorySearchSQL, q.Text, q.Scopes, q.Shared, q.Stale, q.Limit, sayNothing(q.Scopes))
	if err != nil {
		return nil, fmt.Errorf("memory search: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.SearchHit, error) {
		var h domain.SearchHit
		err := row.Scan(&h.ID, &h.Kind, &h.Scope, &h.Title, &h.Body, &h.Tier, &h.Status, &h.Source, &h.Date, &h.Pinned, &h.Suspect,
			&h.Asked, &h.Held, &h.InTitle, &h.Titled)
		return h, err
	})
}

// sayNothing is the stop words and the names of the projects asked: many of a
// project's memories hold its name.
func sayNothing(scopes []string) string {
	words := domain.StopWordsPT
	for _, s := range scopes {
		if name, ok := strings.CutPrefix(s, "project:"); ok {
			words += " " + name
		}
	}
	return words
}

// DocSnippets reads what the given pieces show in a result line; body is
// cut to max characters.
func (r Reader) DocSnippets(ctx context.Context, ids []int64, max int) (map[int64]domain.DocSnippet, error) {
	rows, err := r.Pool.Query(ctx, `SELECT c.id, d.title, c.heading, left(c.body, $2), coalesce(d.git_sha, ''), d.indexed_at
FROM chunk c JOIN doc d ON d.id = c.doc_id WHERE c.id = ANY($1::bigint[])`, ids, max)
	if err != nil {
		return nil, fmt.Errorf("doc snippets: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]domain.DocSnippet, len(ids))
	for rows.Next() {
		var (
			id int64
			s  domain.DocSnippet
		)
		if err := rows.Scan(&id, &s.Title, &s.Heading, &s.Body, &s.GitSHA, &s.IndexedAt); err != nil {
			return nil, err
		}
		out[id] = s
	}
	return out, rows.Err()
}

// DocSection reads one section, its pieces joined in order (they were cut
// at blank lines) and cut to max characters. slug nil is the text before the first heading.
func (r Reader) DocSection(ctx context.Context, path string, slug *string, max int) (s domain.DocSection, ok bool, err error) {
	err = r.Pool.QueryRow(ctx, `SELECT scope, title, heading, status, git_sha, indexed_at, left(body, $3), char_length(body) > $3
FROM (
	SELECT d.scope, d.title, min(c.heading) AS heading, min(c.status) AS status, coalesce(d.git_sha, '') AS git_sha,
		d.indexed_at, string_agg(c.body, E'\n\n' ORDER BY c.part) AS body
	FROM doc d JOIN chunk c ON c.doc_id = d.id
	WHERE d.path = $1 AND c.slug IS NOT DISTINCT FROM $2
	GROUP BY d.id
) s`, path, slug, max).Scan(&s.Scope, &s.Title, &s.Heading, &s.Status, &s.GitSHA, &s.IndexedAt, &s.Body, &s.Truncated)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

// MemoryContradicted names the active memories of the scopes that contradict
// one, newest first.
func (r Reader) MemoryContradicted(ctx context.Context, id string, scopes []string) ([]domain.Contradiction, error) {
	rows, err := r.Pool.Query(ctx, `SELECT m.id, 'harvester' IN (m.origin, coalesce(m.claimed_origin, '')), m.tier FROM memory_link l JOIN memory m ON m.id = l.from_id
WHERE l.to_id = $1 AND l.kind = 'contradicts' AND m.status = 'active' AND (m.scope = ANY($2) OR m.scope LIKE 'shared:%') ORDER BY m.seq DESC LIMIT 10`, id, scopes)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]domain.Contradiction(nil), rows, pgx.RowToStructByPos[domain.Contradiction])
}

// MemoryStale reports the drift flag of one memory; false when it is gone.
func (r Reader) MemoryStale(ctx context.Context, id string) (stale bool, err error) {
	err = r.Pool.QueryRow(ctx, `SELECT stale_suspect FROM memory WHERE id = $1`, id).Scan(&stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return stale, err
}
