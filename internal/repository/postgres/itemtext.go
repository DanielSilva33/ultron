package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// lastAnswer is the operator's newest answer on item i.
const lastAnswer = `LEFT JOIN LATERAL (SELECT e.data->>'answer' AS answer, e.at, e.seq FROM item_event e
	WHERE e.item_id = i.id AND e.op = 'unblock' AND e.by = 'operator' AND e.data->>'answer' <> '' ORDER BY e.seq DESC LIMIT 1) a ON true`

// itsQuestion is what lastAnswer answers: the questions asked between the
// unblock before it and itself.
const itsQuestion = `coalesce((SELECT string_agg(b.data->>'reason', E'\n' ORDER BY b.seq) FROM item_event b
	WHERE b.item_id = i.id AND b.op = 'block' AND b.data->>'block_kind' = 'needs_input' AND b.seq < a.seq
		AND b.seq > coalesce((SELECT max(u.seq) FROM item_event u WHERE u.item_id = i.id AND u.op = 'unblock' AND u.seq < a.seq), 0)), '')`

const itemTextCols = `i.id, i.project, i.title, i.goal, i.context, i.accept, i.out_of_scope, coalesce(a.answer, '') AS answer,
	coalesce(a.at, i.updated_at) AS answered, i.state, i.origin_trust, i.updated_at`

// itemSearchSQL: $1 query text, $2 project, $3 ids the text names, $4 keep
// dropped items, $5 limit, $6 more stop words. An OR of the query's stems without the stop words
// of both languages (told by the word: its stem, "entr", is on no list), but an item has to hold half of them: these lines were
// not asked for. An answer that a later one replaced finds nothing.
const itemSearchSQL = `WITH w AS MATERIALIZED (
	SELECT ('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''')::tsquery AS tq
	FROM unnest(to_tsvector('english'::regconfig, $1))
	WHERE lexeme NOT IN (SELECT lexeme FROM unnest(to_tsvector('english'::regconfig, $6))
		UNION SELECT e.lexeme FROM ts_parse('default', $1) p, unnest(to_tsvector('english'::regconfig, p.token)) e
		WHERE to_tsvector('portuguese'::regconfig, p.token) = ''::tsvector)
), q AS (SELECT string_agg(tq::text, ' | ')::tsquery AS tq, count(*) AS n FROM w
), c AS MATERIALIZED (
	SELECT id FROM item WHERE tsv @@ (SELECT tq FROM q) AND project = $2
	UNION SELECT e.item_id FROM item_event e WHERE e.op = 'unblock' AND e.by = 'operator'
		AND to_tsvector('english'::regconfig, e.data->>'answer') @@ (SELECT tq FROM q)
	UNION SELECT unnest($3::text[])
), t AS MATERIALIZED (
	SELECT ` + itemTextCols + `, i.id = ANY($3::text[]) AS named,
		i.tsv || setweight(to_tsvector('english'::regconfig, coalesce(a.answer, '')), 'B') AS words
	FROM c JOIN item i USING (id) ` + lastAnswer + `
	WHERE i.project = $2 AND ($4::bool OR i.state <> 'dropped')
), r AS (
	SELECT t.*, (SELECT count(*) FROM w WHERE t.words @@ w.tq) AS held FROM t
)
SELECT id, project, title, goal, context, accept, out_of_scope, answer, answered, state, origin_trust, updated_at
FROM r WHERE named OR held > 0 AND held * 2 >= (SELECT n FROM q)
ORDER BY named DESC, held DESC, ts_rank_cd(words, (SELECT tq FROM q), 1) DESC, updated_at DESC, id
LIMIT $5`

func itemTextInto(t *domain.ItemText) []any {
	return []any{&t.ID, &t.Project, &t.Title, &t.Goal, &t.Context, &t.Accept, &t.OutOfScope, &t.Answer, &t.Answered, &t.State, &t.Trust, &t.Updated}
}

func scanItemText(row pgx.CollectableRow) (t domain.ItemText, err error) {
	err = row.Scan(itemTextInto(&t)...)
	return t, err
}

// SearchItems runs the item leg: named ids first, then best first.
func (r Reader) SearchItems(ctx context.Context, q domain.ItemQuery) ([]domain.ItemText, error) {
	ids := q.IDs
	if ids == nil {
		ids = []string{}
	}
	rows, err := r.Pool.Query(ctx, itemSearchSQL, q.Text, q.Project, ids, q.Dropped, q.Limit, domain.StopWordsPT)
	if err != nil {
		return nil, fmt.Errorf("item search: %w", err)
	}
	return pgx.CollectRows(rows, scanItemText)
}

// ItemText reads one item of a project; an item of another is not there.
func (r Reader) ItemText(ctx context.Context, project, id string) (domain.ItemText, bool, error) {
	rows, err := r.Pool.Query(ctx, `SELECT `+itemTextCols+`, `+itsQuestion+` FROM item i `+lastAnswer+` WHERE i.id = $1 AND i.project = $2`, id, project)
	if err != nil {
		return domain.ItemText{}, false, fmt.Errorf("item text: %w", err)
	}
	t, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (t domain.ItemText, err error) {
		err = row.Scan(append(itemTextInto(&t), &t.Question)...)
		return t, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ItemText{}, false, nil
	}
	return t, err == nil, err
}
