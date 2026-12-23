package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// BackfillEnd closes a historical run as killed at its own ts, main or
// subagent, and a later live event revives it like a reaper kill. Backfill
// batches share one cursor that no day file reads.
func TestProjectorBackfillEndKillsAndRevives(t *testing.T) {
	app, _ := appDB(t)
	p, ctx := Projector{Pool: app}, context.Background()
	evs := []domain.SpoolEvent{
		ev(1, "SubagentStart", "s-bf", "a-bf", nil), ev(3, domain.BackfillEndHook, "s-bf", "a-bf", nil),
		ev(2, "SessionStart", "s-bf", "", nil), ev(5, domain.BackfillEndHook, "s-bf", "", nil),
	}
	day := batch([]domain.SpoolEvent{ev(30, "SessionStart", "s-live", "", nil)}, 0, 700)
	if _, err := p.Project(ctx, day); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		b := batch(evs, 0, 400)
		b.File = "backfill.jsonl"
		res, err := p.Project(ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		if res.Cursor != 400 || res.Accepted != 4*(1-i) {
			t.Fatalf("pass %d: %+v", i, res)
		}
	}
	var dayCursor int64
	if err := app.QueryRow(ctx, `SELECT byte_offset FROM ingest_cursor WHERE file = $1`, day.File).Scan(&dayCursor); err != nil || dayCursor != 700 {
		t.Fatalf("day cursor %d %v", dayCursor, err)
	}
	run := func(id string) (status string, ended *time.Time, last time.Time) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT status, ended_at, last_seen FROM agent_run WHERE id = $1`, id).Scan(&status, &ended, &last); err != nil {
			t.Fatal(err)
		}
		return
	}
	for id, end := range map[string]int{"s-bf": 5, "a-bf": 3} {
		if st, ended, last := run(id); st != "killed" || ended == nil || !ended.Equal(at(end)) || !last.Equal(at(end)) {
			t.Errorf("%s: %s ended %v last %v, want killed at %v", id, st, ended, last, at(end))
		}
	}
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(9, "UserPromptSubmit", "s-bf", "", nil)}, 700, 800)); err != nil {
		t.Fatal(err)
	}
	if st, ended, _ := run("s-bf"); st != "running" || ended != nil {
		t.Errorf("a newer live event must revive a backfilled run: %s %v", st, ended)
	}
}

// A run the hooks capture between the backfill's lookup and its send: the
// older BackfillEnd loses, so the run stays running with no ended_at, and the
// next live event still moves it.
func TestProjectorLosingBackfillEndKeepsEndedAt(t *testing.T) {
	app, _ := appDB(t)
	p, ctx := Projector{Pool: app}, context.Background()
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(10, "SessionStart", "s-race", "", nil)}, 0, 100)); err != nil {
		t.Fatal(err)
	}
	b := batch([]domain.SpoolEvent{ev(2, "SessionStart", "s-race", "", nil), ev(5, domain.BackfillEndHook, "s-race", "", nil)}, 0, 200)
	b.File = "backfill.jsonl"
	if _, err := p.Project(ctx, b); err != nil {
		t.Fatal(err)
	}
	run := func() (status string, ended *time.Time, started time.Time) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT status, ended_at, started_at FROM agent_run WHERE id = 's-race'`).Scan(&status, &ended, &started); err != nil {
			t.Fatal(err)
		}
		return
	}
	if st, ended, started := run(); st != "running" || ended != nil || !started.Equal(at(2)) {
		t.Errorf("after a losing BackfillEnd: %s ended %v started %v", st, ended, started)
	}
	if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(12, "Stop", "s-race", "", nil)}, 100, 200)); err != nil {
		t.Fatal(err)
	}
	if st, ended, _ := run(); st != "idle" || ended != nil {
		t.Errorf("a later live event must flow: %s ended %v", st, ended)
	}
}
