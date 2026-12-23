package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Docs writes the doc index as ultron_app.
type Docs struct{ Pool *pgxpool.Pool }

// docLockKey serializes doc upserts, so lexeme_stat moves under one writer
// at a time and two upserts never deadlock on shared lexemes.
const docLockKey = 0x756c7472_6f6e6463 // "ultrondc"

// docStats counts, per vector, the chunks of one doc holding each lexeme;
// unnest(tsvector) yields each lexeme once per chunk.
const docStats = `SELECT 'en' AS field, u.lexeme, count(*)::int AS n
	FROM chunk c, unnest(c.tsv_en) u WHERE c.doc_id = $1 GROUP BY u.lexeme
UNION ALL
SELECT 'ident', u.lexeme, count(*)::int
	FROM chunk c, unnest(c.tsv_ident) u WHERE c.doc_id = $1 GROUP BY u.lexeme`

const (
	subtractStats = `WITH old AS (` + docStats + `),
gone AS (DELETE FROM lexeme_stat s USING old
	WHERE s.field = old.field AND s.lexeme = old.lexeme AND s.ndoc <= old.n)
UPDATE lexeme_stat s SET ndoc = s.ndoc - old.n FROM old
WHERE s.field = old.field AND s.lexeme = old.lexeme AND s.ndoc > old.n`

	addStats = `INSERT INTO lexeme_stat (field, lexeme, ndoc) ` + docStats + `
ON CONFLICT (field, lexeme) DO UPDATE SET ndoc = lexeme_stat.ndoc + EXCLUDED.ndoc`

	// insertChunk: the field lengths are positions per weight of the vector
	// itself, so BM25 normalises by what Postgres indexed (stop words out).
	insertChunk = `INSERT INTO chunk (doc_id, ord, slug, heading, body, tokens, tsv_en, tsv_ident, part, header, status,
	len_a, len_b, len_d)
SELECT $1::bigint, $2::int, $3::text, $4::text, $5::text, $6::int, v.tsv, array_to_tsvector($8::text[]), $9::int, $10::text,
	$11::text, l.a, l.b, l.d
FROM (SELECT setweight(to_tsvector('english'::regconfig, $7::text), 'A')
	|| setweight(to_tsvector('english'::regconfig, $4::text), 'B')
	|| setweight(to_tsvector('english'::regconfig, $5::text), 'D') AS tsv) v,
LATERAL (SELECT count(*) FILTER (WHERE w = 'A')::int AS a, count(*) FILTER (WHERE w = 'B')::int AS b,
	count(*) FILTER (WHERE w = 'D')::int AS d
	FROM unnest(v.tsv) u, unnest(u.weights) w) l`

	docLengths = `UPDATE doc d SET len_a = s.a, len_b = s.b, len_d = s.d
FROM (SELECT coalesce(sum(len_a), 0) AS a, coalesce(sum(len_b), 0) AS b, coalesce(sum(len_d), 0) AS d
	FROM chunk WHERE doc_id = $1) s
WHERE d.id = $1`
)

// UpsertDoc replaces a doc's chunks and moves lexeme_stat by the difference,
// in one transaction. Same hash, scope and title is unchanged: only a new
// git sha is recorded.
func (p Docs) UpsertDoc(ctx context.Context, d domain.Doc) (domain.DocStatus, error) {
	var status domain.DocStatus
	gitSHA := nullable(d.GitSHA)
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(docLockKey)); err != nil {
			return fmt.Errorf("doc lock: %w", err)
		}
		var (
			id           int64
			hash         []byte
			scope, title string
		)
		err := tx.QueryRow(ctx, `SELECT id, content_hash, scope, title FROM doc WHERE path = $1`, d.Path).
			Scan(&id, &hash, &scope, &title)
		switch {
		case err == pgx.ErrNoRows:
			status = domain.DocCreated
			err = tx.QueryRow(ctx, `INSERT INTO doc (path, scope, title, summary, content_hash, git_sha, chunks)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, d.Path, d.Scope, d.Title, d.Summary, d.Hash[:], gitSHA, len(d.Chunks)).Scan(&id)
			if err != nil {
				return fmt.Errorf("doc: %w", err)
			}
		case err != nil:
			return fmt.Errorf("doc: %w", err)
		case bytes.Equal(hash, d.Hash[:]) && scope == d.Scope && title == d.Title:
			status = domain.DocUnchanged
			_, err := tx.Exec(ctx, `UPDATE doc SET git_sha = $2 WHERE id = $1 AND git_sha IS DISTINCT FROM $2`, id, gitSHA)
			return err
		default:
			status = domain.DocUpdated
			if _, err := tx.Exec(ctx, subtractStats, id); err != nil {
				return fmt.Errorf("lexeme_stat: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM chunk WHERE doc_id = $1`, id); err != nil {
				return fmt.Errorf("chunk: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE doc SET scope = $2, title = $3, summary = $4, content_hash = $5, git_sha = $6,
	chunks = $7, indexed_at = now() WHERE id = $1`, id, d.Scope, d.Title, d.Summary, d.Hash[:], gitSHA, len(d.Chunks)); err != nil {
				return fmt.Errorf("doc: %w", err)
			}
		}
		b := &pgx.Batch{}
		for _, c := range d.Chunks {
			var slug *string
			if c.Heading {
				slug = &c.Slug
			}
			idents := c.Idents
			if idents == nil {
				idents = []string{}
			}
			status := c.Status
			if status == "" {
				status = domain.DocActive
			}
			b.Queue(insertChunk, id, c.Ord, slug, c.Path, c.Body, c.Tokens, titleText(d), idents, c.Part, c.Header, status)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("chunk: %w", err)
		}
		if _, err := tx.Exec(ctx, addStats, id); err != nil {
			return fmt.Errorf("lexeme_stat: %w", err)
		}
		if _, err := tx.Exec(ctx, docLengths, id); err != nil {
			return fmt.Errorf("doc lengths: %w", err)
		}
		return nil
	})
	return status, err
}

// tombHash marks an emptied doc. No DocHash equals it (those hash a version
// prefix), so the same file coming back is an update.
var tombHash = sha256.Sum256(nil)

// ListDocs returns the docs under a root that still hold chunks.
func (p Docs) ListDocs(ctx context.Context, root string) ([]domain.DocRef, error) {
	rows, err := p.Pool.Query(ctx, `SELECT path, scope, encode(content_hash, 'hex') FROM doc
WHERE starts_with(path, $1) AND chunks > 0 ORDER BY path`, root+"/")
	if err != nil {
		return nil, fmt.Errorf("docs: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.DocRef])
}

// RemoveDocs empties the named docs of a root: chunks and their lexeme
// counts go, the doc row stays as a tombstone that keeps the path only
// (ultron_app has no DELETE on doc). It returns how many docs it emptied.
func (p Docs) RemoveDocs(ctx context.Context, root string, paths []string) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(docLockKey)); err != nil {
			return fmt.Errorf("doc lock: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT id FROM doc
WHERE path = ANY($2) AND starts_with(path, $1) AND chunks > 0 ORDER BY id`, root+"/", paths)
		if err != nil {
			return fmt.Errorf("docs: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("docs: %w", err)
		}
		for _, id := range ids {
			if _, err := tx.Exec(ctx, subtractStats, id); err != nil {
				return fmt.Errorf("lexeme_stat: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM chunk WHERE doc_id = $1`, id); err != nil {
				return fmt.Errorf("chunk: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE doc SET chunks = 0, content_hash = $2, title = '', summary = '', indexed_at = now() WHERE id = $1`,
				id, tombHash[:]); err != nil {
				return fmt.Errorf("doc: %w", err)
			}
			if _, err := tx.Exec(ctx, docLengths, id); err != nil {
				return fmt.Errorf("doc lengths: %w", err)
			}
		}
		n = len(ids)
		return nil
	})
	return n, err
}

// titleText is what weight A indexes: the title, then the summary.
func titleText(d domain.Doc) string {
	if d.Summary == "" {
		return d.Title
	}
	return d.Title + "\n" + d.Summary
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// RebuildLexemeStats recomputes lexeme_stat from every chunk. The upsert
// keeps it in step; this is the reference it is tested against and the
// repair verb if it ever drifts.
func (p Docs) RebuildLexemeStats(ctx context.Context) error {
	return pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(docLockKey)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM lexeme_stat`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO lexeme_stat (field, lexeme, ndoc)
SELECT 'en', u.lexeme, count(*) FROM chunk c, unnest(c.tsv_en) u GROUP BY u.lexeme
UNION ALL
SELECT 'ident', u.lexeme, count(*) FROM chunk c, unnest(c.tsv_ident) u GROUP BY u.lexeme`)
		return err
	})
}

const (
	// FrequentShare: a lexeme in more than this share of all chunks drops out
	// of an OR query, unless no other term of its vector
	// is in any chunk: on a tiny corpus every present lexeme is frequent.
	FrequentShare = 0.2
	// IdentWeight scores each matched identifier lexeme. The identifier
	// vector has no positions, so ts_rank_cd is 0 on it and ts_rank does not
	// count matches; a count does (DEMO-123 matches demo-123, demo and 123; DEMO-124
	// only demo). One match weighs about one english hit in a short chunk.
	IdentWeight = 0.1
	// SiblingWeight: a long section is several pieces, and the query ranks
	// sections. A section's english score is its best piece's plus this
	// share of its other pieces'; its identifier score is its best piece's,
	// since every piece repeats the path's identifiers. The hit is the best
	// piece.
	SiblingWeight = 0.25
)

// lexicalSQL: $1 query text, $2 identifier tokens, $3 scopes, $4 limit
// (sections), $5 frequent share, $6 identifier weight, $7 sibling weight,
// $8 add every shared:* scope, $9 keep superseded sections (a section's
// pieces share one status), $10 the readable roots (rootKeys). A root off
// the allowlist is dropped here, not after the LIMIT, or its rows would use
// up the slots of readable ones. Each vector is its own UNION arm so
// each keeps its GIN index; an OR across them, or with an IN (subquery),
// plans a seq scan. Lexemes are quoted into the tsquery, never parsed (the
// parser splits DEMO-123). The chunk total is sum(doc.chunks), not a count
// over chunk.
const lexicalCTEs = `WITH terms AS (
	SELECT 'en'::text AS field, lexeme FROM unnest(to_tsvector('english'::regconfig, $1))
	UNION
	SELECT 'ident', t FROM unnest($2::text[]) t
), marked AS (
	SELECT t.field, t.lexeme, coalesce(s.ndoc, 0) AS ndoc,
		coalesce(s.ndoc, 0) > $5::float8 * (SELECT coalesce(sum(chunks), 0) FROM doc) AS frequent
	FROM terms t LEFT JOIN lexeme_stat s ON s.field = t.field AND s.lexeme = t.lexeme
), q AS (
	SELECT field, array_agg(lexeme) AS lexemes, string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''', ' | '
		ORDER BY lexeme)::tsquery AS tq
	FROM marked m
	WHERE NOT frequent OR NOT EXISTS (SELECT 1 FROM marked o WHERE o.field = m.field AND NOT o.frequent AND o.ndoc > 0)
	GROUP BY field
), hit AS (
	SELECT id FROM chunk WHERE tsv_en @@ (SELECT tq FROM q WHERE field = 'en')
	UNION
	SELECT id FROM chunk WHERE tsv_ident @@ (SELECT tq FROM q WHERE field = 'ident')
), piece AS MATERIALIZED (
	SELECT c.id AS cid, c.status, c.doc_id, c.slug, c.heading, c.ord, c.part, c.tokens, d.path, d.scope,
		coalesce(ts_rank_cd(c.tsv_en, (SELECT tq FROM q WHERE field = 'en'), 1), 0) AS en,
		$6::float8 * (SELECT count(*) FROM unnest(c.tsv_ident) u
			WHERE u.lexeme = ANY ((SELECT lexemes FROM q WHERE field = 'ident')::text[])) AS id
	FROM hit JOIN chunk c ON c.id = hit.id JOIN doc d ON d.id = c.doc_id
	WHERE (d.scope = ANY($3::text[]) OR $8::bool AND starts_with(d.scope, 'shared:'))
		AND ($9::bool OR c.status NOT IN ('superseded', 'quarantined'))
		AND ($10::text[] IS NULL OR split_part(d.path, '/', 1) || ' ' || d.scope = ANY($10::text[]))
), section AS (
	SELECT path, slug, scope, min(ord) AS ord,
		max(en) + $7::float8 * (sum(en) - max(en)) + max(id) AS score,
		(array_agg(part ORDER BY en + id DESC, ord))[1] AS part,
		(array_agg(tokens ORDER BY en + id DESC, ord))[1] AS tokens,
		(array_agg(cid ORDER BY en + id DESC, ord))[1] AS cid, min(status) AS status, array_agg(cid) AS cids,
		min(heading) AS heading
	FROM piece GROUP BY doc_id, path, slug, scope
)`

const lexicalSQL = lexicalCTEs + `
SELECT path, slug, scope, part, tokens, score, cid, status, heading FROM section
ORDER BY score DESC, path, ord
LIMIT $4`

// rescoreSQL returns the matching pieces of step 1's top $4 sections with
// what BM25 needs, all read in one snapshot: the corpus chunk count and
// field length totals, each piece's field lengths, and per query lexeme it
// holds (every query lexeme, the frequent ones included: IDF weighs them)
// its chunk count and, for english, its positions per weight. Only the
// candidates are unnested: cand is materialized so the planner cannot
// score every hit first.
const rescoreSQL = lexicalCTEs + `, cand AS MATERIALIZED (
	SELECT unnest(cids) AS cid FROM (SELECT cids FROM section ORDER BY score DESC, path, ord LIMIT $4) t
), ql AS (
	SELECT coalesce(array_agg(lexeme) FILTER (WHERE field = 'en'), '{}') AS en,
		coalesce(array_agg(ndoc) FILTER (WHERE field = 'en'), '{}') AS en_n,
		coalesce(array_agg(lexeme) FILTER (WHERE field = 'ident'), '{}') AS id,
		coalesce(array_agg(ndoc) FILTER (WHERE field = 'ident'), '{}') AS id_n
	FROM marked
), corpus AS (
	SELECT coalesce(sum(chunks), 0)::float8 AS n, coalesce(sum(len_a), 0)::float8 AS a,
		coalesce(sum(len_b), 0)::float8 AS b, coalesce(sum(len_d), 0)::float8 AS d
	FROM doc
)
SELECT c.id, c.doc_id, d.path, c.slug, d.scope, c.ord, c.part, c.tokens, c.status, c.len_a, c.len_b, c.len_d,
	k.n, k.a, k.b, k.d, e.ndoc, e.tf_a, e.tf_b, e.tf_d, i.ndoc, c.heading
FROM cand JOIN chunk c ON c.id = cand.cid JOIN doc d ON d.id = c.doc_id CROSS JOIN corpus k CROSS JOIN ql
CROSS JOIN LATERAL (
	SELECT coalesce(array_agg(ql.en_n[array_position(ql.en, u.lexeme)]), '{}') AS ndoc,
		coalesce(array_agg(cardinality(array_positions(u.weights, 'A'))), '{}') AS tf_a,
		coalesce(array_agg(cardinality(array_positions(u.weights, 'B'))), '{}') AS tf_b,
		coalesce(array_agg(cardinality(array_positions(u.weights, 'D'))), '{}') AS tf_d
	FROM unnest(c.tsv_en) u WHERE u.lexeme = ANY (ql.en)
) e
CROSS JOIN LATERAL (
	SELECT coalesce(array_agg(ql.id_n[array_position(ql.id, u.lexeme)]), '{}') AS ndoc
	FROM unnest(c.tsv_ident) u WHERE u.lexeme = ANY (ql.id)
) i`

// rootKeys is the allowlist as the SQL reads it, "root scope" each; nil (no
// allowlist given) filters nothing.
func rootKeys(roots domain.DocRoots) []string {
	if roots == nil {
		return nil
	}
	keys := make([]string, 0, len(roots))
	for name, r := range roots {
		keys = append(keys, name+" "+r.Scope)
	}
	return keys
}

// SearchLexical runs the OR query: one hit per section, best first. Step 1
// picks and ranks the candidates; q.BM25 rescores them instead.
func (r Reader) SearchLexical(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	idents := q.Idents
	if idents == nil {
		idents = []string{}
	}
	if q.BM25 {
		return r.rescore(ctx, q, idents)
	}
	rows, err := r.Pool.Query(ctx, lexicalSQL, q.Text, idents, q.Scopes, q.Limit, FrequentShare, IdentWeight, SiblingWeight,
		q.Shared, q.Superseded, rootKeys(q.Roots))
	if err != nil {
		return nil, fmt.Errorf("lexical: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.LexicalHit, error) {
		var h domain.LexicalHit
		var slug *string
		if err := row.Scan(&h.Path, &slug, &h.Scope, &h.Part, &h.Tokens, &h.Score, &h.ChunkID, &h.Status, &h.Title); err != nil {
			return h, err
		}
		if slug != nil {
			h.Heading, h.Slug = true, *slug
		}
		return h, nil
	})
}
