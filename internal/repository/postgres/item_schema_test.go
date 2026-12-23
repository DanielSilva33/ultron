package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// 0025 on a real server: the journal is append-only for the brain, the
// read role writes nothing, and the table refuses what the domain refuses.
func TestItemSchemaGrantsAndChecks(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	su := db.Pool(t, "")
	if _, err := Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		role, table, priv string
		want              bool
	}{
		{"ultron_app", "item_event", "INSERT", true},
		{"ultron_app", "item_event", "UPDATE", false},
		{"ultron_app", "item_event", "DELETE", false},
		{"ultron_app", "item", "UPDATE", true},
		{"ultron_app", "item", "DELETE", false},
		{"ultron_app", "item_counter", "UPDATE", true},
		{"ultron_ro", "item", "SELECT", true},
		{"ultron_ro", "item", "INSERT", false},
		{"ultron_ro", "item_event", "SELECT", true},
		{"ultron_ro", "item_event", "INSERT", false},
	} {
		var got bool
		if err := su.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, c.role, c.table, c.priv).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s %s on %s = %v, %v; want %v", c.role, c.priv, c.table, got, err, c.want)
		}
	}

	// The board left sessions, and so did its index; its neighbour stays.
	var gone, kept bool
	if err := su.QueryRow(ctx, `SELECT to_regclass('session_item_seen_idx') IS NULL, to_regclass('session_project_seen_idx') IS NOT NULL`).Scan(&gone, &kept); err != nil || !gone || !kept {
		t.Errorf("session_item_seen_idx gone %v, session_project_seen_idx kept %v, %v", gone, kept, err)
	}

	app := db.Pool(t, "ultron_app")
	const ins = `INSERT INTO item (id, project, kind, title, state, origin_trust, checks, landed_sha, goal, accept, class, approved_at, created_at, updated_at, last_seq)
		VALUES ($1, 'demo-app', $2, 't', $3, 'agent', $4, $5, 'g', 'a', 'small', now(), now(), now(), 1)`
	sha := strings.Repeat("a", 40)
	if _, err := app.Exec(ctx, ins, "DEMO-1", "task", "done", []string{"check", "unit.fast"}, &sha); err != nil {
		t.Fatalf("positive anchor: %v", err)
	}
	for name, c := range map[string]struct {
		args []any
		want string
	}{
		"a shell string as a check": {[]any{"DEMO-2", "task", "backlog", []string{"go test ./... && rm -rf /"}, nil}, "item_checks_check"},
		"an upper-case check":       {[]any{"DEMO-3", "task", "backlog", []string{"check", "Deploy"}, nil}, "item_checks_check"},
		"done with no landed sha":   {[]any{"DEMO-4", "task", "done", []string{"check"}, nil}, "item_done_landed"},
		"an epic that runs":         {[]any{"DEMO-5", "epic", "running", []string{"check"}, nil}, "item_kind_state"},
		"a lower-case id":           {[]any{"demo-6", "task", "backlog", []string{}, nil}, "item_id_check"},
	} {
		if _, err := app.Exec(ctx, ins, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want a violation of %s", name, err, c.want)
		}
	}
	// Work without the operator's yes or with a hole in the spec, and a
	// block that does not say where it goes back to. DEMO-1 is the anchor.
	for set, want := range map[string]string{
		`approved_at = NULL`:                  "item_worked",
		`goal = ''`:                           "item_worked",
		`accept = ''`:                         "item_worked",
		`class = NULL`:                        "item_worked",
		`checks = '{}'`:                       "item_worked",
		`state = 'ready', approved_at = NULL`: "item_worked",
		`state = 'blocked'`:                   "item_block_from",
		`state = 'blocked', block_from = 'proposed'`: "item_block_from_check",
	} {
		if _, err := app.Exec(ctx, `UPDATE item SET `+set+` WHERE id = 'DEMO-1'`); err == nil || !strings.Contains(err.Error(), `"`+want+`"`) {
			t.Errorf("%s: %v; want a violation of %s", set, err, want)
		}
	}
	// The identity column needs no sequence grant.
	var seq int64
	if err := app.QueryRow(ctx, `INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		VALUES ('DEMO-1', 'add', 'brain', 'code', 'backlog', '{}', now()) RETURNING seq`).Scan(&seq); err != nil || seq < 1 {
		t.Fatalf("journal append: seq %d, %v", seq, err)
	}
	if _, err := app.Exec(ctx, `UPDATE item_event SET by = 'operator'`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("the brain rewrote the journal: %v", err)
	}
}
