package postgres

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// lastBlockSQL reads item_event_item_idx from its end.
const lastBlockSQL = `SELECT coalesce((SELECT seq FROM item_event WHERE item_id = $1 AND op = 'block' ORDER BY seq DESC LIMIT 1), 0)`

func (w *itemTx) LastBlock(ctx context.Context, id string) (seq int64, err error) {
	err = w.tx.QueryRow(ctx, lastBlockSQL, id).Scan(&seq)
	return seq, err
}

// mainSeenSQL reads agent_run_open_idx. The lane's own sessions report no
// run, so a main run is a person's session.
const mainSeenSQL = `SELECT EXISTS (SELECT 1 FROM agent_run
	WHERE ended_at IS NULL AND last_seen > $2 AND kind = 'main' AND lower(project_slug) = $1)`

func (p Item) MainSeen(ctx context.Context, project string, since time.Time) (seen bool, err error) {
	err = p.Pool.QueryRow(ctx, mainSeenSQL, project, since).Scan(&seen)
	return seen, err
}

const toldMax = 100

// toldSQL reads item_event_told_idx. A run that was already there when the operator
// spoke may not have heard him: only a later one, or a move, takes it up.
const toldSQL = `SELECT e.seq, e.item_id, CASE e.op WHEN 'add' THEN 'idea' ELSE 'answer' END,
	coalesce(CASE e.op WHEN 'add' THEN e.data->>'context' ELSE e.data->>'answer' END, ''), e.at,
	EXISTS (SELECT 1 FROM item_event m WHERE m.item_id = e.item_id AND m.seq > e.seq
			AND m.op IN ('claim', 'review', 'land', 'watch', 'done', 'block', 'drop'))
		OR EXISTS (SELECT 1 FROM agent_run r WHERE r.item_id = e.item_id AND r.started_at > e.at)
		OR e.op = 'add' AND EXISTS (SELECT 1 FROM item c WHERE c.parent = e.item_id)
FROM item_event e JOIN item i ON i.id = e.item_id
WHERE e.by = 'operator' AND e.op IN ('unblock', 'add') AND (e.op = 'unblock' OR e.data->>'kind' = 'idea')
	AND e.at >= $2 AND e.seq > $3 AND i.project = $1
ORDER BY e.seq DESC LIMIT $4`

// Told reads the head first: a line written between the two reads is in the
// list or past the head, never missed.
func (p Item) Told(ctx context.Context, project string, since time.Time, after int64) (ts []domain.ItemTold, head int64, err error) {
	if err = p.Pool.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM item_event`).Scan(&head); err != nil {
		return nil, 0, err
	}
	rows, err := p.Pool.Query(ctx, toldSQL, project, since, after, toldMax)
	if err != nil {
		return nil, 0, err
	}
	ts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (t domain.ItemTold, err error) {
		err = row.Scan(&t.Seq, &t.ItemID, &t.Kind, &t.Text, &t.At, &t.Taken)
		return t, err
	})
	slices.Reverse(ts)
	return ts, head, err
}
