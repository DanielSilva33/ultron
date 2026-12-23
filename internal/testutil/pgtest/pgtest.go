// Package pgtest creates throwaway databases on the test server utest-pg
// for tests. Set ULTRON_TEST_DATABASE_URL (superuser, 127.0.0.1:5441) and
// ULTRON_TEST_DATABASE_PASSWORD_FILE; scratchdb refuses any other server.
package pgtest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
)

// DB is one throwaway database, dropped at the end of the test.
type DB struct {
	URL string // superuser URL of the throwaway database, no password
	pw  string
}

// New creates the database, or skips the test when no URL is set.
func New(t testing.TB) DB {
	t.Helper()
	url := os.Getenv(scratchdb.EnvURL)
	if url == "" {
		t.Skip(scratchdb.EnvURL + " not set")
	}
	f := os.Getenv(scratchdb.EnvPassword)
	if err := scratchdb.Check(url, f); err != nil {
		t.Fatal(err)
	}
	var pw string
	if f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pw = strings.TrimSpace(string(b))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin := connect(t, ctx, url, pw, "")
	db, err := scratchdb.Create(ctx, admin, url, "ultron_test_")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Drop(context.Background(), admin) })
	return DB{URL: db.URL, pw: pw}
}

// Pool connects to the database as the superuser, or with role set (SET
// ROLE semantics, so privileges are the role's and no password is needed).
// Pools close before the database is dropped.
func (d DB) Pool(t testing.TB, role string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return connect(t, ctx, d.URL, d.pw, role)
}

func connect(t testing.TB, ctx context.Context, url, pw, role string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if pw != "" {
		cfg.ConnConfig.Password = pw
	}
	if role != "" {
		cfg.ConnConfig.RuntimeParams["role"] = role
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
