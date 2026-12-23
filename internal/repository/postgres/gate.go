package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// WriteGate is Write with the gate rows in the same transaction.
func (p Item) WriteGate(ctx context.Context, fn func(domain.GateTx) error) error {
	return p.Write(ctx, func(tx domain.ItemTx) error { return fn(tx.(*itemTx)) })
}

const (
	gateCols = `item_id, sha, check_name, outcome, exit_code, duration_ms, tail, at, argv, config_digest`
	// gate_result_decided_idx: a not_run row is outside it and never conflicts.
	gateInsertSQL = `INSERT INTO gate_result (` + gateCols + `) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (item_id, sha, check_name) WHERE outcome <> 'not_run' DO NOTHING RETURNING ` + gateCols
	// gate_result_decided_idx: one row with the check, each check's without.
	gateDecidedSQL = `SELECT ` + gateCols + ` FROM gate_result WHERE item_id = $1 AND sha = $2 AND check_name = $3 AND outcome <> 'not_run'`
	gateAtSQL      = `SELECT ` + gateCols + ` FROM gate_result WHERE item_id = $1 AND sha = $2 AND outcome <> 'not_run' ORDER BY check_name`
	// gate_head_item_idx, newest first.
	gateHeadSQL       = `SELECT sha FROM gate_head WHERE item_id = $1 ORDER BY id DESC LIMIT 1`
	gateHeadInsertSQL = `INSERT INTO gate_head (item_id, sha, at) VALUES ($1, $2, $3)`
	// gate_head_item_idx: the first post of one commit, and the newest of the item.
	gateFirstSQL = `SELECT coalesce(min(id), 0) FROM gate_head WHERE item_id = $1 AND sha = $2`
	gateSeenSQL  = `SELECT coalesce(max(id), 0) FROM gate_head WHERE item_id = $1`

	// item_event_item_idx, newest first.
	claimHoldersSQL = `SELECT coalesce(data->>'holder', '') FROM item_event WHERE item_id = $1 AND op = 'claim' ORDER BY seq DESC`

	// item_live_item_idx, newest first.
	liveLastSQL   = `SELECT item_id, sha, result, at FROM item_live WHERE item_id = $1 ORDER BY id DESC LIMIT 1`
	liveInsertSQL = `INSERT INTO item_live (item_id, sha, result, at) VALUES ($1, $2, $3, $4)`

	reviewInsertSQL = `INSERT INTO review (item_id, sha, verdict, reviewer, at) VALUES ($1, $2, $3, $4, $5)`
	reviewCols      = `item_id, sha, verdict, reviewer, at`
	// review_item_idx, newest first, each of them.
	reviewLastSQL     = `SELECT ` + reviewCols + ` FROM review WHERE item_id = $1 ORDER BY id DESC LIMIT 1`
	reviewAtSQL       = `SELECT ` + reviewCols + ` FROM review WHERE item_id = $1 AND sha = $2 ORDER BY id DESC LIMIT 1`
	reviewApprovedSQL = `SELECT ` + reviewCols + ` FROM review WHERE item_id = $1 AND verdict = 'approve' ORDER BY id DESC LIMIT 1`
)

func (w *itemTx) GatedHead(ctx context.Context, itemID string) (sha string, ok bool, err error) {
	err = w.tx.QueryRow(ctx, gateHeadSQL, itemID).Scan(&sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return sha, err == nil, err
}

func (w *itemTx) Journal(ctx context.Context, itemID string) ([]domain.ItemEvent, error) {
	return queryItemEvents(ctx, w.tx, itemEventsOfSQL, itemID)
}

func (w *itemTx) GatePosts(ctx context.Context, itemID, sha string) (first, newest int64, err error) {
	if err = w.tx.QueryRow(ctx, gateFirstSQL, itemID, sha).Scan(&first); err != nil {
		return 0, 0, err
	}
	err = w.tx.QueryRow(ctx, gateSeenSQL, itemID).Scan(&newest)
	return first, newest, err
}

func (w *itemTx) RecordReview(ctx context.Context, r domain.Review) error {
	_, err := w.tx.Exec(ctx, reviewInsertSQL, r.ItemID, r.SHA, r.Verdict, r.By, r.At)
	return err
}

func (w *itemTx) LastReview(ctx context.Context, itemID string) (domain.Review, bool, error) {
	return scanReview(w.tx.QueryRow(ctx, reviewLastSQL, itemID))
}

func (w *itemTx) ReviewAt(ctx context.Context, itemID, sha string) (domain.Review, bool, error) {
	return scanReview(w.tx.QueryRow(ctx, reviewAtSQL, itemID, sha))
}

func (w *itemTx) LastApproval(ctx context.Context, itemID string) (domain.Review, bool, error) {
	return scanReview(w.tx.QueryRow(ctx, reviewApprovedSQL, itemID))
}

func scanReview(row pgx.Row) (r domain.Review, ok bool, err error) {
	err = row.Scan(&r.ItemID, &r.SHA, &r.Verdict, &r.By, &r.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (w *itemTx) LastLive(ctx context.Context, itemID string) (domain.LiveVerdict, bool, error) {
	return lastLive(ctx, w.tx, itemID)
}

func (w *itemTx) RecordLive(ctx context.Context, v domain.LiveVerdict) error {
	_, err := w.tx.Exec(ctx, liveInsertSQL, v.ItemID, v.SHA, v.Result, v.At)
	return err
}

func lastLive(ctx context.Context, q querier, itemID string) (v domain.LiveVerdict, ok bool, err error) {
	err = q.QueryRow(ctx, liveLastSQL, itemID).Scan(&v.ItemID, &v.SHA, &v.Result, &v.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

func (w *itemTx) ClaimHolders(ctx context.Context, itemID string) ([]string, error) {
	rows, err := w.tx.Query(ctx, claimHoldersSQL, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func scanGate(row pgx.Row) (g domain.GateResult, err error) {
	err = row.Scan(&g.ItemID, &g.SHA, &g.CheckName, &g.Outcome, &g.Exit, &g.DurationMS, &g.Tail, &g.At, &g.Argv, &g.ConfigDigest)
	return g, err
}

func (w *itemTx) RecordGate(ctx context.Context, g domain.GateResult) (domain.GateResult, bool, error) {
	tail := g.Tail
	if tail == nil {
		tail = []string{}
	}
	argv := g.Argv
	if argv == nil {
		argv = []string{}
	}
	stored, err := scanGate(w.tx.QueryRow(ctx, gateInsertSQL, g.ItemID, g.SHA, g.CheckName, g.Outcome, g.Exit, g.DurationMS, tail, g.At, argv, g.ConfigDigest))
	fresh := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		stored, err = scanGate(w.tx.QueryRow(ctx, gateDecidedSQL, g.ItemID, g.SHA, g.CheckName))
	}
	if err != nil {
		return stored, false, err
	}
	// A post of a sha that kept its verdict is still the newest post.
	if g.Outcome != domain.GateNotRun {
		_, err = w.tx.Exec(ctx, gateHeadInsertSQL, g.ItemID, g.SHA, g.At)
	}
	return stored, fresh && err == nil, err
}

func (w *itemTx) GatesAt(ctx context.Context, itemID, sha string) ([]domain.GateResult, error) {
	rows, err := w.tx.Query(ctx, gateAtSQL, itemID, sha)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.GateResult, error) { return scanGate(row) })
}

// Gate reads the green or red result of one check of an item at a sha.
func (p Item) Gate(ctx context.Context, itemID, sha, check string) (domain.GateResult, bool, error) {
	g, err := scanGate(p.Pool.QueryRow(ctx, gateDecidedSQL, itemID, sha, check))
	if errors.Is(err, pgx.ErrNoRows) {
		return g, false, nil
	}
	return g, err == nil, err
}
