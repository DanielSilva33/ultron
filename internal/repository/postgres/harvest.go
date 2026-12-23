package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// HarvestUsed counts the rows harvested into a project since from, whatever
// became of them.
func (p Memory) HarvestUsed(ctx context.Context, project string, from time.Time) (n int, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT count(*) FROM memory WHERE origin = 'harvester' AND scope = 'project:' || $1 AND recorded_at >= $2`, project, from).Scan(&n)
	return n, err
}

// HarvestSeen reports a batch that was stored before, in whole or in part.
func (p Memory) HarvestSeen(ctx context.Context, batch string) (ok bool, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM harvest_batch WHERE id = $1)
	OR EXISTS (SELECT 1 FROM memory WHERE origin = 'harvester' AND $2 = ANY(tags))`, batch, domain.HarvestTag(batch)).Scan(&ok)
	return ok, err
}

// ActiveIn returns the active memories of the scopes, newest first.
func (p Memory) ActiveIn(ctx context.Context, scopes []string) ([]domain.Memory, error) {
	rows, err := p.Pool.Query(ctx, memorySelect+` WHERE m.status = 'active' AND m.scope = ANY($1) ORDER BY m.recorded_at DESC, m.id DESC`, scopes)
	if err != nil {
		return nil, err
	}
	return scanMemories(rows)
}

// InDocs reports an active piece of a doc in the scopes that holds norm, a
// body in domain.MemoryNorm's form. The word match rides the index; the
// second test asks for the words in a row.
func (p Memory) InDocs(ctx context.Context, scopes []string, norm string) (ok bool, err error) {
	err = p.Pool.QueryRow(ctx, `WITH c AS MATERIALIZED (SELECT doc_id, body, status FROM chunk WHERE tsv_en @@ plainto_tsquery('english', $2))
	SELECT EXISTS (SELECT 1 FROM c JOIN doc d ON d.id = c.doc_id WHERE c.status = 'active' AND d.scope = ANY($1)
		AND strpos(lower(regexp_replace(c.body, '\s+', ' ', 'g')), $2) > 0)`, scopes, norm).Scan(&ok)
	return ok, err
}

// SaveHarvest records a pass. It is the pass's last write, so a pass that
// broke off before its first row can run again.
func (p Memory) SaveHarvest(ctx context.Context, b api.HarvestBatch) error {
	dropped, err := json.Marshal(b.Dropped)
	if err != nil {
		return err
	}
	_, err = p.Pool.Exec(ctx, `INSERT INTO harvest_batch (id, project, session_id, at, turns, stored, dropped)
	VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (id) DO NOTHING`, b.ID, b.Project, b.Session, b.At, b.Turns, b.Stored, dropped)
	return err
}

// HarvestBatches lists the newest passes that stored a row. One that broke
// off left no record, so it is read from the tag of its rows: turns 0, and
// "global" for a project when no row names one.
func (p Memory) HarvestBatches(ctx context.Context, limit int) ([]api.HarvestBatch, error) {
	rows, err := p.Pool.Query(ctx, `WITH tagged AS MATERIALIZED (
		SELECT substr(tag, 7) AS id, coalesce(max(substr(m.scope, 9)) FILTER (WHERE m.scope LIKE 'project:%'), 'global') AS project,
			coalesce(max(m.source_run_id), '') AS session_id, min(m.recorded_at) AS at,
			count(*) AS stored, count(*) FILTER (WHERE m.status = 'active') AS active
		FROM memory m, unnest(m.tags) AS tag WHERE m.origin = 'harvester' AND tag ~ '^batch-[0-9a-f]{12}$' GROUP BY 1)
	SELECT b.id, b.project, b.session_id, b.at, b.turns, b.stored, coalesce(t.active, 0) AS active, b.dropped
	FROM harvest_batch b LEFT JOIN tagged t ON t.id = b.id WHERE b.stored > 0
	UNION ALL
	SELECT t.id, t.project, t.session_id, t.at, 0, t.stored, t.active, '{}'
	FROM tagged t WHERE NOT EXISTS (SELECT 1 FROM harvest_batch b WHERE b.id = t.id AND b.stored > 0)
	ORDER BY at DESC, id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[api.HarvestBatch])
}

// HarvestSince adds up the passes from a time on.
func (p Memory) HarvestSince(ctx context.Context, from time.Time) (h api.HarvestPasses, err error) {
	err = p.Pool.QueryRow(ctx, `WITH b AS MATERIALIZED (SELECT stored, dropped FROM harvest_batch WHERE at >= $1),
		d AS (SELECT key, sum(value::int) AS n FROM b, jsonb_each_text(b.dropped) GROUP BY key)
	SELECT (SELECT count(*) FROM b), (SELECT coalesce(sum(stored), 0) FROM b), (SELECT coalesce(jsonb_object_agg(key, n), '{}') FROM d)`, from).
		Scan(&h.Passes, &h.Stored, &h.Dropped)
	return h, err
}

// HarvestRows returns the rows of a batch, newest first.
func (p Memory) HarvestRows(ctx context.Context, batch string) ([]domain.Memory, error) {
	rows, err := p.Pool.Query(ctx, memorySelect+` WHERE m.origin = 'harvester' AND $1 = ANY(m.tags) ORDER BY m.seq DESC`, domain.HarvestTag(batch))
	if err != nil {
		return nil, err
	}
	return scanMemories(rows)
}
