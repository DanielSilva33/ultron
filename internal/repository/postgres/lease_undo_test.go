package postgres

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// The reversal 0031 names in its header, run on a database that used all of
// it: the items and their journal stay as they were, the image before it
// passes its schema check, and a later deploy applies the file again.
func TestLeaseMigrationUndo(t *testing.T) {
	const file = "0031_item_lease.sql"
	ctx := context.Background()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	before := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if b, err := fs.ReadFile(migrations.FS, f); err != nil {
			t.Fatal(err)
		} else if f < file {
			before[f] = &fstest.MapFile{Data: b}
		}
	}
	if _, err := Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	items := itemsvc.Service{Store: Item{Pool: app}, Read: Item{Pool: db.Pool(t, "ultron_ro")}}
	gate := gatesvc.Service{Store: Item{Pool: app}}
	if _, err := su.Exec(ctx, `INSERT INTO project (slug) VALUES ('demo-app')`); err != nil {
		t.Fatal(err)
	}
	// DEMO-2 ended on a pause, which counts no attempt.
	for id, pause := range map[string]string{"DEMO-1": "", "DEMO-2": domain.PauseQuota} {
		itemAdd(t, items, id, itemSpec(), domain.ItemReady)
		itemClaim(t, items, id)
		expire := domain.ItemEvent{ItemID: id, Op: domain.OpExpire, By: domain.PrincipalBrain, Channel: "brain", At: itemLast(t, items, id).At.Add(time.Hour), Data: domain.ItemData{LeaseS: 60, Pause: pause}}
		if err := (Item{Pool: app}).Write(ctx, func(tx domain.ItemTx) error { _, err := tx.Apply(ctx, expire); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := gate.RecordMain(ctx, domain.ClassEdge, domain.MainGate{Project: "demo-app", SHA: gateSHA("a"), CheckName: "gate", Outcome: domain.GateRed}); err != nil || r.Signal == nil || !r.Signal.Filed {
		t.Fatalf("a red main: %+v, %v", r, err)
	}
	if n := itemCount(t, app, "attempts = 1 OR origin_trust = 'edge'"); n != 2 {
		t.Fatalf("%d items used the migration, want 2: nothing here is undone", n)
	}
	rows := func(table string) (sum string) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT md5(string_agg((to_jsonb(t) - 'attempts')::text, '|' ORDER BY to_jsonb(t)::text)) || ':' || count(*) FROM `+table+` t`).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	kept := map[string]string{}
	for _, tb := range []string{"item", "item_event", "signal", "gate_result"} {
		if tableRows(t, su, tb) > 0 {
			kept[tb] = rows(tb)
		}
	}

	src, err := fs.ReadFile(migrations.FS, file)
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := strings.Cut(string(src), "\nSET LOCAL")
	header = strings.Join(strings.Fields(strings.ReplaceAll(header, "\n--", " ")), " ")
	for _, stmt := range []string{"DROP TABLE main_gate", "DROP INDEX item_event_signal_edge_idx", "ALTER TABLE item DROP COLUMN attempts", "DELETE FROM schema_migrations WHERE version = 31"} {
		if !strings.Contains(header, stmt) {
			t.Fatalf("the header no longer names %q:\n%s", stmt, header)
		}
		if tag, err := su.Exec(ctx, stmt); err != nil || strings.HasPrefix(stmt, "DELETE") && tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %v", stmt, tag, err)
		}
	}
	var left int
	if err := su.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_class WHERE relname LIKE 'main_gate%' OR relname = 'item_event_signal_edge_idx')
		+ (SELECT count(*) FROM information_schema.columns WHERE table_name = 'item' AND column_name = 'attempts')`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d objects of 0031 left, %v", left, err)
	}
	for tb, sum := range kept {
		if got := rows(tb); got != sum {
			t.Errorf("%s changed under the undo: %s, was %s", tb, got, sum)
		}
	}
	if err := CheckSchema(ctx, su, before); err != nil {
		t.Errorf("the image before 0031 refuses the schema: %v", err)
	}
	if applied, err := Migrate(ctx, su, migrations.FS); err != nil || !slices.Equal(applied, []string{file}) {
		t.Fatalf("a later deploy: applied %v, %v", applied, err)
	}
	if n := itemCount(t, su, "attempts <> 0"); n != 0 {
		t.Errorf("%d items kept attempts", n)
	}
	// attempts is a fold of the journal, so the undo costs exactly that drift.
	if c, err := items.Check(ctx); !slices.Equal(c.Drifted, []string{"DEMO-1"}) {
		t.Errorf("after the second apply: %+v, %v; want only the item whose attempts were dropped", c, err)
	}

	_, fix, ok := strings.Cut(header, "set it from the journal: ")
	if !ok || !strings.HasPrefix(fix, "UPDATE item i SET attempts") {
		t.Fatalf("the header names no statement that sets attempts:\n%s", header)
	}
	fixed := func(when string, want int) {
		t.Helper()
		if _, err := su.Exec(ctx, fix); err != nil {
			t.Fatal(err)
		}
		it, err := items.Get(ctx, "DEMO-1")
		if verr := items.Verify(ctx); err != nil || verr != nil || it.Attempts != want {
			t.Errorf("%s: %d attempts, %v, %v; want %d and no drift", when, it.Attempts, err, verr, want)
		}
	}
	fixed("after the second apply", 1)
	// A rollback of the image alone: its unblock writes no attempts, so the
	// row keeps the 1 that this image's fold resets.
	itemMove(t, items, itOperator, "DEMO-1", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockCapability, Reason: "r"}, domain.ItemBlocked)
	itemMove(t, items, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{}, domain.ItemReady)
	if _, err := su.Exec(ctx, `UPDATE item SET attempts = 1 WHERE id = 'DEMO-1'`); err != nil {
		t.Fatal(err)
	}
	if c, err := items.Check(ctx); !slices.Equal(c.Drifted, []string{"DEMO-1"}) {
		t.Errorf("after an older image's unblock: %+v, %v; want DEMO-1 to drift", c, err)
	}
	fixed("after an older image's unblock", 0)
}
