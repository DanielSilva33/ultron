package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// nowArm is one group of the block: its first rows and how many it has.
func nowArm(group, where, order string, limit int) string {
	return fmt.Sprintf(`(SELECT '%s' AS grp, id, title, state, coalesce(block_kind, '') AS kind, coalesce(block_reason, '') AS reason, updated_at,
	count(*) OVER () AS total, row_number() OVER (ORDER BY %s) AS n
FROM item WHERE project = $1 AND %s ORDER BY %s LIMIT %d)`, group, order, where, order, limit)
}

// A block of kind dependency or transient waits for no person.
var nowItemsSQL = nowArm(domain.NowRuns, "state IN ('running', 'review', 'landing', 'watching')", "state <> 'running', "+itemQueueOrder, 3) + `
UNION ALL ` + nowArm(domain.NowWaits, "state = 'blocked' AND block_kind IN ('needs_input', 'approval', 'capability')", itemQueueOrder, 2) + `
UNION ALL ` + nowArm(domain.NowNext, "state = 'ready'", itemQueueOrder, 1) + `
UNION ALL ` + nowArm(domain.NowDone, "state = 'done'", itemDoneOrder, 3) + `
ORDER BY grp, n`

// NowItems reads where a project's board stands, each group in its order.
func (r Reader) NowItems(ctx context.Context, project string) ([]domain.NowItem, error) {
	rows, err := r.Pool.Query(ctx, nowItemsSQL, project)
	if err != nil {
		return nil, fmt.Errorf("now items: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.NowItem, error) {
		var (
			it domain.NowItem
			n  int
		)
		err := row.Scan(&it.Group, &it.ID, &it.Title, &it.State, &it.BlockKind, &it.Reason, &it.Updated, &it.Total, &n)
		return it, err
	})
}

// docHeadPieces bounds the pieces read: the titles above the first text, and
// the pieces of a long section.
const docHeadPieces = 8

// DocHead reads the first section of a doc that has a text under its heading;
// ok is false when the index holds none of the doc.
func (r Reader) DocHead(ctx context.Context, path string) (h domain.DocHead, ok bool, err error) {
	rows, err := r.Pool.Query(ctx, `SELECT d.scope, c.slug IS NOT NULL, coalesce(c.slug, ''), left(c.body, 600), c.status,
	regexp_replace(c.body, '^#[^\n]*', '') ~ '\S'
FROM doc d JOIN chunk c ON c.doc_id = d.id WHERE d.path = $1 AND d.chunks > 0 ORDER BY c.ord LIMIT $2`, path, docHeadPieces)
	if err != nil {
		return h, false, fmt.Errorf("doc head: %w", err)
	}
	var (
		p              domain.DocHead
		hasText, found bool
	)
	_, err = pgx.ForEachRow(rows, []any{&p.Scope, &p.Heading, &p.Slug, &p.Text, &p.Status, &hasText}, func() error {
		switch {
		case ok && h.Status != domain.DocActive:
			return errHeadEnd
		case !found:
			h, ok, found = p, true, hasText
		case p.Heading != h.Heading || p.Slug != h.Slug || p.Status != domain.DocActive:
			return errHeadEnd
		default:
			h.Text += "\n" + p.Text
		}
		return nil
	})
	if errors.Is(err, errHeadEnd) {
		err = nil
	}
	return h, ok, err
}

var errHeadEnd = errors.New("end of the head")
