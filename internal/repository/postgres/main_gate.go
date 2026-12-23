package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// WriteMainGate is WriteSignal with the main gate rows in the same transaction.
func (p Item) WriteMainGate(ctx context.Context, fn func(domain.MainGateTx) error) error {
	return p.Write(ctx, func(tx domain.ItemTx) error { return fn(tx.(*itemTx)) })
}

const (
	// main_gate_decided_idx: a not_run row is outside it and never conflicts.
	mainGateInsertSQL = `INSERT INTO main_gate (project, sha, check_name, outcome, seconds, tail, at) VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (project, sha, check_name) WHERE outcome <> 'not_run' DO NOTHING RETURNING outcome`
	// item is read whole (no index holds a dropped one's project), each of
	// its gates by gate_result_decided_idx.
	mainGateChecksSQL = `SELECT DISTINCT g.check_name FROM item i JOIN gate_result g ON g.item_id = i.id
WHERE i.project = $1 AND g.outcome <> 'not_run' ORDER BY 1`
	// The item let go joins the prior ones: a filing's key counts those.
	// The project's greens come from main_gate_decided_idx.
	mainGateRearmSQL = `UPDATE signal s SET prior_items = s.prior_items || i.id, item_id = NULL, held = NULL
FROM item i WHERE s.project = $1 AND s.kind = $2 AND s.fingerprint = $3 AND i.id = s.item_id AND i.state = 'dropped'
	AND EXISTS (SELECT 1 FROM main_gate g WHERE g.project = $1 AND g.check_name = $3 AND g.outcome = 'green' AND g.at > s.last_seen)`
	signalClearHoldSQL = `UPDATE signal SET held = NULL WHERE project = $1 AND kind = $2 AND fingerprint = $3`
	mainGateAtSQL      = `SELECT check_name, outcome FROM main_gate WHERE project = $1 AND sha = $2 AND outcome <> 'not_run'`
)

func (w *itemTx) RecordMainGate(ctx context.Context, g domain.MainGate) (out domain.GateOutcome, fresh bool, err error) {
	tail := g.Tail
	if tail == nil {
		tail = []string{}
	}
	err = w.tx.QueryRow(ctx, mainGateInsertSQL, g.Project, g.SHA, g.CheckName, g.Outcome, g.Seconds, tail, g.At).Scan(&out)
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err == nil, err
	}
	at, err := w.MainGatesAt(ctx, g.Project, g.SHA)
	return at[g.CheckName], false, err
}

func (w *itemTx) Rearm(ctx context.Context, o domain.SignalObs) error {
	_, err := w.tx.Exec(ctx, mainGateRearmSQL, o.Project, o.Kind, o.Fingerprint)
	return err
}

func (w *itemTx) ClearHold(ctx context.Context, o domain.SignalObs) error {
	_, err := w.tx.Exec(ctx, signalClearHoldSQL, o.Project, o.Kind, o.Fingerprint)
	return err
}

func (w *itemTx) MainGatesAt(ctx context.Context, project, sha string) (map[string]domain.GateOutcome, error) {
	rows, err := w.tx.Query(ctx, mainGateAtSQL, project, sha)
	if err != nil {
		return nil, err
	}
	at := map[string]domain.GateOutcome{}
	var check string
	var out domain.GateOutcome
	_, err = pgx.ForEachRow(rows, []any{&check, &out}, func() error { at[check] = out; return nil })
	return at, err
}

func (w *itemTx) GateChecks(ctx context.Context, project string) ([]string, error) {
	rows, err := w.tx.Query(ctx, mainGateChecksSQL, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
