package postgres

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// ErrMemoryHead means the first op does not follow the line the database
// applied last: the journal was cut, rewritten, or belongs to another store.
var ErrMemoryHead = errors.New("memory: the journal does not continue from the database head")

// Memory projects journal lines into the memory tables.
type Memory struct{ Pool *pgxpool.Pool }

// Head is the seq and chain sum of the last applied line.
func (p Memory) Head(ctx context.Context) (seq int64, sum string, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT seq, sum FROM memory_journal_head`).Scan(&seq, &sum)
	return seq, sum, err
}

// Apply projects ops in one transaction and moves the head with them, so a
// line is applied exactly once. reset empties the projection first (replay
// from zero). purged holds every id a purge op names anywhere in the
// journal: only those may be missing when a later op points at them.
func (p Memory) Apply(ctx context.Context, ops []domain.MemoryOp, purged map[string]bool, reset bool) error {
	return p.ApplyEach(ctx, func(yield func(domain.MemoryOp, error) bool) {
		for _, op := range ops {
			if !yield(op, nil) {
				return
			}
		}
	}, purged, reset)
}

// ApplyEach is Apply over ops that arrive one at a time, so a replay of any
// length holds one of them. An error from the source rolls everything back.
func (p Memory) ApplyEach(ctx context.Context, ops iter.Seq2[domain.MemoryOp, error], purged map[string]bool, reset bool) error {
	return pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		var (
			seq int64
			sum string
		)
		if err := tx.QueryRow(ctx, `SELECT seq, sum FROM memory_journal_head FOR UPDATE`).Scan(&seq, &sum); err != nil {
			return fmt.Errorf("memory head: %w", err)
		}
		if reset {
			if _, err := tx.Exec(ctx, `DELETE FROM memory`); err != nil {
				return fmt.Errorf("memory reset: %w", err)
			}
			seq, sum = 0, ""
		}
		seq, sum, err := applyMemoryOps(ctx, tx, ops, purged, seq, sum)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE memory_journal_head SET seq = $1, sum = $2, applied_at = now()`, seq, sum)
		return err
	})
}

func applyMemoryOps(ctx context.Context, tx pgx.Tx, ops iter.Seq2[domain.MemoryOp, error], purged map[string]bool,
	seq int64, sum string) (int64, string, error) {
	for op, err := range ops {
		if err != nil {
			return seq, sum, err
		}
		if op.Seq != seq+1 || op.Prev != sum {
			return seq, sum, fmt.Errorf("%w (database at seq %d, line %d)", ErrMemoryHead, seq, op.Seq)
		}
		if err := applyMemoryOp(ctx, tx, op, purged); err != nil {
			return seq, sum, fmt.Errorf("memory seq %d (%s): %w", op.Seq, op.Op, err)
		}
		seq, sum = op.Seq, op.Sum
	}
	return seq, sum, nil
}

func applyMemoryOp(ctx context.Context, tx pgx.Tx, op domain.MemoryOp, purged map[string]bool) error {
	// A line that changes no row is refused, never skipped: only a purge
	// of id may have taken the row it points at.
	oneOr := func(id, miss, sql string, args ...any) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err == nil && tag.RowsAffected() != 1 && !purged[id] {
			err = fmt.Errorf("%w: %s", domain.ErrMemoryLine, miss)
		}
		return err
	}
	one := func(id, sql string, args ...any) error {
		return oneOr(id, "the memory it points at is not active", sql, args...)
	}
	switch op.Op {
	case journal.OpForget:
		return one(op.ID, `UPDATE memory SET status = 'retired', valid_to = $2, seq = $3 WHERE id = $1 AND status = 'active'`,
			op.ID, op.At, op.Seq)
	case journal.OpPurge:
		_, err := tx.Exec(ctx, `DELETE FROM memory WHERE id = $1`, op.ID)
		return err
	case journal.OpReject, journal.OpExpire, journal.OpMerge:
		if err := one(op.ID, `UPDATE memory SET status = 'rejected', seq = $2 WHERE id = $1 AND status = 'proposed'`,
			op.ID, op.Seq); err != nil || op.Op != journal.OpMerge || purged[op.ID] || purged[op.Ref] {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO memory_link (from_id, to_id, kind, seq) VALUES ($1, $2, 'duplicate_of', $3)
ON CONFLICT DO NOTHING`, op.ID, op.Ref, op.Seq)
		return err
	case journal.OpAccept:
		// A purged proposal leaves the memory it replaced superseded by
		// nothing, as ON DELETE SET NULL did in the live table.
		if op.Ref != "" {
			// The twin of Service.target: a proposal replaces a memory of
			// its own scope only. A purged proposal has no row to compare.
			var by *string
			sameScope := ``
			if !purged[op.ID] {
				by = &op.ID
				sameScope = ` AND scope = (SELECT p.scope FROM memory p WHERE p.id = $3 AND p.status = 'proposed')`
			}
			if err := oneOr(op.Ref, "the memory it replaces is not active in the proposal's scope",
				`UPDATE memory SET status = 'superseded', valid_to = $2, superseded_by = $3, seq = $4
WHERE id = $1 AND status = 'active'`+sameScope, op.Ref, op.At, by, op.Seq); err != nil {
				return err
			}
			if !purged[op.ID] && !purged[op.Ref] {
				if _, err := tx.Exec(ctx, `INSERT INTO memory_link (from_id, to_id, kind, seq) VALUES ($1, $2, 'supersedes', $3)
ON CONFLICT DO NOTHING`, op.ID, op.Ref, op.Seq); err != nil {
					return err
				}
			}
		}
		// attested is not written: it stays what the proposal was stored with.
		// The scope clause is the twin of Service.Accept: no line promotes
		// a proposal outside a project, whoever wrote the line.
		return oneOr(op.ID, "the proposal it accepts is not open in a project scope",
			`UPDATE memory SET status = 'active', tier = $2, seq = $3
WHERE id = $1 AND status = 'proposed' AND scope LIKE 'project:%'`, op.ID, op.Tier, op.Seq)
	case journal.OpFlag:
		r := op.Review
		if r == nil {
			return nil // redacted by a purge of the memory, which took the row with it
		}
		_, err := tx.Exec(ctx, `INSERT INTO memory_review (id, memory_id, seq, reason, note, project, source_run_id,
	author_principal, recorded_at, suspicious) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			r.ID, r.Memory, op.Seq, r.Reason, nullable(r.Note), nullable(r.Project), nullable(r.SourceRunID),
			r.AuthorPrincipal, r.RecordedAt, r.Suspicious)
		return err
	case journal.OpUndo:
		return oneOr(op.ID, "the memory it takes back is not an active harvested one",
			`UPDATE memory SET status = 'retired', valid_to = $2, seq = $3
WHERE id = $1 AND status = 'active' AND origin = 'harvester'`, op.ID, op.At, op.Seq)
	case journal.OpSupersede:
		// A purged successor leaves the old row superseded by nothing, which
		// is what ON DELETE SET NULL left in the live table.
		var by *string
		if op.Rec != nil {
			by = &op.ID
		}
		if err := one(op.Ref, `UPDATE memory SET status = 'superseded', valid_to = $2, superseded_by = $3, seq = $4
WHERE id = $1 AND status = 'active'`, op.Ref, op.At, by, op.Seq); err != nil {
			return err
		}
	}
	if op.Rec == nil {
		return nil
	}
	m := op.Rec.Canon()
	tags, paths := m.Tags, m.Paths
	if tags == nil {
		tags = []string{}
	}
	if paths == nil {
		paths = []string{}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO memory (id, seq, kind, scope, title, body, lang, content_hash, origin, tier,
	status, attested, author_principal, source_run_id, source_item, source_ref, evidence, recorded_at, valid_from,
	valid_to, verified_at, superseded_by, tags, paths, pinned, anchor_path, anchor_hash, suspicious, claimed_origin)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24,
	$25, $26, $27, $28, $29)`,
		m.ID, op.Seq, m.Kind, m.Scope, m.Title, m.Body, m.Lang, domain.MemoryContentHash(m.Body), m.Origin, m.Tier,
		m.Status, m.Attested, m.AuthorPrincipal, nullable(m.SourceRunID), nullable(m.SourceItem), nullable(m.SourceRef),
		nullable(m.Evidence), m.RecordedAt, m.ValidFrom, m.ValidTo, m.VerifiedAt, nullable(m.SupersededBy), tags, paths,
		m.Pinned, nullable(m.AnchorPath), nullable(m.AnchorHash), m.Suspicious, nullable(m.ClaimedOrigin)); err != nil {
		return err
	}
	for _, l := range m.Links {
		if purged[l.To] {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memory_link (from_id, to_id, kind, seq) VALUES ($1, $2, $3, $4)`,
			m.ID, l.To, l.Kind, op.Seq); err != nil {
			return err
		}
	}
	return nil
}

const memorySelect = `SELECT m.id, m.kind, m.scope, m.title, m.body, m.lang, m.origin, m.tier, m.status, m.attested,
	m.author_principal, coalesce(m.source_run_id, ''), coalesce(m.source_item, ''), coalesce(m.source_ref, ''),
	coalesce(m.evidence, ''), m.recorded_at, m.valid_from, m.valid_to, m.verified_at, coalesce(m.superseded_by, ''),
	m.tags, m.paths, m.pinned, coalesce(m.anchor_path, ''), coalesce(m.anchor_hash, ''), m.suspicious,
	coalesce(m.claimed_origin, ''),
	coalesce((SELECT array_agg(l.kind || ' ' || l.to_id) FROM memory_link l WHERE l.from_id = m.id), '{}')
FROM memory m`

func scanMemories(rows pgx.Rows) ([]domain.Memory, error) {
	defer rows.Close()
	var out []domain.Memory
	for rows.Next() {
		var (
			m     domain.Memory
			links []string
		)
		if err := rows.Scan(&m.ID, &m.Kind, &m.Scope, &m.Title, &m.Body, &m.Lang, &m.Origin, &m.Tier, &m.Status, &m.Attested,
			&m.AuthorPrincipal, &m.SourceRunID, &m.SourceItem, &m.SourceRef, &m.Evidence, &m.RecordedAt, &m.ValidFrom,
			&m.ValidTo, &m.VerifiedAt, &m.SupersededBy, &m.Tags, &m.Paths, &m.Pinned, &m.AnchorPath, &m.AnchorHash,
			&m.Suspicious, &m.ClaimedOrigin, &links); err != nil {
			return nil, err
		}
		for _, l := range links {
			kind, to, _ := strings.Cut(l, " ")
			m.Links = append(m.Links, domain.MemoryLink{Kind: kind, To: to})
		}
		out = append(out, m.Canon())
	}
	return out, rows.Err()
}

// Dump returns every row in id order, in canonical form: the input of the
// row hash and of the export.
func (p Memory) Dump(ctx context.Context) ([]domain.Memory, error) {
	return dumpMemories(ctx, p.Pool)
}

func dumpMemories(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]domain.Memory, error) {
	rows, err := q.Query(ctx, memorySelect+` ORDER BY m.id`)
	if err != nil {
		return nil, err
	}
	return scanMemories(rows)
}

var errRollback = errors.New("rollback")

// Project returns the rows as they are (have) and as ops alone make them
// (want): it replays ops from zero in a transaction that always rolls back,
// so the projector that wrote the rows is the one that checks them. The head
// lock keeps a write out for as long as it runs.
func (p Memory) Project(ctx context.Context, ops iter.Seq2[domain.MemoryOp, error], purged map[string]bool) (have, want []domain.Memory, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT seq FROM memory_journal_head FOR UPDATE`); err != nil {
			return fmt.Errorf("memory head: %w", err)
		}
		var derr error
		if have, derr = dumpMemories(ctx, tx); derr != nil {
			return derr
		}
		if _, err := tx.Exec(ctx, `DELETE FROM memory`); err != nil {
			return fmt.Errorf("memory reset: %w", err)
		}
		if _, _, err := applyMemoryOps(ctx, tx, ops, purged, 0, ""); err != nil {
			return err
		}
		if want, derr = dumpMemories(ctx, tx); derr != nil {
			return derr
		}
		return errRollback
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	return have, want, err
}

// Get returns one row; ok is false when there is none.
func (p Memory) Get(ctx context.Context, id string) (m domain.Memory, ok bool, err error) {
	rows, err := p.Pool.Query(ctx, memorySelect+` WHERE m.id = $1`, id)
	if err != nil {
		return m, false, err
	}
	ms, err := scanMemories(rows)
	if err != nil || len(ms) == 0 {
		return m, false, err
	}
	return ms[0], true, nil
}

// Duplicate returns the active memory with this content in the scope and
// kind, or "".
func (p Memory) Duplicate(ctx context.Context, scope, kind string, hash []byte) (string, error) {
	var id string
	err := p.Pool.QueryRow(ctx, `SELECT id FROM memory WHERE scope = $1 AND kind = $2 AND content_hash = $3 AND status = 'active'`,
		scope, kind, hash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ProjectKnown reports whether a project row (made by the projector from
// ingested events) has this slug. Hook slugs keep the folder's case and
// proposal scopes are lower case, so the match folds case.
func (p Memory) ProjectKnown(ctx context.Context, slug string) (bool, error) {
	var ok bool
	err := p.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project WHERE lower(slug) = $1)`, slug).Scan(&ok)
	return ok, err
}

// ProposalDuplicate returns the proposed or active memory with this content
// in the scope and kind, an active one first, or "".
func (p Memory) ProposalDuplicate(ctx context.Context, scope, kind string, hash []byte) (string, error) {
	var id string
	err := p.Pool.QueryRow(ctx, `SELECT id FROM memory WHERE scope = $1 AND kind = $2 AND content_hash = $3
	AND status IN ('active', 'proposed') ORDER BY status = 'active' DESC, id LIMIT 1`, scope, kind, hash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Hit counts a use of a memory: a duplicate proposal is one. Usage is not
// journaled.
func (p Memory) Hit(ctx context.Context, id string) error {
	_, err := p.Pool.Exec(ctx, `UPDATE memory SET hits = hits + 1, last_used_at = now() WHERE id = $1`, id)
	return err
}

// Bodies returns id and body of every proposed or active memory in the
// scope and kind, in id order: the near-duplicate candidates.
func (p Memory) Bodies(ctx context.Context, scope, kind string) ([]domain.Memory, error) {
	rows, err := p.Pool.Query(ctx, `SELECT id, body FROM memory WHERE scope = $1 AND kind = $2
	AND status IN ('active', 'proposed') ORDER BY id`, scope, kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Memory, error) {
		var m domain.Memory
		err := row.Scan(&m.ID, &m.Body)
		return m, err
	})
}

// Proposed returns every proposal, oldest first: the inbox, and what the
// expiry reads.
func (p Memory) Proposed(ctx context.Context) ([]domain.Memory, error) {
	rows, err := p.Pool.Query(ctx, memorySelect+` WHERE m.status = 'proposed' ORDER BY m.recorded_at, m.id`)
	if err != nil {
		return nil, err
	}
	return scanMemories(rows)
}

// Unattested returns the active memories above the record tier that no
// human presence vouched for.
func (p Memory) Unattested(ctx context.Context) ([]domain.Memory, error) {
	rows, err := p.Pool.Query(ctx, memorySelect+` WHERE m.status = 'active' AND m.tier IN ('curated', 'operator')
	AND NOT m.attested ORDER BY m.id`)
	if err != nil {
		return nil, err
	}
	return scanMemories(rows)
}

// Reviews returns the flags on a memory, oldest first.
func (p Memory) Reviews(ctx context.Context, memoryID string) ([]domain.MemoryReview, error) {
	rows, err := p.Pool.Query(ctx, `SELECT id, memory_id, reason, coalesce(note, ''), coalesce(project, ''),
	coalesce(source_run_id, ''), author_principal, recorded_at, suspicious FROM memory_review WHERE memory_id = $1 ORDER BY seq`, memoryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.MemoryReview, error) {
		var r domain.MemoryReview
		err := row.Scan(&r.ID, &r.Memory, &r.Reason, &r.Note, &r.Project, &r.SourceRunID, &r.AuthorPrincipal, &r.RecordedAt, &r.Suspicious)
		r.RecordedAt = domain.MemoryTime(r.RecordedAt)
		return r, err
	})
}
