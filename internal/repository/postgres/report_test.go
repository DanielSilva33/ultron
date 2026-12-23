package postgres

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/report"
	searchsvc "github.com/DanielSilva33/ultron/internal/service/search"
)

func TestWeekReportCounts(t *testing.T) {
	ctx := context.Background()
	su, app, ro := docsDB(t)
	p := Docs{Pool: app}
	upsert(t, p, "notes/old.md", "project:demo-app", "# Old\n\nkept as it was\n")
	upsert(t, p, "notes/new.md", "project:demo-app", "# New\n\nfresh\n\n## Odd\n\nset aside\n")
	upsert(t, p, "notes/gone.md", "project:demo-app", "# Gone\n\nremoved later\n")
	upsert(t, p, "bill/a.md", "project:demo-billing", "# Bill\n\nother project\n")
	if _, err := p.RemoveDocs(ctx, "notes", []string{"notes/gone.md"}); err != nil {
		t.Fatal(err)
	}
	seedTurns(t, app, func(*domain.Turn) {},
		func(r *domain.Turn) { r.TS = r.TS.Add(-time.Hour) },
		func(r *domain.Turn) { r.Status = domain.TurnQuarantined },
		func(r *domain.Turn) { r.Project = "demo-billing" })
	// A root switched off, not purged yet, with a section set aside.
	upsert(t, p, "off/a.md", "project:demo-app", "# Off\n\nstill stored\n\n## Odd\n\nset aside\n")
	roots := domain.DocRoots{"notes": {Scope: "project:demo-app"}, "bill": {Scope: "project:demo-billing"}}
	since := turnRow("x").TS
	if _, err := su.Exec(ctx, `
		UPDATE doc SET indexed_at = CASE path WHEN 'notes/old.md' THEN $1::timestamptz - interval '1 day' ELSE $1::timestamptz END;`, since); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `
		UPDATE chunk SET status = 'quarantined' WHERE slug = 'odd';
		INSERT INTO project (slug) VALUES ('demo-app');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'demo-app', 'mac-1', now(), now());
		INSERT INTO item (id, project, kind, title, state, origin_trust, class, created_at, updated_at, last_seq)
		VALUES ('DEMO-1', 'demo-app', 'task', 't', 'backlog', 'operator', 'build', now(), now(), 1),
			('DEMO-2', 'demo-app', 'task', 't', 'backlog', 'operator', NULL, now(), now(), 2);
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_id)
		SELECT 'r' || g, 's1', 'demo-app', 'mac-1', 'subagent', 'done', now(), '', CASE g WHEN 3 THEN '2026-11-01' ELSE '2026-12-02' END::timestamptz, now(),
			CASE g WHEN 2 THEN 'DEMO-2' ELSE 'DEMO-1' END FROM generate_series(1, 4) g;
		INSERT INTO api_usage (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, host_id, message_id, model, session_id, agent_id, ts)
		SELECT 100, 20, 3, 4, 'mac-1', 'm' || g, 'opus', 's1', 'r' || g, now() FROM generate_series(1, 4) g`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		project                              string
		docs, changed, sections, turns, held int
		tokens                               []api.ClassTokens
	}{
		{"demo-app", 2, 1, 1, 2, 1, []api.ClassTokens{{Class: "build", Tokens: 254}, {Tokens: 127}}},
		{"demo-billing", 1, 1, 0, 1, 0, nil},
		{"", 3, 2, 1, 3, 1, []api.ClassTokens{{Class: "build", Tokens: 254}, {Tokens: 127}}},
	} {
		w, err := Reader{Pool: ro}.WeekReport(ctx, c.project, since, roots)
		if err != nil {
			t.Fatal(err)
		}
		if w.Docs != c.docs || w.DocsChanged != c.changed || w.QuarantinedSections != c.sections || w.Turns != c.turns || w.QuarantinedTurns != c.held {
			t.Errorf("%q: %+v, want %+v", c.project, w, c)
		}
		if len(w.Tokens) != len(c.tokens) {
			t.Errorf("%q: tokens %+v, want %+v", c.project, w.Tokens, c.tokens)
			continue
		}
		for i := range c.tokens {
			if w.Tokens[i] != c.tokens[i] {
				t.Errorf("%q: tokens %+v, want %+v", c.project, w.Tokens, c.tokens)
			}
		}
	}
}

// A run counts for its item's project, whatever project it sits in. One whose
// item has no row counts for its own, apart from the classes.
func TestWeekTokensFollowTheItem(t *testing.T) {
	ctx := context.Background()
	su, _, ro := docsDB(t)
	if _, err := su.Exec(ctx, `
		INSERT INTO project (slug) VALUES ('Demo-App'), ('demo-billing');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'Demo-App', 'mac-1', now(), now()), ('s2', 'Demo-App', 'mac-1', now(), now());
		INSERT INTO item (id, project, kind, title, state, origin_trust, class, created_at, updated_at, last_seq)
		VALUES ('BILL-1', 'demo-billing', 'task', 't', 'backlog', 'operator', 'build', now(), now(), 1),
			('BILL-2', 'demo-billing', 'task', 't', 'backlog', 'operator', NULL, now(), now(), 2);
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_key, item_id)
		SELECT v.id, v.session, 'Demo-App', 'mac-1', v.kind, 'done', now(), '', now(), now(), v.ref, '1', (SELECT i.id FROM item i WHERE i.id = v.ref)
		FROM (VALUES ('r1', 's1', 'subagent', 'BILL-1'), ('r2', 's1', 'subagent', 'BILL-2'), ('r3', 's1', 'subagent', 'PLAN-7'), ('r4', 's1', 'subagent', NULL), ('s1', 's1', 'main', 'PLAN-8'),
			('s2', 's2', 'main', 'PLAN-9'), ('r5', 's2', 'subagent', NULL)) v (id, session, kind, ref);
		INSERT INTO api_usage (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, host_id, message_id, model, session_id, agent_id, ts)
		SELECT v.n, 0, 0, 0, 'mac-1', 'm' || v.n, 'opus', v.session, v.agent, now()
		FROM (VALUES (1, 's1', 'r1'), (20, 's1', 'r2'), (300, 's1', 'r3'), (4000, 's1', 'r4'), (50000, 's1', NULL), (600000, 's2', NULL), (7000000, 's2', 'r5')) v (n, session, agent)`); err != nil {
		t.Fatal(err)
	}
	// r4 and r5 name no item; s1 launched agents for others, so its label stands
	// for nothing. s2 worked itself, and counts without what its agent used.
	for project, want := range map[string][]api.ClassTokens{
		"demo-billing": {{Tokens: 20}, {Class: "build", Tokens: 1}},
		"demo-app":     {{NoItem: true, Tokens: 600300}},
		"":             {{NoItem: true, Tokens: 600300}, {Tokens: 20}, {Class: "build", Tokens: 1}},
		"demo":         nil,
	} {
		w, err := Reader{Pool: ro}.WeekReport(ctx, project, time.Now().Add(-time.Hour), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(w.Tokens)+len(want) > 0 && !reflect.DeepEqual(w.Tokens, want) {
			t.Errorf("%q: tokens %+v, want %+v", project, w.Tokens, want)
		}
	}
}

// The real search over a fixture store finds what was recorded the day
// before; nothing of another day, root or status is asked for.
func TestProbeFindsYesterday(t *testing.T) {
	ctx := context.Background()
	su, app, ro := docsDB(t)
	p := Docs{Pool: app}
	for i, w := range []string{"rotation", "billing", "harbour", "lantern"} {
		upsert(t, p, fmt.Sprintf("notes/%s.md", w), "project:demo-app", fmt.Sprintf("# The %s plan\n\nbody %d of the note\n", w, i))
	}
	for i := range 8 { // enough that a pick without the bound takes one
		upsert(t, p, fmt.Sprintf("notes/today%d.md", i), "project:demo-app", fmt.Sprintf("# The today%d plan\n\nbody\n", i))
	}
	upsert(t, p, "notes/aside.md", "project:demo-app", "# The aside plan\n\nbody\n")
	upsert(t, p, "off/a.md", "project:demo-app", "# The unlisted plan\n\nbody\n")
	seedMemories(t, app, func(m *domain.Memory) { m.Title, m.Scope = "Keep the anchor chain", "project:demo-app" })
	var day time.Time
	if err := su.QueryRow(ctx, `SELECT recorded_at FROM memory`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE doc SET indexed_at = CASE WHEN path LIKE 'notes/today%' THEN $1::timestamptz + interval '1 day' ELSE $1::timestamptz END`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE chunk SET status = 'quarantined' WHERE doc_id = (SELECT id FROM doc WHERE path = 'notes/aside.md')`); err != nil {
		t.Fatal(err)
	}
	rd := Reader{Pool: ro}
	ds := docs.Service{Search: rd, Roots: map[string]string{"notes": "project:demo-app"}}
	svc := report.Service{Store: rd, Search: searchsvc.Service{Docs: ds, Store: rd, Memory: Memory{Pool: ro}}, Roots: ds.Allowed}
	got, err := svc.Probe(ctx, "demo-app", day)
	if err != nil || got.Found != 5 || len(got.Pieces) != 5 {
		t.Fatalf("probe %+v, %v, want 5 of 5", got, err)
	}
	for _, x := range got.Pieces {
		if strings.Contains(x.ID, "today") {
			t.Errorf("asked for %s, recorded a day later", x.ID)
		}
	}
	if again, err := svc.Probe(ctx, "", day); err != nil || !reflect.DeepEqual(again.Pieces, got.Pieces) {
		t.Errorf("the second probe picked %+v, %v, want the same pieces", again.Pieces, err)
	}
	if got.Degraded != api.DegradedNoVector || got.NoRoots {
		t.Errorf("degraded %q, no roots %v: the search had no vector leg and a root", got.Degraded, got.NoRoots)
	}
	hidden := svc
	hidden.Roots = docs.Service{Search: rd}.Allowed
	if none, err := hidden.Probe(ctx, "demo-app", day); err != nil || !none.NoRoots {
		t.Errorf("an empty allowlist: %+v, %v, want no roots", none, err)
	}
	if none, err := svc.Probe(ctx, "demo-billing", day); err != nil || len(none.Pieces) != 0 {
		t.Errorf("another project: %+v, %v", none, err)
	}
}

// A quote is stored as evidence, so the rescan has to read it; most rows
// have none and keep their text.
func TestMemoryTextsHoldTheEvidence(t *testing.T) {
	_, app, ro := docsDB(t)
	canary := scanner.Canaries()[0].Value
	seedMemories(t, app, func(m *domain.Memory) { m.Evidence = "the key is " + canary }, func(*domain.Memory) {})
	texts, err := Reader{Pool: ro}.MemoryTexts(context.Background(), "demo-app")
	if err != nil || len(texts) != 2 || scanner.Scan(texts[0].Text) == "" || !strings.HasPrefix(texts[0].Text, "T\nbody 1\n") || texts[1].Text != "T\nbody 2" {
		t.Errorf("texts = %d, %v", len(texts), err)
	}
}

func TestWeekReportHarvest(t *testing.T) {
	ctx := context.Background()
	su, app, ro := docsDB(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var recs []func(*domain.Memory)
	add := func(n int, at time.Time, origin string) {
		for range n {
			recs = append(recs, func(m *domain.Memory) {
				m.Origin, m.RecordedAt, m.ValidFrom, m.Scope = origin, at, at, "project:demo-app"
			})
		}
	}
	add(2, now.AddDate(0, 0, -29), "harvester")
	recs = append(recs, func(m *domain.Memory) { // his own words, one row of today's
		m.Origin, m.RecordedAt, m.ValidFrom, m.Scope, m.Tags = "harvester", now, now, "project:demo-app", []string{domain.TagProven}
	})
	add(41, now.AddDate(0, 0, -1), "harvester")
	add(40, now.AddDate(0, 0, -2), "harvester") // the budget itself is not over it
	add(41, now.AddDate(0, 0, -4), "harvester") // before the three days
	add(40, now, "harvester")                   // today is not over yet
	add(1, now.AddDate(0, 0, -1), "agent")
	// As old: two rows of a project without a logged search, and one that any
	// project reads.
	for _, scope := range []string{"project:demo-quiet", "project:demo-quiet", "global"} {
		recs = append(recs, func(m *domain.Memory) {
			m.Origin, m.RecordedAt, m.ValidFrom, m.Scope = "harvester", now.AddDate(0, 0, -29), now.AddDate(0, 0, -29), scope
		})
	}
	seedMemories(t, app, recs...)
	if _, err := su.Exec(ctx, `INSERT INTO search_log (at, project, caller, query, query_key, k, result_ids, result_classes, latency_ms)
		VALUES (now(), 'demo-app', 'agent', 'q', 'q', 5, '{}', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO get_log (at, project, caller, what, class) VALUES (now(), 'demo-app', 'agent', $1, 'memory')`, memID(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE memory SET status = 'retired', valid_to = $2 WHERE id = ANY($1)`, []string{memID(2), memID(6)}, now); err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]api.Harvest{
		"demo-app":     {Rows: 165, Week: 163, Proven: 1, OverDays: 1, Retracted: 1, Aged: 2, Used: 1}, // the old row retired today is not of this week
		"demo-quiet":   {Rows: 2, Unlogged: 2},
		"demo-billing": {},
		"":             {Rows: 168, Week: 163, Proven: 1, OverDays: 1, Retracted: 1, Aged: 3, Used: 1, Unlogged: 2},
	} {
		if h, err := (Reader{Pool: ro}).Harvest(ctx, project, now.AddDate(0, 0, -7), now); err != nil || h != want {
			t.Errorf("%q: harvest %+v, %v, want %+v", project, h, err, want)
		}
	}
	texts, err := Reader{Pool: ro}.MemoryTexts(ctx, "")
	if err != nil || len(texts) != 167 || texts[0].ID != memID(1) || !strings.Contains(texts[0].Text, "body") {
		t.Errorf("%d texts, %v, want the 167 active", len(texts), err)
	}
}
