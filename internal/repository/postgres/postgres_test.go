package postgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
	"github.com/DanielSilva33/ultron/migrations"
)

// testPool creates a throwaway database on the test server utest-pg and
// drops it at the end. Set ULTRON_TEST_DATABASE_URL and
// ULTRON_TEST_DATABASE_PASSWORD_FILE to run; scratchdb refuses any other server.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(scratchdb.EnvURL)
	if url == "" {
		t.Skip(scratchdb.EnvURL + " not set")
	}
	pwFile := os.Getenv(scratchdb.EnvPassword)
	if err := scratchdb.Check(url, pwFile); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := Open(ctx, url, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	db, err := scratchdb.Create(ctx, admin, url, "ultron_test_")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := Open(ctx, db.URL, pwFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_ = db.Drop(context.Background(), admin)
	})
	return pool
}

func TestMigrateAppliesEmbeddedSchemaOnce(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	applied, err := Migrate(ctx, pool, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) == 0 || applied[0] != "0001_init.sql" {
		t.Fatalf("first run applied %v", applied)
	}
	again, err := Migrate(ctx, pool, migrations.FS)
	if err != nil || len(again) != 0 {
		t.Fatalf("second run applied %v, err %v", again, err)
	}

	var ext string
	if err := pool.QueryRow(ctx, `SELECT extversion FROM pg_extension WHERE extname = 'vector'`).Scan(&ext); err != nil {
		t.Fatalf("pgvector missing: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project (slug, root_path, tier) VALUES ('p', '/x/p', 'full')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project (slug, root_path, tier) VALUES ('q', '/x/q', 'secret')`); err == nil {
		t.Fatal("tier CHECK constraint missing")
	}
}

func TestMigrateRefusesEditedMigration(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	v1 := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (id int);")}}
	if _, err := Migrate(ctx, pool, v1); err != nil {
		t.Fatal(err)
	}
	v2 := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (id bigint);")}}
	if _, err := Migrate(ctx, pool, v2); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("edited migration accepted: %v", err)
	}
}

func TestMigrateRollsBackAFailedMigration(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	bad := fstest.MapFS{"0001_bad.sql": {Data: []byte("CREATE TABLE b (id int); SELECT nope;")}}
	_, err := Migrate(ctx, pool, bad)
	if err == nil || !strings.Contains(err.Error(), "migration 0001_bad.sql") {
		t.Fatalf("broken migration: err = %v", err)
	}
	var n int
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM schema_migrations), to_regclass('b') IS NOT NULL`).Scan(&n, &exists); err != nil {
		t.Fatal(err)
	}
	if n != 0 || exists {
		t.Fatalf("partial migration left behind: rows=%d table=%v", n, exists)
	}
}

func TestLoadRejectsBadNames(t *testing.T) {
	if _, err := load(fstest.MapFS{"init.sql": {}}); err == nil {
		t.Error("unnumbered migration accepted")
	}
	if _, err := load(fstest.MapFS{"0001_a.sql": {}, "0001_b.sql": {}}); err == nil {
		t.Error("duplicate version accepted")
	}
}
