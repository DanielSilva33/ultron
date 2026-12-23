package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Owner keeps the hashes of the owner's codes and browsers. ultron_ro reads
// neither table.
type Owner struct{ Pool *pgxpool.Pool }

// A session is noted as seen once a minute, not on every request.
const ownerSeenEvery = time.Minute

func (p Owner) SaveCode(ctx context.Context, hash string, at, expires time.Time) error {
	_, err := p.Pool.Exec(ctx, `INSERT INTO owner_code (hash, made_at, expires_at) VALUES ($1, $2, $3)`, hash, at, expires)
	return err
}

func (p Owner) Trade(ctx context.Context, code, session string, at, expires time.Time) (ok bool, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE owner_code SET used_at = $2 WHERE hash = $1 AND used_at IS NULL AND expires_at > $2`, code, at)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		ok = true
		_, err = tx.Exec(ctx, `INSERT INTO owner_session (hash, made_at, expires_at, last_seen) VALUES ($1, $2, $3, $2)`, session, at, expires)
		return err
	})
	return ok && err == nil, err
}

func (p Owner) Session(ctx context.Context, hash string, at time.Time) (s domain.OwnerSession, ok bool, err error) {
	var seen time.Time
	err = p.Pool.QueryRow(ctx, `SELECT made_at, expires_at, last_seen FROM owner_session WHERE hash = $1 AND ended_at IS NULL AND expires_at > $2`, hash, at).Scan(&s.Since, &s.Until, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false, nil
	}
	if err == nil && at.Sub(seen) >= ownerSeenEvery {
		_, err = p.Pool.Exec(ctx, `UPDATE owner_session SET last_seen = $2 WHERE hash = $1 AND last_seen < $2`, hash, at)
	}
	return s, err == nil, err
}

func (p Owner) End(ctx context.Context, hash string, at time.Time) error {
	_, err := p.Pool.Exec(ctx, `UPDATE owner_session SET ended_at = $2 WHERE hash = $1 AND ended_at IS NULL`, hash, at)
	return err
}

// EndAll takes the codes first: a trade that holds one has written its
// session by the time the second statement looks.
func (p Owner) EndAll(ctx context.Context, at time.Time) (sessions int, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE owner_code SET used_at = $1 WHERE used_at IS NULL`, at); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE owner_session SET ended_at = $1 WHERE ended_at IS NULL AND expires_at > $1`, at)
		sessions = int(tag.RowsAffected())
		return err
	})
	return sessions, err
}
