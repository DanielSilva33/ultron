package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// WriteSignal is Write with the signal rows in the same transaction.
func (p Item) WriteSignal(ctx context.Context, fn func(domain.SignalTx) error) error {
	return p.Write(ctx, func(tx domain.ItemTx) error { return fn(tx.(*itemTx)) })
}

const signalEvidenceKept = 20

const (
	signalCols   = `project, kind, fingerprint, first_seen, last_seen, count, evidence, origin_trust, coalesce(item_id, ''), prior_items, coalesce(held, '')`
	signalGetSQL = `SELECT ` + signalCols + ` FROM signal WHERE project = $1 AND kind = $2 AND fingerprint = $3`
	// The item lock serialises writers, so the row read above is the one
	// this statement updates.
	signalUpsertSQL = `INSERT INTO signal (project, kind, fingerprint, first_seen, last_seen, count, evidence, origin_trust)
VALUES ($1, $2, $3, $4, $4, 1, $5, $6)
ON CONFLICT (project, kind, fingerprint) DO UPDATE SET last_seen = EXCLUDED.last_seen, count = signal.count + 1,
	evidence = EXCLUDED.evidence, origin_trust = EXCLUDED.origin_trust
RETURNING ` + signalCols
	signalBindSQL = `UPDATE signal SET item_id = $4, prior_items = $5, held = nullif($6, '')
WHERE project = $1 AND kind = $2 AND fingerprint = $3`
	// A row counts only when the brain filed it: create refuses the source
	// kind to everyone else, and rows from before that rule stay out.
	signalBornSQL = `EXISTS (SELECT 1 FROM item_event b WHERE b.item_id = i.id AND b.op = 'propose' AND b.by = 'brain')`
	// item_board_idx: the open rows of one project.
	signalOpenSQL = `SELECT count(*) FROM item i WHERE project = $1 AND state NOT IN ('done', 'dropped') AND source_kind = 'signal' AND ` + signalBornSQL
	// item_signal_closed_idx gives the newest closed first. Landed without
	// rework: done, with no red gate and no verdict that asked for changes
	// (gate_result_decided_idx, review_item_idx). A question to the operator
	// is not rework, nor is a red posted after the close (its journaled time: updated_at moves on). A rule the operator turned on again is judged on what
	// closed after that.
	signalRecordSQL = `SELECT EXISTS (SELECT 1 FROM signal_rule_off WHERE kind = $1 AND on_at IS NULL),
	count(*) FILTER (WHERE c.state = 'done' 
		AND NOT EXISTS (SELECT 1 FROM gate_result g WHERE g.item_id = c.id AND g.outcome = 'red'
			AND g.at <= (SELECT max(d.at) FROM item_event d WHERE d.item_id = c.id AND d.op = 'done'))
		AND NOT EXISTS (SELECT 1 FROM review r WHERE r.item_id = c.id AND r.verdict = 'changes')),
	count(*)
FROM (SELECT id, state FROM item i
	WHERE source_kind = 'signal' AND state IN ('done', 'dropped') AND starts_with(source_external_id, $1 || ':') AND ` + signalBornSQL + `
		AND updated_at > coalesce((SELECT max(on_at) FROM signal_rule_off WHERE kind = $1), '-infinity')
	ORDER BY updated_at DESC, id LIMIT $2) c`
	// Hook slugs keep the folder's case; an item's project is lower case.
	// signalProjectSQL: a session was ingested, or there is work the operator took on
	// the board. A mere proposal does not count: an agent may file one for a
	// slug it made up. The states are written as the two partial indexes are.
	signalProjectSQL = `SELECT EXISTS (SELECT 1 FROM project WHERE lower(slug) = $1)
OR EXISTS (SELECT 1 FROM item WHERE project = $1 AND state NOT IN ('done', 'dropped') AND state <> 'proposed')
OR EXISTS (SELECT 1 FROM item WHERE project = $1 AND state = 'done')`
	// signal_rule_off_open_idx: one open row a rule.
	signalRuleOffSQL = `INSERT INTO signal_rule_off (kind, at, landed, of) VALUES ($1, $2, $3, $4) ON CONFLICT (kind) WHERE on_at IS NULL DO NOTHING`
	signalRuleNthSQL = `SELECT count(*) FROM signal_rule_off WHERE kind = $1`
)

func scanSignal(row pgx.Row) (s domain.Signal, err error) {
	err = row.Scan(&s.Project, &s.Kind, &s.Fingerprint, &s.FirstSeen, &s.LastSeen, &s.Count, &s.Evidence,
		&s.OriginTrust, &s.ItemID, &s.PriorItems, &s.Held)
	return s, err
}

// Signal reads one row.
func (p Item) Signal(ctx context.Context, project, kind, fingerprint string) (domain.Signal, bool, error) {
	s, err := scanSignal(p.Pool.QueryRow(ctx, signalGetSQL, project, kind, fingerprint))
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

func (w *itemTx) SignalAt(ctx context.Context, o domain.SignalObs) (domain.Signal, bool, error) {
	s, err := scanSignal(w.tx.QueryRow(ctx, signalGetSQL, o.Project, o.Kind, o.Fingerprint))
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

func (w *itemTx) Observe(ctx context.Context, o domain.SignalObs, trust string, at time.Time) (domain.Signal, error) {
	prev, _, err := w.SignalAt(ctx, o)
	if err != nil {
		return prev, err
	}
	// The newest ids, each once.
	ev := prev.Evidence
	for _, e := range o.Evidence {
		ev = append(slices.DeleteFunc(ev, func(x string) bool { return x == e }), e)
	}
	if n := len(ev) - signalEvidenceKept; n > 0 {
		ev = ev[n:]
	}
	if ev == nil {
		ev = []string{}
	}
	trust = domain.LeastTrust(prev.OriginTrust, trust)
	return scanSignal(w.tx.QueryRow(ctx, signalUpsertSQL, o.Project, o.Kind, o.Fingerprint, at, ev, trust))
}

func (w *itemTx) Bind(ctx context.Context, s domain.Signal, itemID, held string) error {
	prior := s.PriorItems
	if itemID != "" && s.ItemID != "" && itemID != s.ItemID {
		prior = append(slices.Clone(prior), s.ItemID)
	}
	if prior == nil {
		prior = []string{}
	}
	var id *string
	if itemID == "" {
		itemID = s.ItemID
	}
	if itemID != "" {
		id = &itemID
	}
	_, err := w.tx.Exec(ctx, signalBindSQL, s.Project, s.Kind, s.Fingerprint, id, prior, held)
	return err
}

// signalReleaseSQL keeps the count, and the item among the prior ones: a
// filing's key counts those.
const signalReleaseSQL = `UPDATE signal s SET prior_items = s.prior_items || i.id, item_id = NULL, held = NULL
FROM item i WHERE s.project = $1 AND s.kind = $2 AND s.fingerprint = $3 AND i.id = s.item_id AND i.state = 'dropped'`

func (w *itemTx) Release(ctx context.Context, o domain.SignalObs) error {
	_, err := w.tx.Exec(ctx, signalReleaseSQL, o.Project, o.Kind, o.Fingerprint)
	return err
}

func (w *itemTx) OpenFiled(ctx context.Context, project string) (n int, err error) {
	return n, w.tx.QueryRow(ctx, signalOpenSQL, project).Scan(&n)
}

func (w *itemTx) RuleRecord(ctx context.Context, kind string) (off bool, landed, of int, err error) {
	return off, landed, of, w.tx.QueryRow(ctx, signalRecordSQL, kind, domain.SignalKillWindow).Scan(&off, &landed, &of)
}

func (w *itemTx) ProjectKnown(ctx context.Context, project string) (ok bool, err error) {
	return ok, w.tx.QueryRow(ctx, signalProjectSQL, project).Scan(&ok)
}

func (w *itemTx) RuleOff(ctx context.Context, kind string, landed, of int, at time.Time) (nth int, err error) {
	if _, err = w.tx.Exec(ctx, signalRuleOffSQL, kind, at, landed, of); err != nil {
		return 0, err
	}
	return nth, w.tx.QueryRow(ctx, signalRuleNthSQL, kind).Scan(&nth)
}
