package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Embeddings writes chunk_embedding as ultron_app.
type Embeddings struct{ Pool *pgxpool.Pool }

// PendingEmbeddings lists chunks after id `after` with no vector under key.
func (p Embeddings) PendingEmbeddings(ctx context.Context, key string, after int64, limit int) ([]domain.EmbedChunk, error) {
	rows, err := p.Pool.Query(ctx, `SELECT c.id, d.title, c.heading, c.header, c.body
FROM chunk c JOIN doc d ON d.id = c.doc_id
WHERE c.id > $2 AND NOT EXISTS (SELECT 1 FROM chunk_embedding e WHERE e.model = $1 AND e.chunk_id = c.id)
ORDER BY c.id LIMIT $3`, key, after, limit)
	if err != nil {
		return nil, fmt.Errorf("pending embeddings: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.EmbedChunk, error) {
		var c domain.EmbedChunk
		return c, row.Scan(&c.ID, &c.Title, &c.Heading, &c.Header, &c.Body)
	})
}

// StoreEmbeddings writes vectors of one space. A vector of another
// dimension refuses the whole batch; a chunk deleted before the batch is
// skipped. One deleted by an upsert in flight fails the FK check after
// that upsert commits: the batch rolls back with ErrChunkGone.
func (p Embeddings) StoreEmbeddings(ctx context.Context, space domain.EmbedSpace, vs []domain.ChunkVector) error {
	if err := space.Valid(); err != nil {
		return err
	}
	b := &pgx.Batch{}
	for _, v := range vs {
		lit, err := vecLiteral(v.V, space.Dim)
		if err != nil {
			return fmt.Errorf("chunk %d: %w", v.ChunkID, err)
		}
		b.Queue(`INSERT INTO chunk_embedding (chunk_id, model, dim, v)
SELECT id, $2, $3, $4::halfvec FROM chunk WHERE id = $1
ON CONFLICT (chunk_id, model) DO UPDATE SET dim = EXCLUDED.dim, v = EXCLUDED.v`, v.ChunkID, space.Key(), space.Dim, lit)
	}
	if err := p.Pool.SendBatch(ctx, b).Close(); err != nil {
		if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "23503" { // foreign_key_violation
			return fmt.Errorf("store embeddings: %w", domain.ErrChunkGone)
		}
		return fmt.Errorf("store embeddings: %w", err)
	}
	return nil
}

// PruneEmbeddings deletes every vector outside the kept spaces.
func (p Embeddings) PruneEmbeddings(ctx context.Context, keep []string) (int64, error) {
	tag, err := p.Pool.Exec(ctx, `DELETE FROM chunk_embedding WHERE model <> ALL($1::text[])`, keep)
	if err != nil {
		return 0, fmt.Errorf("prune embeddings: %w", err)
	}
	return tag.RowsAffected(), nil
}

// EmbeddedShare counts the chunks that have a vector of the space, and all.
func (p Embeddings) EmbeddedShare(ctx context.Context, key string) (have, all int64, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM chunk_embedding WHERE model = $1), (SELECT count(*) FROM chunk)`, key).Scan(&have, &all)
	if err != nil {
		return 0, 0, fmt.Errorf("embedded share: %w", err)
	}
	return have, all, nil
}

// vecLiteral renders v as a pgvector literal, refusing another dimension
// and any value halfvec cannot hold.
func vecLiteral(v []float32, dim int) (string, error) {
	if len(v) != dim {
		return "", fmt.Errorf("%w: vector of %d, want %d", domain.ErrEmbedSpace, len(v), dim)
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if f := float64(x); math.IsNaN(f) || math.Abs(f) > 65504 {
			return "", fmt.Errorf("%w: value %d is not a finite half float", domain.ErrEmbedSpace, i)
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String(), nil
}

// vectorSQL: $1 space key, $2 dim, $3 query vector, $4 scopes, $5 add every
// shared:* scope, $6 keep superseded sections, $7 limit (sections), $8 the
// readable roots (rootKeys). Exact
// scan, cosine distance; a section is its nearest piece. The distance runs
// on vector, never on halfvec: every halfvec distance operator of the
// pinned pgvector image dies with SIGILL on Apple Silicon's Linux VM and
// takes the whole server into crash recovery. Storage and the cast are safe.
const vectorSQL = `SELECT path, slug, scope, part, tokens, score, cid, status, heading FROM (
	SELECT DISTINCT ON (c.doc_id, c.slug) d.path, c.slug, d.scope, c.part, c.tokens,
		1 - (e.v::vector <=> $3::vector) AS score, c.id AS cid, c.status, c.ord, c.heading
	FROM chunk_embedding e JOIN chunk c ON c.id = e.chunk_id JOIN doc d ON d.id = c.doc_id
	WHERE e.model = $1 AND e.dim = $2
		AND (d.scope = ANY($4::text[]) OR $5::bool AND starts_with(d.scope, 'shared:'))
		AND ($6::bool OR c.status NOT IN ('superseded', 'quarantined'))
		AND ($8::text[] IS NULL OR split_part(d.path, '/', 1) || ' ' || d.scope = ANY($8::text[]))
	ORDER BY c.doc_id, c.slug, e.v::vector <=> $3::vector, c.ord
) s
ORDER BY score DESC, path, ord
LIMIT $7`

// SearchVector is the vector leg's read. It refuses (ErrEmbedSpace) a query
// vector of another dimension, a space whose stored rows disagree on the
// dimension, and a store with no vector of this space (only other spaces,
// or the first pass not done): ranking nothing silently would look like a
// miss, so the search says degraded instead.
func (r Reader) SearchVector(ctx context.Context, q domain.VectorQuery) ([]domain.LexicalHit, error) {
	if err := q.Space.Valid(); err != nil {
		return nil, err
	}
	lit, err := vecLiteral(q.Vec, q.Space.Dim)
	if err != nil {
		return nil, err
	}
	var ok, badDim, other int
	err = r.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE model = $1 AND dim = $2),
	count(*) FILTER (WHERE model = $1 AND dim <> $2), count(*) FILTER (WHERE model <> $1)
FROM chunk_embedding`, q.Space.Key(), q.Space.Dim).Scan(&ok, &badDim, &other)
	switch {
	case err != nil:
		return nil, fmt.Errorf("vector guard: %w", err)
	case badDim > 0:
		return nil, fmt.Errorf("%w: %d stored vectors of this model are not %d wide", domain.ErrEmbedSpace, badDim, q.Space.Dim)
	case ok == 0 && other > 0:
		return nil, fmt.Errorf("%w: the store holds only other models (%d vectors); re-embed", domain.ErrEmbedSpace, other)
	case ok == 0:
		return nil, fmt.Errorf("%w: no vectors in this space yet (the first embed pass has not run)", domain.ErrEmbedSpace)
	}
	rows, err := r.Pool.Query(ctx, vectorSQL, q.Space.Key(), q.Space.Dim, lit, q.Scopes, q.Shared, q.Superseded, q.Limit, rootKeys(q.Roots))
	if err != nil {
		return nil, fmt.Errorf("vector: %w", err)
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
