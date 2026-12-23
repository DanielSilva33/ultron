package postgres

import (
	"context"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func tableDigest(t *testing.T, pool *pgxpool.Pool, table string) (sum string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT md5(coalesce(string_agg(t::text, '|' ORDER BY t::text), '')) || ':' || count(*) FROM `+table+` t`).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// 0027 lands on databases that already applied a later number (0028 was
// merged first). The runner takes it by name, not by position, and it
// changes no row that was there.
func TestSignalMigrationAppliesAfterALaterOne(t *testing.T) {
	const late = "0027_signal.sql"
	ctx := context.Background()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	// 0031 alters 0027's tables: no database can hold it first.
	files = slices.DeleteFunc(files, func(f string) bool { return f == "0031_item_lease.sql" })
	live, later := fstest.MapFS{}, 0
	for _, f := range files {
		if f == late {
			continue
		}
		if f > late {
			later++
		}
		b, err := fs.ReadFile(migrations.FS, f)
		if err != nil {
			t.Fatal(err)
		}
		live[f] = &fstest.MapFile{Data: b}
	}
	if later == 0 || len(live) != len(files)-1 {
		t.Fatalf("%d of %d files without %s, %d after it: nothing here is late", len(live), len(files), late, later)
	}
	if applied, err := Migrate(ctx, su, live); err != nil || len(applied) != len(live) {
		t.Fatalf("the database before %s: %v, %v", late, applied, err)
	}

	// The one column of 0031 that today's writer of the rows below needs.
	if _, err := su.Exec(ctx, `ALTER TABLE item ADD COLUMN attempts SMALLINT NOT NULL DEFAULT 0`); err != nil {
		t.Fatal(err)
	}

	// Rows of every table the migration reads or indexes, 0028's columns included.
	app := db.Pool(t, "ultron_app")
	items := itemsvc.Service{Store: Item{Pool: app}, Read: Item{Pool: db.Pool(t, "ultron_ro")}}
	if _, err := su.Exec(ctx, `
		INSERT INTO project (slug) VALUES ('demo-app');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'demo-app', 'mac-1', now(), now());
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_key, round)
		VALUES ('r1', 's1', 'demo-app', 'mac-1', 'subagent', 'done', now(), '', now(), now(), 'DEMO-1', '1 k', 'fix 1')`); err != nil {
		t.Fatal(err)
	}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	itemAdd(t, items, "DEMO-2", itemSpec("DEMO-1"), domain.ItemBacklog)
	itemClaim(t, items, "DEMO-1")
	if _, _, err := items.Create(ctx, itAgent, "cli", domain.OpPropose, "", itemProposal("demo-app", "run-1")); err != nil {
		t.Fatal(err)
	}
	itemMove(t, items, itOperator, "DEMO-2", domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
	tables := []string{"item", "item_event", "agent_run", "project"}
	before := map[string]string{}
	for _, tb := range tables {
		before[tb] = tableDigest(t, su, tb)
	}
	var linked string
	if err := su.QueryRow(ctx, `SELECT coalesce(item_id, '') FROM agent_run WHERE id = 'r1'`).Scan(&linked); err != nil || linked != "DEMO-1" {
		t.Fatalf("the run is linked to %q, %v: 0028's column holds no row to keep", linked, err)
	}

	b, err := fs.ReadFile(migrations.FS, late)
	if err != nil {
		t.Fatal(err)
	}
	live[late] = &fstest.MapFile{Data: b}
	applied, err := Migrate(ctx, su, live)
	if err != nil || !slices.Equal(applied, []string{late}) {
		t.Fatalf("migrate with %s present: applied %v, %v; want that file alone", late, applied, err)
	}
	for _, tb := range tables {
		if got := tableDigest(t, su, tb); got != before[tb] {
			t.Errorf("%s changed under the migration: %s, was %s", tb, got, before[tb])
		}
	}
	if applied, err := Migrate(ctx, su, migrations.FS); err != nil || !slices.Equal(applied, []string{"0031_item_lease.sql"}) {
		t.Fatalf("the migration that builds on it: applied %v, %v", applied, err)
	}
	var valid, versions int
	if err := su.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
			WHERE c.relname IN ('item_signal_closed_idx', 'item_event_signal_agent_idx') AND i.indisvalid AND i.indisready),
		(SELECT count(*) FROM schema_migrations WHERE version IN (27, 28))`).Scan(&valid, &versions); err != nil || valid != 2 || versions != 2 {
		t.Errorf("%d of 2 indexes on the old tables are valid, %d of 2 versions recorded, %v", valid, versions, err)
	}
	if err := CheckSchema(ctx, su, migrations.FS); err != nil {
		t.Errorf("schema check: %v", err)
	}
	if again, err := Migrate(ctx, su, migrations.FS); err != nil || len(again) != 0 {
		t.Errorf("a second start: applied %v, %v", again, err)
	}
	// The loop runs on it: a signal files beside the old rows, and the
	// journal still verifies.
	r, err := signalsvc.Service{Store: Item{Pool: app}}.Report(ctx, domain.ClassAgent, doctorObs("config"))
	signalDo(t, r, err, true, "")
	if err := items.Verify(ctx); err != nil {
		t.Errorf("journal: %v", err)
	}
}
