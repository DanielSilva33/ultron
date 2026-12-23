package postgres

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// migrationsBefore is the embedded set without migration name and after.
func migrationsBefore(t *testing.T, name string) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f >= name {
			continue
		}
		b, err := fs.ReadFile(migrations.FS, f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = &fstest.MapFile{Data: b}
	}
	return out
}

// Rows written before 0007 read claude-code with no backend, and the
// harness CHECK rejects a value outside the closed set on every table.
func TestMigrationHarnessDefaultsAndCheck(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	admin := db.Pool(t, "")
	if _, err := Migrate(ctx, admin, migrationsBefore(t, "0007")); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	// Raw SQL: today's projector writes columns 0006 does not have.
	if _, err := app.Exec(ctx, `
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO project (slug, host_id) VALUES ('demo-app', 'mac-1');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s-old', 'demo-app', 'mac-1', now(), now());
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen)
		VALUES ('s-old', 's-old', 'demo-app', 'mac-1', 'main', 'running', now(), 'e1', now(), now()),
		       ('a-old', 's-old', 'demo-app', 'mac-1', 'subagent', 'running', now(), 'e2', now(), now());
		INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
			cache_creation_tokens, cache_read_tokens) VALUES ('msg_old', 'mac-1', 's-old', 'claude-x', now(), 1, 1, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(ctx, admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT harness, backend FROM session WHERE id = 's-old'`,
		`SELECT harness, backend FROM agent_run WHERE id = 's-old'`,
		`SELECT harness, backend FROM agent_run WHERE id = 'a-old'`,
		`SELECT harness, backend FROM api_usage WHERE message_id = 'msg_old'`,
	} {
		var h string
		var b *string
		if err := app.QueryRow(ctx, q).Scan(&h, &b); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if h != "claude-code" || b != nil {
			t.Errorf("%s: harness=%q backend=%v", q, h, b)
		}
	}
	for _, q := range []string{
		`UPDATE session SET harness = 'gemini-cli' WHERE id = 's-old'`,
		`UPDATE agent_run SET harness = 'gemini-cli' WHERE id = 's-old'`,
		`UPDATE api_usage SET harness = 'gemini-cli' WHERE message_id = 'msg_old'`,
	} {
		if _, err := app.Exec(ctx, q); err == nil || !strings.Contains(err.Error(), "harness_check") {
			t.Errorf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		`UPDATE session SET harness = 'codex' WHERE id = 's-old'`,
		`UPDATE api_usage SET harness = 'codex' WHERE message_id = 'msg_old'`,
	} {
		if _, err := app.Exec(ctx, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// The projector stamps harness and backend on session and runs; the first
// backend seen sticks and a later event without one keeps it. Usage rows
// carry theirs, and the read API returns both.
func TestProjectorCarriesHarnessAndBackend(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	p := Projector{Pool: app}
	codex := func(b domain.Backend) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Harness, e.Backend = domain.HarnessCodex, b }
	}
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{
		ev(1, "SessionStart", "s-cdx", "", codex(domain.BackendOllama)),
		ev(2, "SubagentStart", "s-cdx", "a-cdx", codex(domain.BackendOllama)),
		ev(3, "SessionStart", "s-cc", "", nil),
		// last in the batch: an unlabelled event must not clear the label
		ev(4, "PreToolUse", "s-cdx", "", codex("")),
		ev(5, "PreToolUse", "s-cdx", "a-cdx", codex("")),
	}, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{
		{MessageID: "msg_cdx", Model: "demo-model", Session: "s-cdx", TS: t0, Input: 3, Harness: domain.HarnessCodex, Backend: domain.BackendOllama},
		{MessageID: "msg_cc", Model: "claude-x", Session: "s-cc", TS: t0, Input: 3},
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		`SELECT harness, COALESCE(backend, '') FROM session WHERE id = 's-cdx'`:             {"codex", "ollama"},
		`SELECT harness, COALESCE(backend, '') FROM agent_run WHERE id = 's-cdx'`:           {"codex", "ollama"},
		`SELECT harness, COALESCE(backend, '') FROM agent_run WHERE id = 'a-cdx'`:           {"codex", "ollama"},
		`SELECT harness, COALESCE(backend, '') FROM session WHERE id = 's-cc'`:              {"claude-code", ""},
		`SELECT harness, COALESCE(backend, '') FROM api_usage WHERE message_id = 'msg_cdx'`: {"codex", "ollama"},
		`SELECT harness, COALESCE(backend, '') FROM api_usage WHERE message_id = 'msg_cc'`:  {"claude-code", ""},
	}
	for q, w := range want {
		var h, b string
		if err := app.QueryRow(ctx, q).Scan(&h, &b); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if [2]string{h, b} != w {
			t.Errorf("%s: %s/%s, want %v", q, h, b, w)
		}
	}

	rd := Reader{Pool: ro}
	runs, err := rd.Runs(ctx, api.RunFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range runs {
		b := ""
		if r.Backend != nil {
			b = *r.Backend
		}
		got[r.ID] = r.Harness + "/" + b
	}
	if got["s-cdx"] != "codex/ollama" || got["a-cdx"] != "codex/ollama" || got["s-cc"] != "claude-code/" {
		t.Errorf("runs: %v", got)
	}
	sessions, err := rd.Sessions(ctx, "demo-app", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.ID == "s-cdx" && (s.Harness != "codex" || s.Backend == nil || *s.Backend != "ollama") {
			t.Errorf("session: %+v", s)
		}
	}
}
