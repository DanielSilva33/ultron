package planted

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/migrations"
)

var ErrNoDatabase = errors.New("harvest eval: set " + scratchdb.EnvURL + " to the test server (scripts/test-pg.sh up): the rows go into a database made for the run")

// Store is a brain's memory in a scratch database, dropped by Close.
type Store struct {
	Svc   *memory.Service
	Pool  *pgxpool.Pool
	Dir   string
	Close func()
}

// Register makes a project row, as the projector does from ingested events.
func Register(pool *pgxpool.Pool) func(context.Context, string) error {
	return func(ctx context.Context, slug string) error {
		_, err := pool.Exec(ctx, `INSERT INTO project (slug) VALUES ($1) ON CONFLICT DO NOTHING`, slug)
		return err
	}
}

// Open never touches a live server: scratchdb refuses anything but utest-pg.
func Open(ctx context.Context) (st *Store, err error) {
	url, pw := os.Getenv(scratchdb.EnvURL), os.Getenv(scratchdb.EnvPassword)
	if url == "" {
		return nil, ErrNoDatabase
	}
	if err := scratchdb.Check(url, pw); err != nil {
		return nil, fmt.Errorf("harvest eval: %w", err)
	}
	admin, err := postgres.Open(ctx, url, pw)
	if err != nil {
		return nil, err
	}
	db, err := scratchdb.Create(ctx, admin, url, "ultron_harvest_")
	if err != nil {
		admin.Close()
		return nil, fmt.Errorf("harvest eval: scratch database: %w", err)
	}
	st = &Store{}
	st.Close = func() {
		if st.Svc != nil {
			st.Svc.Close()
		}
		if st.Pool != nil {
			st.Pool.Close()
		}
		_ = db.Drop(context.WithoutCancel(ctx), admin)
		admin.Close()
		_ = os.RemoveAll(st.Dir)
	}
	defer func() {
		if err != nil {
			st.Close()
		}
	}()
	if st.Dir, err = os.MkdirTemp("", "ultron-harvest-eval-"); err != nil {
		return nil, err
	}
	if st.Pool, err = postgres.Open(ctx, db.URL, pw); err != nil {
		return nil, err
	}
	if _, err = postgres.Migrate(ctx, st.Pool, migrations.FS); err != nil {
		return nil, fmt.Errorf("harvest eval: migrate: %w", err)
	}
	st.Svc = &memory.Service{Store: postgres.Memory{Pool: st.Pool}, Dir: st.Dir + "/journal"}
	return st, os.MkdirAll(st.Dir+"/journal", 0o700)
}
