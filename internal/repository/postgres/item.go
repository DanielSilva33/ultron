package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// One writer at a time over item and item_event: a write reads other rows
// (deps, dependents), and a tail of the journal by seq must never see a
// lower seq commit late.
const (
	itemLockKey  = 0x756c7472_6f6e6974 // "ultronit"
	itemLockWait = "2s"
)

const (
	itemListMax = 500
	// The board's done column: the last ones completed.
	itemDoneMax = 50
)

// Item is the item store: the rows and their journal.
type Item struct{ Pool *pgxpool.Pool }

// itemCols is the row, in the order itemArgs writes and scanItem reads.
var itemCols = []string{"id", "project", "kind", "parent", "title", "goal", "context", "accept", "out_of_scope",
	"state", "priority", "ord", "deps", "touches", "source_kind", "source_external_id", "source_url",
	"origin_trust", "class", "checks", "spec_ref", "max_attempts", "attempts", "budget_tokens", "claim_gen",
	"block_kind", "block_reason", "block_count", "block_from", "approved_at", "run_after", "branch", "base", "worktree", "pr_url",
	"landed_sha", "landed_at", "land_attempts", "land_retry_at", "lane_until", "lane_by", "dedup_key", "created_at", "updated_at", "last_seq"}

// Fixed at creation: a move never rewrites them.
var itemFixedCols = []string{"id", "project", "kind", "parent", "origin_trust", "dedup_key", "created_at"}

var itemNullText = []string{"parent", "source_kind", "source_external_id", "source_url", "class", "spec_ref",
	"block_kind", "block_reason", "block_from", "branch", "base", "worktree", "pr_url", "landed_sha", "lane_by", "dedup_key"}

// The spec sections: up to 16 KB a row, so a list leaves them out.
var itemBodyCols = []string{"goal", "context", "accept", "out_of_scope"}

var itemSelect, itemRowSelect, itemUpsert = func() (string, string, string) {
	sel, ph, set := make([]string, len(itemCols)), make([]string, len(itemCols)), []string{}
	for i, c := range itemCols {
		sel[i], ph[i] = c, fmt.Sprintf("$%d", i+1)
		if slices.Contains(itemNullText, c) {
			sel[i] = "coalesce(" + c + ", '')"
		}
		if !slices.Contains(itemFixedCols, c) {
			set = append(set, c+" = EXCLUDED."+c)
		}
	}
	short := slices.Clone(sel)
	for i, c := range itemCols {
		if slices.Contains(itemBodyCols, c) {
			short[i] = "'' AS " + c
		}
	}
	n := len(itemCols)
	// The guard is the claim: a row that moved since it was read matches
	// nothing, and the caller is judged by rows affected.
	return "SELECT " + strings.Join(sel, ", ") + " FROM item", "SELECT " + strings.Join(short, ", ") + " FROM item", fmt.Sprintf(`INSERT INTO item (%s) VALUES (%s)
ON CONFLICT (id) DO UPDATE SET %s WHERE item.state = $%d AND item.claim_gen = $%d`,
		strings.Join(itemCols, ", "), strings.Join(ph, ", "), strings.Join(set, ", "), n+1, n+2)
}()

func itemArgs(it domain.Item) []any {
	src := domain.ItemSource{}
	if it.Source != nil {
		src = *it.Source
	}
	list := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return []any{it.ID, it.Project, it.Kind, nullable(it.Parent), it.Title, it.Goal, it.Context, it.Accept, it.OutOfScope,
		string(it.State), it.Priority, it.Order, list(it.Deps), list(it.Touches), nullable(src.Kind), nullable(src.ExternalID), nullable(src.URL),
		it.OriginTrust, nullable(it.Class), list(it.Checks), nullable(it.SpecRef), it.MaxAttempts, it.Attempts, it.BudgetTokens, it.ClaimGen,
		nullable(it.BlockKind), nullable(it.BlockReason), it.BlockCount, nullable(string(it.BlockFrom)), it.ApprovedAt, it.RunAfter, nullable(it.Branch), nullable(it.Base), nullable(it.Worktree), nullable(it.PRURL),
		nullable(it.LandedSHA), it.LandedAt, it.LandAttempts, it.LandRetryAt, it.LaneUntil, nullable(it.LaneBy), nullable(it.DedupKey), it.CreatedAt, it.UpdatedAt, it.LastSeq}
}

func scanItem(row pgx.CollectableRow) (domain.Item, error) {
	var it domain.Item
	return it, scanItemInto(row, &it)
}

func scanItemInto(row pgx.CollectableRow, it *domain.Item, more ...any) error {
	var src domain.ItemSource
	err := row.Scan(append([]any{&it.ID, &it.Project, &it.Kind, &it.Parent, &it.Title, &it.Goal, &it.Context, &it.Accept, &it.OutOfScope,
		&it.State, &it.Priority, &it.Order, &it.Deps, &it.Touches, &src.Kind, &src.ExternalID, &src.URL,
		&it.OriginTrust, &it.Class, &it.Checks, &it.SpecRef, &it.MaxAttempts, &it.Attempts, &it.BudgetTokens, &it.ClaimGen,
		&it.BlockKind, &it.BlockReason, &it.BlockCount, &it.BlockFrom, &it.ApprovedAt, &it.RunAfter, &it.Branch, &it.Base, &it.Worktree, &it.PRURL,
		&it.LandedSHA, &it.LandedAt, &it.LandAttempts, &it.LandRetryAt, &it.LaneUntil, &it.LaneBy, &it.DedupKey, &it.CreatedAt, &it.UpdatedAt, &it.LastSeq}, more...)...)
	if src.Kind != "" {
		it.Source = &src
	}
	return err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func queryItems(ctx context.Context, q querier, sql string, args ...any) ([]domain.Item, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanItem)
}

func getItem(ctx context.Context, q querier, id string) (domain.Item, bool, error) {
	its, err := queryItems(ctx, q, itemGetSQL, id)
	if err != nil || len(its) == 0 {
		return domain.Item{}, false, err
	}
	return its[0], true, nil
}

func (p Item) Get(ctx context.Context, id string) (domain.Item, bool, error) {
	return getItem(ctx, p.Pool, id)
}

const (
	itemLive       = "state NOT IN ('done', 'dropped')"
	itemQueueOrder = "priority, ord, created_at, id"
	// done is terminal: its last write is the completion.
	itemDoneOrder = "updated_at DESC, id"
)

func itemArmSQL(where, order string, limit int) string {
	return fmt.Sprintf("%s WHERE %s ORDER BY %s LIMIT %d", itemRowSelect, where, order, limit)
}

// itemListSQL is one page, each arm one row longer than what is served, so
// the reader knows more exist. The state is a literal: the partial indexes
// match a predicate, not a parameter.
func itemListSQL(f domain.ItemFilter) (sql string, args []any, limit int, err error) {
	limit = f.Limit
	if limit <= 0 || limit > itemListMax {
		limit = itemListMax
	}
	project := ""
	if f.Project != "" {
		args, project = append(args, f.Project), "project = $1 AND "
	}
	switch {
	case f.State == "":
		return "(" + itemArmSQL(project+itemLive, itemQueueOrder, limit+1) + ") UNION ALL (" +
			itemArmSQL(project+"state = 'done'", itemDoneOrder, min(limit, itemDoneMax)+1) + ")", args, limit, nil
	case !slices.Contains(domain.ItemStates, f.State):
		return "", nil, 0, fmt.Errorf("%w: state %q", domain.ErrItemInvalid, f.State)
	case f.State == domain.ItemDone:
		return itemArmSQL(project+"state = 'done'", itemDoneOrder, limit+1), args, limit, nil
	}
	return itemArmSQL(project+"state = '"+string(f.State)+"'", itemQueueOrder, limit+1), args, limit, nil
}

const (
	itemEventsSQL   = `SELECT seq, item_id, op, by, channel, data, at FROM item_event`
	itemEventsOfSQL = itemEventsSQL + ` WHERE item_id = $1 ORDER BY seq`
)

var (
	itemGetSQL   = itemSelect + ` WHERE id = $1`
	itemDedupSQL = itemSelect + ` WHERE project = $1 AND dedup_key = $2`
)

func queryItemEvents(ctx context.Context, q querier, sql string, args ...any) ([]domain.ItemEvent, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.ItemEvent, error) {
		var (
			ev   domain.ItemEvent
			data []byte
		)
		if err := row.Scan(&ev.Seq, &ev.ItemID, &ev.Op, &ev.By, &ev.Channel, &data, &ev.At); err != nil {
			return ev, err
		}
		if err := json.Unmarshal(data, &ev.Data); err != nil {
			return ev, fmt.Errorf("item journal seq %d: %w", ev.Seq, err)
		}
		return ev, nil
	})
}

// Events returns one item's journal, oldest first.
func (p Item) Events(ctx context.Context, id string) ([]domain.ItemEvent, error) {
	return queryItemEvents(ctx, p.Pool, itemEventsOfSQL, id)
}

// Journal reads the whole journal and every row in one snapshot, so a fold
// of the first can be held against the second.
func (p Item) Journal(ctx context.Context) (evs []domain.ItemEvent, rows []domain.Item, err error) {
	err = pgx.BeginTxFunc(ctx, p.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if evs, err = queryItemEvents(ctx, tx, itemEventsSQL+` ORDER BY seq`); err != nil {
			return err
		}
		rows, err = queryItems(ctx, tx, itemSelect+` ORDER BY id`)
		return err
	})
	return evs, rows, err
}

// Write runs fn as the only item writer; an error rolls everything back.
// One that waits past itemLockWait gives its connection back: ErrItemBusy.
func (p Item) Write(ctx context.Context, fn func(domain.ItemTx) error) error {
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+itemLockWait+`'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(itemLockKey)); err != nil {
			return fmt.Errorf("item lock: %w", err)
		}
		w := &itemTx{tx: tx}
		if err := fn(w); err != nil {
			return err
		}
		return w.lost
	})
	if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "55P03" {
		return fmt.Errorf("%w: another write is in progress, try again", domain.ErrItemBusy)
	}
	return err
}

type itemTx struct {
	tx pgx.Tx
	// lost: a guarded write matched no row after its event was journaled.
	// The transaction can only roll back, whatever fn does with the error.
	lost error
}

func (w *itemTx) Get(ctx context.Context, id string) (domain.Item, bool, error) {
	return getItem(ctx, w.tx, id)
}

func (w *itemTx) Apply(ctx context.Context, ev domain.ItemEvent) (domain.Item, error) {
	if w.lost != nil {
		return domain.Item{}, w.lost
	}
	cur, ok, err := getItem(ctx, w.tx, ev.ItemID)
	if err != nil {
		return domain.Item{}, err
	}
	deps := cur.DepsAfter(ev)
	f, err := itemFacts(ctx, w.tx, deps, ev.Data.Parent)
	if err == nil {
		err = ideaFacts(ctx, w.tx, cur, ev, deps, &f)
	}
	if err == nil && ev.Data.Deps != nil && len(deps) > 0 {
		f.DepsIssue, err = depsIssue(ctx, w.tx, ev.ItemID, deps)
	}
	if err != nil {
		return domain.Item{}, err
	}
	next, err := cur.Apply(ev, f)
	if err != nil {
		if !ok && errors.Is(err, domain.ErrItemConflict) {
			err = fmt.Errorf("%w: %s", domain.ErrItemNotFound, ev.ItemID)
		}
		return domain.Item{}, err
	}
	if next, err = writeItem(ctx, w.tx, cur, ev, next); errors.Is(err, errItemLost) {
		w.lost = err
	}
	return next, err
}

// itemFacts mirrors domain.ReplayItems: every dep exists and is done, and
// the kind of the parent a create names.
func itemFacts(ctx context.Context, q querier, deps []string, parent string) (domain.ItemFacts, error) {
	var (
		f    domain.ItemFacts
		done int
	)
	err := q.QueryRow(ctx, `SELECT (SELECT count(*) FROM item WHERE id = ANY($1) AND state = 'done'),
		coalesce((SELECT kind FROM item WHERE id = $2), '')`, deps, parent).Scan(&done, &f.ParentKind)
	f.DepsDone = done == len(deps)
	return f, err
}

// itemDepsSQL is every item the given ones depend on, themselves included;
// UNION ends the walk on a cycle.
const itemDepsSQL = `WITH RECURSIVE up AS (
	SELECT id, kind, deps FROM item WHERE id = ANY($1)
	UNION
	SELECT i.id, i.kind, i.deps FROM up CROSS JOIN LATERAL unnest(up.deps) d JOIN item i ON i.id = d
) SELECT id, kind, deps FROM up`

func depsIssue(ctx context.Context, q querier, id string, deps []string) (string, error) {
	rows, err := q.Query(ctx, itemDepsSQL, deps)
	if err != nil {
		return "", err
	}
	all := map[string]domain.ItemDep{}
	var (
		dep string
		d   domain.ItemDep
	)
	if _, err = pgx.ForEachRow(rows, []any{&dep, &d.Kind, &d.Deps}, func() error {
		all[dep] = domain.ItemDep{Kind: d.Kind, Deps: slices.Clone(d.Deps)}
		return nil
	}); err != nil {
		return "", err
	}
	return domain.DepsIssue(id, deps, all), nil
}

var errItemLost = fmt.Errorf("%w: lost: the item moved since it was read", domain.ErrItemConflict)

// itemRunsSQL links the runs that named an item before it was a row, locked
// in id order (lockRunsSQL).
const itemRunsSQL = `WITH w AS (
	SELECT id FROM agent_run WHERE item_ref = $1 AND item_id IS NULL ORDER BY id FOR NO KEY UPDATE
)
UPDATE agent_run r SET item_id = $1 FROM w WHERE r.id = w.id`

// writeItem journals ev, then stores next over prev. The row is written
// only while it still holds prev's state and claim generation.
func writeItem(ctx context.Context, tx pgx.Tx, prev domain.Item, ev domain.ItemEvent, next domain.Item) (domain.Item, error) {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return next, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO item_event (item_id, op, by, channel, from_state, to_state, data, at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING seq`,
		ev.ItemID, string(ev.Op), string(ev.By), ev.Channel, nullable(string(prev.State)), string(next.State), data, ev.At).Scan(&next.LastSeq)
	if err != nil {
		return next, fmt.Errorf("item journal: %w", err)
	}
	tag, err := tx.Exec(ctx, itemUpsert, append(itemArgs(next), string(prev.State), prev.ClaimGen)...)
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe) && pe.Code == "23505":
		return next, fmt.Errorf("%w: %s", domain.ErrItemConflict, pe.ConstraintName)
	case err != nil:
		return next, fmt.Errorf("item write: %w", err)
	case tag.RowsAffected() != 1:
		return next, errItemLost
	}
	if prev.ID == "" {
		if _, err := tx.Exec(ctx, itemRunsSQL, next.ID); err != nil {
			return next, fmt.Errorf("item runs: %w", err)
		}
	}
	return next, nil
}

func (w *itemTx) Dependents(ctx context.Context, id string) ([]domain.Item, error) {
	return queryItems(ctx, w.tx, itemDependentsSQL, []string{id})
}

// item_deps_idx (GIN) answers the containment.
var itemDependentsSQL = itemSelect + ` WHERE deps @> $1 AND state IN ('backlog', 'blocked') ORDER BY priority, ord, created_at, id`

func (w *itemTx) Dedup(ctx context.Context, project, key string) (domain.Item, bool, error) {
	its, err := queryItems(ctx, w.tx, itemDedupSQL, project, key)
	if err != nil || len(its) == 0 {
		return domain.Item{}, false, err
	}
	return its[0], true, nil
}

// An item the brain filed for an agent's signal is an agent proposal too; a
// card of an idea, which has a parent, is not.
// item_event_run_idx, item_event_proposal_idx and item_event_signal_agent_idx
// answer the three arms.
const itemQuotaSQL = `SELECT
	(SELECT count(*) FROM item_event WHERE op = 'propose' AND by = 'agent' AND data->>'run' = $2),
	count(*) FILTER (WHERE p.project = $1), count(*)
FROM (SELECT data->>'project' AS project FROM item_event WHERE op = 'propose' AND by = 'agent' AND at >= $3
	UNION ALL
	SELECT data->>'project' FROM item_event
	WHERE op = 'propose' AND by = 'brain' AND data->>'origin_trust' = 'agent' AND at >= $3
		AND coalesce(data->>'parent', '') = '') p`

func (w *itemTx) AgentProposals(ctx context.Context, project, run string, since time.Time) (perRun, perProject, all int, err error) {
	err = w.tx.QueryRow(ctx, itemQuotaSQL, project, run, since).Scan(&perRun, &perProject, &all)
	return perRun, perProject, all, err
}

// item_event_signal_edge_idx.
const edgeQuotaSQL = `SELECT count(*) FILTER (WHERE data->>'project' = $1), count(*) FROM item_event
	WHERE op = 'propose' AND by = 'brain' AND data->>'origin_trust' = 'edge' AND at >= $2`

func (w *itemTx) EdgeProposals(ctx context.Context, project string, since time.Time) (perProject, all int, err error) {
	err = w.tx.QueryRow(ctx, edgeQuotaSQL, project, since).Scan(&perProject, &all)
	return perProject, all, err
}

func (w *itemTx) NextNumber(ctx context.Context, project string) (n int64, err error) {
	err = w.tx.QueryRow(ctx, `INSERT INTO item_counter (project, n) VALUES ($1, 1)
		ON CONFLICT (project) DO UPDATE SET n = item_counter.n + 1 RETURNING n`, project).Scan(&n)
	return n, err
}

// itemViewSQL wraps a page of items with what the board derives: an epic's
// progress over its task descendants (item_parent_idx), the deps still
// open (item_pkey), the open questions (item_event_item_idx), its newest
// run and the tokens of them all (agent_run_item_idx, then a run's usage
// rows as runSelect picks them, read from the two token indexes alone; an
// epic counts its own runs only). The tree
// starts at the epics themselves: joined to their children in the first
// arm, the planner hashes every child row instead of probing per epic.
func itemViewSQL(page string) string {
	return `WITH RECURSIVE page AS MATERIALIZED (` + page + `), tree AS (
	SELECT p.id AS epic, p.id, p.kind, p.state FROM page p WHERE p.kind IN ('epic', 'idea')
	UNION ALL
	SELECT t.epic, c.id, c.kind, c.state FROM tree t JOIN item c ON c.parent = t.id WHERE t.kind IN ('epic', 'idea')
), progress AS (
	SELECT epic, count(*) FILTER (WHERE state = 'done') AS done, count(*) AS total
	FROM tree WHERE kind = 'task' AND state <> 'dropped' GROUP BY epic
)
SELECT p.*, coalesce(pr.done, 0), coalesce(pr.total, 0),
	w.waiting, w.dropped, q.seqs, q.texts, q.ats, coalesce(a.agent, ''), coalesce(a.run_id, ''), coalesce(a.tokens, 0)::bigint
FROM page p
LEFT JOIN progress pr ON pr.epic = p.id
CROSS JOIN LATERAL (
	SELECT array_agg(d ORDER BY d) FILTER (WHERE x.state IS DISTINCT FROM 'done') AS waiting,
		array_agg(d ORDER BY d) FILTER (WHERE x.state = 'dropped') AS dropped
	FROM unnest(p.deps) d LEFT JOIN item x ON x.id = d
) w
LEFT JOIN LATERAL (
	SELECT array_agg(e.seq ORDER BY e.seq) AS seqs, array_agg(coalesce(e.data->>'reason', '') ORDER BY e.seq) AS texts,
		array_agg(e.at ORDER BY e.seq) AS ats
	FROM item_event e
	WHERE e.item_id = p.id AND e.op = 'block' AND e.data->>'block_kind' = 'needs_input'
		AND e.seq > coalesce((SELECT max(u.seq) FROM item_event u WHERE u.item_id = p.id AND u.op = 'unblock'), 0)
) q ON p.state = 'blocked'
CROSS JOIN LATERAL (
	SELECT (array_agg(coalesce(r.agent_type, r.kind) ORDER BY r.started_at DESC, r.id DESC))[1] AS agent,
		(array_agg(r.id ORDER BY r.started_at DESC, r.id DESC))[1] AS run_id, sum(u.tokens) AS tokens
	FROM agent_run r CROSS JOIN LATERAL (
		SELECT sum(x.input_tokens + x.output_tokens + x.cache_read_tokens + x.cache_creation_tokens) AS tokens FROM (
			SELECT s.input_tokens, s.output_tokens, s.cache_read_tokens, s.cache_creation_tokens
			FROM api_usage s WHERE r.kind = 'subagent' AND s.agent_id = r.id
			UNION ALL
			SELECT m.input_tokens, m.output_tokens, m.cache_read_tokens, m.cache_creation_tokens
			FROM api_usage m WHERE r.kind = 'main' AND m.session_id = r.session_id AND m.agent_id IS NULL
		) x
	) u
	WHERE r.item_id = p.id AND NOT ` + orchestrates + `
) a
ORDER BY p.state = 'done', CASE WHEN p.state = 'done' THEN p.updated_at END DESC, p.priority, p.ord, p.created_at, p.id`
}

var itemViewOfSQL = itemViewSQL(itemGetSQL)

func queryItemViews(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) (vs []domain.ItemView, err error) {
	err = viewTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		vs, err = pgx.CollectRows(rows, scanItemView)
		return err
	})
	return vs, err
}

// viewTx turns the JIT off: compiling itemViewSQL costs more than running it.
func viewTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
			return err
		}
		return fn(tx)
	})
}

func scanItemView(row pgx.CollectableRow) (domain.ItemView, error) {
	var (
		v     domain.ItemView
		seqs  []int64
		texts []string
		ats   []time.Time
	)
	err := scanItemInto(row, &v.Item, &v.Done, &v.Total, &v.WaitingOn, &v.DroppedDeps, &seqs, &texts, &ats, &v.Agent, &v.RunID, &v.Tokens)
	for i := range seqs {
		v.Questions = append(v.Questions, domain.ItemQuestion{Seq: seqs[i], Text: texts[i], At: ats[i]})
	}
	return v, err
}

// Views lists items as the board shows them, without their sections: live
// ones in queue order, then the last ones done, limit rows in all.
func (p Item) Views(ctx context.Context, f domain.ItemFilter) (domain.ItemPage, error) {
	sql, args, limit, err := itemListSQL(f)
	if err != nil {
		return domain.ItemPage{}, err
	}
	vs, err := queryItemViews(ctx, p.Pool, itemViewSQL(sql), args...)
	if err != nil {
		return domain.ItemPage{}, err
	}
	for i := range vs {
		vs[i].BodyOmitted = true
	}
	live := vs
	var done []domain.ItemView
	if i := slices.IndexFunc(vs, func(v domain.ItemView) bool { return v.State == domain.ItemDone }); f.State == "" && i >= 0 {
		live, done = vs[:i], vs[i:]
	}
	page := domain.ItemPage{More: len(live) > limit}
	live = live[:min(len(live), limit)]
	room := min(itemDoneMax, limit-len(live))
	page.MoreDone = len(done) > room
	page.Items = slices.Concat(live, done[:min(len(done), room)])
	return page, nil
}

// View is one item as the board shows it, dropped or not.
func (p Item) View(ctx context.Context, id string) (domain.ItemView, bool, error) {
	vs, err := queryItemViews(ctx, p.Pool, itemViewOfSQL, id)
	if err != nil || len(vs) == 0 {
		return domain.ItemView{}, false, err
	}
	l, ok, err := lastLive(ctx, p.Pool, id)
	if ok {
		vs[0].Live = &l
	}
	return vs[0], err == nil, err
}
