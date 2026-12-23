package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Turns stores raw session turns.
type Turns struct{ Pool *pgxpool.Pool }

// InsertTurns stores the rows whose uid is new, in one transaction, and
// returns how many it wrote. The first writer of a uid owns it. A turn a
// purge covers is not stored; the lock keeps the two from overlapping.
func (p Turns) InsertTurns(ctx context.Context, ts []domain.Turn) (int, error) {
	b := &pgx.Batch{}
	for _, t := range ts {
		b.Queue(`INSERT INTO turn (uid, project, session_id, run_id, seq, role, origin, status, ts, text, sha, item)
			SELECT $1::text, $2::text, $3::text, $4, $5, $6, $7, $8, $9::timestamptz, $10, $11, nullif($12, '')
			WHERE NOT EXISTS (SELECT 1 FROM turn_purge p WHERE $9::timestamptz < p.before
				AND (p.session_id IS NULL OR p.session_id = $3::text) AND (p.project IS NULL OR p.project = $2::text))
				AND NOT EXISTS (SELECT 1 FROM turn_tombstone d WHERE d.uid = $1::text)
			ON CONFLICT (uid) DO NOTHING`,
			t.UID, t.Project, t.Session, t.Run, t.Seq, t.Role, t.Origin, t.Status, t.TS, t.Text, t.SHA, t.Item)
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, int64(turnLockKey)); err != nil {
		return 0, err
	}
	br := tx.SendBatch(ctx, b)
	n := 0
	for range ts {
		tag, err := br.Exec()
		if err != nil {
			br.Close()
			return 0, err
		}
		n += int(tag.RowsAffected())
	}
	if err := br.Close(); err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// turnSearchSQL: $1 query text, $2 project, $3 role, $4 session, $5 earliest
// time, $6 limit, $7 matches to rank; an empty role or session takes all. An OR of the query's
// words. The index is unstemmed (talk mixes languages), so it holds the stop
// words of both; a query leaves them out, or one "the" ranks every turn.
const turnSearchSQL = `WITH q AS (
	SELECT string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''', ' | ' ORDER BY lexeme)::tsquery AS tq
	FROM unnest(to_tsvector('simple'::regconfig, $1))
	WHERE to_tsvector('english'::regconfig, lexeme) <> ''::tsvector AND to_tsvector('portuguese'::regconfig, lexeme) <> ''::tsvector
), c AS MATERIALIZED (
	SELECT t.id FROM turn t
	WHERE t.tsv @@ (SELECT tq FROM q)
		AND t.project = $2 AND t.status = 'active'
		AND ($3 = '' OR t.role = $3) AND ($4 = '' OR t.session_id = $4) AND t.ts >= $5
	ORDER BY t.ts DESC, t.id LIMIT $7
)
SELECT t.project, t.session_id, t.run_id, t.role, t.origin, t.ts, t.text, coalesce(t.item, '')
FROM c JOIN turn t USING (id)
ORDER BY t.role = 'worker', ts_rank_cd(t.tsv, (SELECT tq FROM q), 1) DESC, t.ts DESC, t.id
LIMIT $6`

// turnRankPool bounds the ranking: past this many matches only the newest
// are ranked. At 50k turns a word most of them hold takes about 75 ms at the
// median, against 290 ms unbounded.
var turnRankPool = 5000

// SearchTurns runs the turn leg: best first, then newest, and what the lane's
// workers said after all of a person's sessions.
func (r Reader) SearchTurns(ctx context.Context, q domain.TurnQuery) ([]domain.Turn, error) {
	rows, err := r.Pool.Query(ctx, turnSearchSQL, q.Text, q.Project, q.Role, q.Session, q.Since, q.Limit, turnRankPool)
	if err != nil {
		return nil, fmt.Errorf("turn search: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Turn, error) {
		var t domain.Turn
		err := row.Scan(&t.Project, &t.Session, &t.Run, &t.Role, &t.Origin, &t.TS, &t.Text, &t.Item)
		return t, err
	})
}

const turnLockKey = 0x7475726e // "turn"

// PurgeTurns deletes what w names and records it as a rule, and each uid as
// a tombstone, so the same turns are never stored again, also not from
// another session's copy of them. dry only counts.
func (p Turns) PurgeTurns(ctx context.Context, w domain.TurnPurge, dry bool) (n int64, err error) {
	where, arg := "", any(nil)
	switch {
	case w.Session != "":
		where, arg = "session_id = $1", w.Session
	case w.Project != "":
		where, arg = "project = $1", w.Project
	case !w.Before.IsZero():
		where, arg = "ts < $1", w.Before
	default:
		return 0, errors.New("turn purge: no selector")
	}
	if dry {
		err = p.Pool.QueryRow(ctx, `SELECT count(*) FROM turn WHERE `+where, arg).Scan(&n)
		return n, err
	}
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(turnLockKey)); err != nil {
			return err
		}
		before := pgtype.Timestamptz{Time: w.Before, Valid: !w.Before.IsZero()}
		if _, err := tx.Exec(ctx, `INSERT INTO turn_purge (session_id, project, before)
			VALUES (nullif($1, ''), nullif($2, ''), coalesce($3, clock_timestamp()))`, w.Session, w.Project, before); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `WITH gone AS (DELETE FROM turn WHERE `+where+` RETURNING uid),
			kept AS (INSERT INTO turn_tombstone (uid) SELECT uid FROM gone ON CONFLICT DO NOTHING)
			SELECT count(*) FROM gone`, arg).Scan(&n)
	})
	return n, err
}

// SweepTurns deletes turns said before cutoff. It leaves no rule: the next
// sweep takes whatever comes back.
func (p Turns) SweepTurns(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := p.Pool.Exec(ctx, `DELETE FROM turn WHERE ts < $1`, cutoff)
	return tag.RowsAffected(), err
}
