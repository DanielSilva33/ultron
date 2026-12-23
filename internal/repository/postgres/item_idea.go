package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// ideaFacts mirrors domain.itemFactsOf for the moves of an idea and its cards.
func ideaFacts(ctx context.Context, q querier, cur domain.Item, ev domain.ItemEvent, deps []string, f *domain.ItemFacts) error {
	switch {
	case ev.Op == domain.OpAdopt && cur.Parent != "":
		idea, ok, err := getItem(ctx, q, cur.Parent)
		if err != nil || !ok || idea.Kind != domain.ItemIdea {
			return err
		}
		f.Idea = &idea
		return q.QueryRow(ctx, `SELECT count(*) FROM item WHERE parent = $1 AND approved_at IS NOT NULL`, idea.ID).Scan(&f.Cards)
	case cur.Kind == domain.ItemIdea && (ev.Op == domain.OpPlan || ev.Op == domain.OpDone):
		return q.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state NOT IN ('done', 'dropped')) FROM item
			WHERE parent = $1 AND approved_at IS NOT NULL OR id = ANY($2)`, cur.ID, deps).Scan(&f.Cards, &f.OpenCards)
	}
	return nil
}

// A running one is a session's, which files its cards one by one.
// item_pkey finds the parent, item_deps_idx (GIN) the ideas that named the
// card and did not make it.
var itemIdeasSQL = itemSelect + ` WHERE kind = 'idea' AND state IN ('running', 'watching')
	AND (id = (SELECT c.parent FROM item c WHERE c.id = $1) OR deps @> ARRAY[$1::text]) ORDER BY id`

func (w *itemTx) Ideas(ctx context.Context, id string) ([]domain.Item, error) {
	return queryItems(ctx, w.tx, itemIdeasSQL, id)
}

func (w *itemTx) Holder(ctx context.Context, id string) (holder string, err error) {
	err = w.tx.QueryRow(ctx, `SELECT coalesce(data->>'holder', '') FROM item_event WHERE item_id = $1 AND op = 'claim' ORDER BY seq DESC LIMIT 1`, id).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return holder, err
}

func (w *itemTx) LastSpec(ctx context.Context, project string) (class string, checks []string, ok bool, err error) {
	err = w.tx.QueryRow(ctx, `SELECT class, checks FROM item i WHERE project = $1 AND kind = 'task' AND approved_at IS NOT NULL
		AND class IS NOT NULL AND cardinality(checks) > 0
		AND NOT EXISTS (SELECT 1 FROM item_event e WHERE e.item_id = i.id AND e.op = 'adopt')
		ORDER BY approved_at DESC, id LIMIT 1`, project).Scan(&class, &checks)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	return class, checks, err == nil, err
}

// Two subqueries, for item_parent_idx and item_pkey each serve one.
const ideasOverSQL = `SELECT i.id FROM item i WHERE i.kind = 'idea' AND i.state = 'watching'
	AND NOT EXISTS (SELECT 1 FROM item c WHERE c.parent = i.id AND c.approved_at IS NOT NULL AND c.state NOT IN ('done', 'dropped'))
	AND NOT EXISTS (SELECT 1 FROM item c WHERE c.id = ANY(i.deps) AND c.state NOT IN ('done', 'dropped'))
	ORDER BY i.id LIMIT $1`

func (w *itemTx) IdeasOver(ctx context.Context, limit int) ([]string, error) {
	rows, err := w.tx.Query(ctx, ideasOverSQL, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
