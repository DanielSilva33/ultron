package postgres

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// everything a label must leave alone: every row of the four tables, without
// the item columns.
func unlabelled(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT 'run ' || id, (to_jsonb(r) - '{item_ref,item_id,item_key,round}'::text[])::text FROM agent_run r
UNION ALL SELECT 'session ' || id, to_jsonb(s)::text FROM session s
UNION ALL SELECT 'project ' || slug, to_jsonb(p)::text FROM project p
UNION ALL SELECT 'host ' || id, to_jsonb(h)::text FROM host h
UNION ALL SELECT 'event ' || event_id, (to_jsonb(e) - '{id,ingested_at}'::text[])::text FROM run_event e`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A label dated hours before its run, wherever it lands among the run's own
// events, sets the item and no time, status or end.
func TestLabelMovesNothingButTheItem(t *testing.T) {
	ctx := context.Background()
	at := func(ts time.Time, e domain.SpoolEvent) domain.SpoolEvent { e.TS = ts; return e }
	old, late := t0.Add(-5*time.Hour), t0.Add(5*time.Hour)
	label := func(ts time.Time) domain.SpoolBatch {
		return domain.SpoolBatch{Host: "mac-1", HostKind: "mac", File: "labels.jsonl", Labels: true, Events: []domain.SpoolEvent{
			at(ts, ev(90, "SubagentStart", "orch", "a", std(func(e *domain.SpoolEvent) { e.Desc, e.Cwd, e.Model = "| DEMO-1 run b", "elsewhere", "other" }))),
			at(ts, ev(91, "SessionStart", "orch", "", std(func(e *domain.SpoolEvent) { e.Source, e.Item = "startup", "DEMO-2" }))),
			at(ts, ev(92, "SubagentStart", "orch", "ghost", std(func(e *domain.SpoolEvent) { e.Desc = "| DEMO-1" }))),
			at(ts, ev(93, "SubagentStart", "orch", "low", std(func(e *domain.SpoolEvent) { e.Desc = "| DEMO-1" }))),
		}}
	}
	evs := []domain.SpoolEvent{
		// Its first start seen says nothing of its item (StartNamesItem).
		ev(1, "SessionStart", "orch", "", std(func(e *domain.SpoolEvent) { e.Source = "compact" })),
		ev(2, "SubagentStart", "orch", "a", std(nil)),
		ev(3, "SubagentStart", "orch", "low", func(e *domain.SpoolEvent) { e.Project, e.Tier = "demo-low", domain.TierTelemetry }),
		ev(4, "PostToolUse", "orch", "a", std(func(e *domain.SpoolEvent) { e.Tool = "Bash" })),
		ev(5, domain.BackfillEndHook, "orch", "a", std(nil)), // killed: a later start would revive it
	}
	play := func(cut int, l *domain.SpoolBatch) *pgxpool.Pool {
		app, _ := appDB(t)
		p := Projector{Pool: app}
		send := func(b domain.SpoolBatch) domain.IngestResult {
			res, err := p.Project(ctx, b)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		send(batch(evs[:cut], 0, 1))
		if l != nil {
			if r := send(*l); r.Accepted != 2 || r.Duplicate != 2 || len(r.NewIDs) != 0 {
				t.Errorf("cut %d: label %+v, want 2 set, 2 left, none announced", cut, r)
			}
			if r := send(*l); r.Accepted != 0 || r.Duplicate != 4 {
				t.Errorf("cut %d: the label again %+v, want a no-op", cut, r)
			}
		}
		send(batch(evs[cut:], 1, 2))
		send(batch(evs, 0, 2))
		return app
	}
	bare := play(len(evs), nil)
	want, items := unlabelled(t, bare), map[string]string{"orch": "DEMO-2/-", "a": "DEMO-1/-/run b", "low": "-/-"}
	for _, ts := range []time.Time{old, late} {
		for cut := 3; cut <= len(evs); cut++ {
			l := label(ts)
			app := play(cut, &l)
			name := fmt.Sprintf("label at %s after %d events", ts.Format(time.TimeOnly), cut)
			if got := unlabelled(t, app); !maps.Equal(got, want) {
				for k := range got {
					if got[k] != want[k] {
						t.Errorf("%s: %s\n got %s\nwant %s", name, k, got[k], want[k])
					}
				}
				for k := range want {
					if _, ok := got[k]; !ok {
						t.Errorf("%s: %s is gone", name, k)
					}
				}
			}
			if got := runItems(t, app); !maps.Equal(got, items) {
				t.Errorf("%s: items %v, want %v", name, got, items)
			}
		}
	}
}

// A label for a run whose item has a row links it, as a start does.
func TestLabelLinksTheItem(t *testing.T) {
	app, _ := appDB(t)
	seedItem(t, app, "DEMO-1")
	p := Projector{Pool: app}
	start := ev(2, "SubagentStart", "orch", "a", std(nil))
	if _, err := p.Project(context.Background(), batch([]domain.SpoolEvent{start}, 0, 1)); err != nil {
		t.Fatal(err)
	}
	start.Desc = "| DEMO-1"
	if _, err := p.Project(context.Background(), domain.SpoolBatch{Labels: true, Events: []domain.SpoolEvent{start}}); err != nil {
		t.Fatal(err)
	}
	if got := runItems(t, app)["a"]; got != "DEMO-1/DEMO-1" {
		t.Errorf("a: %s", got)
	}
}
