package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// answerSQL: $1 doc path, $2 every section of the doc, $3 the one slug
// (NULL is the text before the first heading), $4 query text, $5 identifier
// tokens, $6 embedding space key. One row per section. A piece's terms are
// the query lexemes it holds, of either vector; frequent ones count too,
// since the question is where the words sit, not what they score.
const answerSQL = `WITH ql AS (
	SELECT coalesce((SELECT array_agg(lexeme) FROM unnest(to_tsvector('english'::regconfig, $4))), '{}') AS en,
		$5::text[] AS id
), piece AS (
	SELECT c.slug, c.status, d.scope,
		ARRAY(SELECT 'e:' || u.lexeme FROM unnest(c.tsv_en) u WHERE u.lexeme = ANY ((SELECT en FROM ql)::text[]))
		|| ARRAY(SELECT 'i:' || u.lexeme FROM unnest(c.tsv_ident) u WHERE u.lexeme = ANY ((SELECT id FROM ql)::text[])) AS terms,
		EXISTS (SELECT 1 FROM chunk_embedding e WHERE e.chunk_id = c.id AND e.model = $6) AS embedded
	FROM chunk c JOIN doc d ON d.id = c.doc_id
	WHERE d.path = $1 AND ($2::bool OR c.slug IS NOT DISTINCT FROM $3)
)
SELECT min(scope), min(status), count(*), max(cardinality(terms)),
	(SELECT count(DISTINCT t) FROM piece o, unnest(o.terms) t WHERE o.slug IS NOT DISTINCT FROM p.slug),
	count(*) FILTER (WHERE embedded)
FROM piece p GROUP BY slug ORDER BY slug NULLS FIRST`

// AnswerSections reads how the index holds the sections a golden label
// names: the eval's miss analysis asks it why an answer was not returned.
// No row: the label is in no chunk.
func (r Reader) AnswerSections(ctx context.Context, q domain.AnswerQuery) ([]domain.AnswerSection, error) {
	idents := q.Idents
	if idents == nil {
		idents = []string{}
	}
	rows, err := r.Pool.Query(ctx, answerSQL, q.Path, q.WholeDoc, q.Slug, q.Text, idents, q.Space)
	if err != nil {
		return nil, fmt.Errorf("answer sections: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AnswerSection, error) {
		var s domain.AnswerSection
		return s, row.Scan(&s.Scope, &s.Status, &s.Pieces, &s.BestTerms, &s.Terms, &s.Embedded)
	})
}
