package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// A message wakes a finished agent: its next event makes it live again,
// whatever order the events arrive in, and its next stop ends it.
func TestAWokenAgentIsLiveAgain(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	p, n := Projector{Pool: app}, 0
	project := func(evs ...domain.SpoolEvent) {
		t.Helper()
		if _, err := p.Project(ctx, batch(evs, int64(n), int64(n+1))); err != nil {
			t.Fatal(err)
		}
		n++
	}
	live := func(id string) bool {
		t.Helper()
		var ok bool
		if err := app.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_run r WHERE r.id = $1 AND `+liveRun+`$2)`, id, at(-60)).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	ended := func(id string) *time.Time {
		t.Helper()
		var at *time.Time
		if err := app.QueryRow(ctx, `SELECT ended_at FROM agent_run WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	life := func(s, a string, i int) []domain.SpoolEvent {
		return []domain.SpoolEvent{ev(i, "SubagentStart", s, a, nil), ev(i+1, "SubagentStop", s, a, nil), ev(i+40, "PreToolUse", s, a, nil)}
	}
	fwd, back := life("s-w", "a-fwd", 100), life("s-w", "a-back", 200)
	slices.Reverse(back)
	for _, e := range append(fwd[:2:2], back[:2]...) {
		project(e)
	}
	if live("a-fwd") || ended("a-fwd") == nil {
		t.Fatal("anchor: a stopped agent must not be live")
	}
	project(fwd[2])
	project(back[2])
	for _, id := range []string{"a-fwd", "a-back"} {
		if !live(id) || ended(id) != nil {
			t.Errorf("%s: woken, but live %v ended %v", id, live(id), ended(id))
		}
	}
	project(ev(300, "SubagentStop", "s-w", "a-fwd", nil))
	if e := ended("a-fwd"); live("a-fwd") || e == nil || !e.Equal(at(300)) {
		t.Errorf("stopped again: live %v ended %v, want ended at %v", live("a-fwd"), e, at(300))
	}
}
