package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// holdRun locks one run from a transaction of its own until release.
func holdRun(t *testing.T, pool *pgxpool.Pool, id string) (pid uint32, release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if tag, err := tx.Exec(ctx, `SELECT FROM agent_run WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %v, %v", id, tag, err)
	}
	return tx.Conn().PgConn().PID(), func() {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// blockedBy waits until a backend waits for pid's lock, and returns it.
func blockedBy(t *testing.T, su *pgxpool.Pool, pid uint32) uint32 {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var w *int32
		if err := su.QueryRow(context.Background(), `SELECT min(pid) FROM pg_stat_activity
			WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid))`, int32(pid)).Scan(&w); err != nil {
			t.Fatal(err)
		}
		if w != nil {
			return uint32(*w)
		}
		if time.Now().After(deadline) {
			t.Fatalf("nothing waits for backend %d", pid)
		}
	}
}

// A new item and a batch that share runs, stored or named in an order that
// is not the id order: whoever comes second waits, and both commit.
func TestItemAndBatchLockRunsInOneOrder(t *testing.T) {
	for _, c := range []struct {
		name           string
		stored, events []string
		itemFirst      bool
	}{
		{"batch first", []string{"a", "c", "m"}, []string{"c", "m", "a"}, false},
		{"item first", []string{"c", "m", "a"}, []string{"a", "c"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, su := appDB(t)
			ctx := context.Background()
			p := Projector{Pool: app}
			for i, id := range c.stored {
				if _, err := p.Project(ctx, batch([]domain.SpoolEvent{spawn(i+1, id, "x | DEMO-1")}, 0, 1)); err != nil {
					t.Fatal(err)
				}
			}
			var evs []domain.SpoolEvent
			for i, id := range c.events {
				evs = append(evs, ev(20+i, "PostToolUse", "orch", id, std(nil)))
			}
			done := make(chan error, 2)
			steps := []func(){
				func() {
					_, err := p.Project(ctx, batch(evs, 0, 1))
					done <- err
				},
				func() {
					done <- Item{Pool: app}.Write(ctx, func(tx domain.ItemTx) error {
						_, err := tx.Apply(ctx, domain.ItemEvent{ItemID: "DEMO-1", Op: domain.OpPropose, By: "agent", Channel: "cli", At: t0,
							Data: domain.ItemData{Kind: domain.ItemTask, Project: "demo-app", Title: strp("t")}})
						return err
					})
				},
			}
			if c.itemFirst {
				slices.Reverse(steps)
			}
			pid, release := holdRun(t, su, "m")
			go steps[0]()
			first := blockedBy(t, su, pid)
			go steps[1]()
			blockedBy(t, su, first)
			release()
			for range steps {
				if err := <-done; err != nil {
					t.Errorf("a writer failed: %v", err)
				}
			}
			got := runItems(t, app)
			for _, id := range c.stored {
				if got[id] != "DEMO-1/DEMO-1" {
					t.Errorf("%s: %s, want it linked", id, got[id])
				}
			}
		})
	}
}

// Before its first write a batch holds every stored run it may touch, and
// no other.
func TestBatchLocksItsRunsUpFront(t *testing.T) {
	for _, c := range []struct {
		name, last string // last: the highest id the batch locks
		ev         domain.SpoolEvent
		free       []string
	}{
		{"an agent's event", "s1", ev(20, "PostToolUse", "s1", "b", std(nil)), []string{"a", "z1"}},
		{"a session's end", "s1", ev(20, "SessionEnd", "s1", "", std(nil)), []string{"z1"}},
		{"a downgrade", "z1", ev(20, "PostToolUse", "z1", "", func(e *domain.SpoolEvent) { e.Tier = domain.TierTelemetry }), []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, su := appDB(t)
			ctx := context.Background()
			p := Projector{Pool: app}
			if _, err := p.Project(ctx, batch([]domain.SpoolEvent{ev(1, "SessionStart", "z1", "", std(nil)),
				ev(2, "SubagentStart", "s1", "b", std(nil)), ev(3, "SubagentStart", "s1", "a", std(nil))}, 0, 1)); err != nil {
				t.Fatal(err)
			}
			pid, release := holdRun(t, su, c.last)
			done := make(chan error, 1)
			go func() {
				_, err := p.Project(ctx, batch([]domain.SpoolEvent{c.ev}, 0, 1))
				done <- err
			}()
			blockedBy(t, su, pid)
			rows, err := su.Query(ctx, `SELECT id FROM agent_run ORDER BY id FOR NO KEY UPDATE SKIP LOCKED`)
			if err != nil {
				t.Fatal(err)
			}
			free, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(free, c.free) {
				t.Errorf("free while the batch waits: %v, %v; want %v", free, err, c.free)
			}
			release()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// The reaper never waits: a run a batch holds is active, and is judged on
// the next tick.
func TestReaperSkipsAHeldRun(t *testing.T) {
	app, su := appDB(t)
	if _, err := (Projector{Pool: app}).Project(context.Background(), batch([]domain.SpoolEvent{
		ev(1, "SessionStart", "s1", "", nil), ev(2, "SubagentStart", "s1", "a", nil)}, 0, 1)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cut := domain.ReapCutoffs{Quiet: at(30), OpenTool: at(30)}
	_, release := holdRun(t, su, "a")
	for _, want := range []string{"s1", "a"} {
		res, err := Reaper{Pool: app}.Reap(ctx, cut)
		if err != nil || !slices.Equal(res.IDs, []string{want}) {
			t.Fatalf("reaped %v, %v; want %s", res.IDs, err, want)
		}
		if want == "s1" {
			release()
		}
	}
}
