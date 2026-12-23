package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

const sweepLease = domain.DefaultItemLease

// sweepDB is itemDB with one clock for the service and the sweeper, and a
// session to hang runs on.
func sweepDB(t *testing.T) (svc itemsvc.Service, sw *itemsvc.Sweeper, su *pgxpool.Pool, at *time.Time) {
	t.Helper()
	svc, app, su := itemDB(t)
	at = ptr(itemT0)
	now := func() time.Time { return *at }
	svc.Now = now
	sweepExec(t, su, `INSERT INTO project (slug, tier) VALUES ('demo-app', 'full');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'demo-app', 'mac-1', now(), now())`)
	return svc, &itemsvc.Sweeper{Store: Item{Pool: app}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: now, Lease: sweepLease, Hold7d: 55}, su, at
}

func sweepExec(t *testing.T, su *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := su.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func sweepRun(t *testing.T, su *pgxpool.Pool, id, kind, status, item string, seen time.Time) {
	t.Helper()
	sweepExec(t, su, `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_id, item_key)
		VALUES ($1, 's1', 'demo-app', 'mac-1', $2, $3, $5, '', $5, $5, $4, $4, '0')`, id, kind, status, item, seen)
}

func sweepEvent(t *testing.T, su *pgxpool.Pool, run string, ts, received time.Time) {
	t.Helper()
	sweepExec(t, su, `INSERT INTO run_event (event_id, run_id, session_id, project_slug, host_id, ts, type, hook, ingested_at)
		VALUES (gen_random_uuid()::text, $1, 's1', 'demo-app', 'mac-1', $2, 'tool_post', 'PostToolUse', $3)`, run, ts, received)
}

func sweepSample(t *testing.T, su *pgxpool.Pool, minutes int, pct float64, sampled, resets time.Time) {
	t.Helper()
	sweepExec(t, su, `INSERT INTO limit_sample (meter, window_minutes, utilization, resets_at, sampled_at) VALUES ('anthropic-plan', $1, $2, $3, $4)`,
		minutes, pct, resets, sampled)
}

func sweepPass(t *testing.T, sw *itemsvc.Sweeper) domain.SweepResult {
	t.Helper()
	res, err := sw.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestSweepOfALaneClaim: the lane waits with a claim in hand, and only the
// operator's live ok on that item makes such a holder one: a name alone is
// anybody's.
func TestSweepOfALaneClaim(t *testing.T) {
	lane := domain.LaneHolder("0123abcd-0000-4000-8000-000000000000")
	for _, c := range []struct {
		name     string
		holders  []string
		ok       time.Duration // of his, from the claim; 0: none
		attempts int
	}{
		{"the lane under his ok", []string{"someone", lane}, 24 * time.Hour, 0},
		{"the name with no ok", []string{lane}, 0, 1},
		{"his ok ended before the claim did", []string{lane}, sweepLease, 1},
		{"another holder under his ok", []string{lane, "someone"}, 24 * time.Hour, 1},
		{"a name that only begins like it", []string{lane + "-2"}, 24 * time.Hour, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, sw, _, at := sweepDB(t)
			it := itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
			if c.ok > 0 {
				it = itemMove(t, svc, itOperator, "DEMO-1", domain.OpGrant, domain.ItemData{LaneUntil: ptr(at.Add(c.ok))}, domain.ItemReady)
			}
			for i, h := range c.holders {
				if i > 0 {
					itemMove(t, svc, itAgent, "DEMO-1", domain.OpBlock, domain.ItemData{ClaimGen: ptr(it.ClaimGen), BlockKind: domain.BlockNeedsInput, Reason: "which port?"}, domain.ItemBlocked)
					it = itemMove(t, svc, itOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{Answer: "go on"}, domain.ItemReady)
				}
				it = itemMove(t, svc, itAgent, "DEMO-1", domain.OpClaim, domain.ItemData{ClaimGen: ptr(it.ClaimGen), Holder: h}, domain.ItemRunning)
			}
			*at = at.Add(sweepLease)
			sweepPass(t, sw)
			got, err := svc.Get(context.Background(), "DEMO-1")
			if err != nil || got.State != domain.ItemReady || got.Attempts != c.attempts {
				t.Errorf("%s with %d attempts, %v; want ready with %d", got.State, got.Attempts, err, c.attempts)
			}
		})
	}
}

// What the brain knows about the claim decides what its end costs.
func TestSweepLeases(t *testing.T) {
	claimed := itemT0
	in := func(d time.Duration) time.Time { return claimed.Add(d) }
	for _, c := range []struct {
		name     string
		seed     func(t *testing.T, su *pgxpool.Pool)
		state    domain.ItemState
		attempts int
		pause    string
	}{
		{"nobody", func(*testing.T, *pgxpool.Pool) {}, domain.ItemReady, 1, ""},
		{"a live run", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "r1", "subagent", "running", "DEMO-1", in(time.Minute))
			sweepRun(t, su, "r2", "subagent", "limit_hit", "DEMO-1", in(2*time.Minute))
		}, domain.ItemRunning, 0, ""},
		{"a live run of another item", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "r1", "subagent", "running", "DEMO-2", in(time.Minute))
		}, domain.ItemReady, 1, ""},
		{"an orchestrator", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "s1", "main", "running", "DEMO-1", in(time.Minute))
			sweepRun(t, su, "r1", "subagent", "done", "DEMO-2", in(time.Minute))
		}, domain.ItemReady, 1, ""},
		{"handed back", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "r1", "subagent", "done", "DEMO-1", in(time.Minute))
		}, domain.ItemReady, 1, ""},
		{"limit hit", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "r1", "subagent", "limit_hit", "DEMO-1", in(time.Minute))
		}, domain.ItemReady, 0, domain.PauseQuota},
		{"waits for a human", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "s1", "main", "idle", "DEMO-1", in(time.Minute))
		}, domain.ItemReady, 0, domain.PauseWaiting},
		{"limit hit in an older round", func(t *testing.T, su *pgxpool.Pool) {
			sweepRun(t, su, "r1", "subagent", "limit_hit", "DEMO-1", in(-time.Minute))
		}, domain.ItemReady, 1, ""},
		{"5h at the hold", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 300, 90, in(30*time.Minute), in(2*time.Hour))
			sweepSample(t, su, 300, 2, in(40*time.Minute), in(5*time.Hour))
		}, domain.ItemReady, 0, domain.PauseQuota},
		{"5h under the hold", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 300, 89.9, in(30*time.Minute), in(2*time.Hour))
		}, domain.ItemReady, 1, ""},
		{"5h at the hold since before the claim", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 300, 97, in(-10*time.Minute), in(time.Minute))
		}, domain.ItemReady, 0, domain.PauseQuota},
		{"5h window over before the claim", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 300, 97, in(-10*time.Minute), in(-time.Minute))
		}, domain.ItemReady, 1, ""},
		{"5h at the hold after the lease", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 300, 97, in(sweepLease+30*time.Second), in(2*time.Hour))
		}, domain.ItemReady, 1, ""},
		{"7d at its hold", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 10080, 55, in(time.Minute), in(90*time.Hour))
		}, domain.ItemReady, 0, domain.PauseQuota},
		{"7d under its hold", func(t *testing.T, su *pgxpool.Pool) {
			sweepSample(t, su, 10080, 54, in(time.Minute), in(90*time.Hour))
		}, domain.ItemReady, 1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, sw, su, at := sweepDB(t)
			itemAdd(t, svc, "DEMO-2", itemSpec(), domain.ItemReady)
			itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
			itemClaim(t, svc, "DEMO-1")
			c.seed(t, su)
			*at = claimed.Add(sweepLease - time.Microsecond)
			if res := sweepPass(t, sw); res.Moved() != 0 {
				t.Fatalf("inside the lease: %+v", res)
			}
			*at = claimed.Add(sweepLease + time.Minute)
			sweepPass(t, sw)
			it, err := svc.Get(context.Background(), "DEMO-1")
			ev := itemLast(t, svc, "DEMO-1")
			if err != nil || it.State != c.state || it.Attempts != c.attempts || ev.Data.Pause != c.pause || ev.By != itBrain {
				t.Errorf("%s, %d attempts, pause %q by %s, %v; want %s, %d, %q", it.State, it.Attempts, ev.Data.Pause, ev.By, err, c.state, c.attempts, c.pause)
			}
			if res := sweepPass(t, sw); res.Moved() != 0 {
				t.Errorf("the second pass moved %+v", res)
			}
			if err := svc.Verify(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

// A run that ended inside the last lease is a sign of life: its gate may
// still wait for the slot. A lease after its end the claim is over.
func TestSweepRunThatEnded(t *testing.T) {
	for _, status := range []string{"done", "limit_hit", "idle"} {
		t.Run(status, func(t *testing.T) {
			svc, sw, su, at := sweepDB(t)
			itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
			itemClaim(t, svc, "DEMO-1")
			end := at.Add(sweepLease - time.Minute)
			sweepRun(t, su, "r1", "subagent", status, "DEMO-1", end)
			*at = at.Add(sweepLease)
			res := sweepPass(t, sw)
			if it, err := svc.Get(context.Background(), "DEMO-1"); err != nil || !slices.Equal(res.Renewed, []string{"DEMO-1"}) || it.State != domain.ItemRunning || it.Attempts != 0 {
				t.Fatalf("a minute after its end: %+v, %s, %d attempts, %v; want it renewed", res, it.State, it.Attempts, err)
			}
			want := 0
			if status == "done" {
				want = 1
			}
			*at = end.Add(sweepLease + time.Minute)
			res = sweepPass(t, sw)
			if it, err := svc.Get(context.Background(), "DEMO-1"); err != nil || it.State != domain.ItemReady || it.Attempts != want {
				t.Errorf("a lease after its end: %+v, %s, %d attempts, %v; want ready, %d", res, it.State, it.Attempts, err, want)
			}
			if err := svc.Verify(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

// The hook's clock dates an event, the brain's database dates its receipt: a
// time ahead of it is no sign of life of its own, and a run that lives on a
// host whose clock is ahead still is one. The claim is a lease and a minute old.
func TestSweepRunDatedInTheFuture(t *testing.T) {
	const ahead, before = 6 * time.Hour, -sweepLease - 30*time.Minute
	seen := func(kind, status string, at time.Duration) func(*testing.T, *pgxpool.Pool, time.Time) {
		return func(t *testing.T, su *pgxpool.Pool, now time.Time) {
			id := map[string]string{"main": "s1", "subagent": "r1"}[kind]
			sweepRun(t, su, id, kind, status, "DEMO-1", now.Add(at))
		}
	}
	for _, c := range []struct {
		name         string
		run          func(*testing.T, *pgxpool.Pool, time.Time)
		from         string        // the run whose event moved last_seen, "" for none
		ts, received time.Duration // from now
		state        domain.ItemState
		attempts     int
	}{
		{"ended", seen("subagent", "done", ahead), "r1", ahead, before, domain.ItemReady, 1},
		{"still running", seen("subagent", "running", ahead), "r1", ahead, before, domain.ItemReady, 1},
		{"no event kept", seen("subagent", "done", ahead), "", 0, 0, domain.ItemReady, 1},
		{"its time has come since", seen("subagent", "done", -10*time.Minute), "r1", -10 * time.Minute, before, domain.ItemReady, 1},
		{"another run's receipt", seen("subagent", "running", ahead), "r2", ahead, -time.Minute, domain.ItemReady, 1},
		{"a limit hit in an older round", seen("subagent", "limit_hit", ahead), "r1", ahead, before, domain.ItemReady, 1},
		{"a live run, clock ahead", seen("subagent", "running", 5*time.Minute), "r1", 5 * time.Minute, -time.Minute, domain.ItemRunning, 0},
		{"just ended, clock ahead", seen("subagent", "done", 5*time.Minute), "r1", 5 * time.Minute, -time.Minute, domain.ItemRunning, 0},
		{"a main run its subagent keeps live", seen("main", "running", 5*time.Minute), "r2", 5 * time.Minute, -time.Minute, domain.ItemRunning, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, sw, su, at := sweepDB(t)
			var now time.Time
			if err := su.QueryRow(context.Background(), `SELECT now()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			*at = now.Add(-sweepLease - time.Minute)
			itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
			itemClaim(t, svc, "DEMO-1")
			c.run(t, su, now)
			if c.from == "r2" {
				sweepExec(t, su, `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen)
					VALUES ('r2', 's1', 'demo-app', 'mac-1', 'subagent', 'running', $1, '', $1, $1)`, now.Add(c.ts))
			}
			if c.from != "" {
				sweepEvent(t, su, c.from, now.Add(c.ts), now.Add(c.received))
			}
			*at = now
			res := sweepPass(t, sw)
			it, err := svc.Get(context.Background(), "DEMO-1")
			if err != nil || it.State != c.state || it.Attempts != c.attempts {
				t.Errorf("%+v, %s, %d attempts, %v; want %s, %d", res, it.State, it.Attempts, err, c.state, c.attempts)
			}
			if err := svc.Verify(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

// One event dated far ahead pins last_seen until its time comes: until then,
// and right after, the later events say whether the run lives, and running
// says nothing by itself. The claim is a lease and a minute old.
func TestSweepRunAfterAnEventDatedAhead(t *testing.T) {
	const lost = -sweepLease - 30*time.Minute // before the last lease
	type e struct {
		run          string
		ts, received time.Duration // from now
	}
	for _, c := range []struct {
		name, kind, status string
		events             []e // the first one moved last_seen
		state              domain.ItemState
	}{
		{"events still arrive", "subagent", "running", []e{{"r1", 6 * time.Hour, lost}, {"r1", -time.Minute, -time.Minute}}, domain.ItemRunning},
		{"its subagent's still arrive", "main", "running", []e{{"s1", 6 * time.Hour, lost}, {"r2", -time.Minute, -time.Minute}}, domain.ItemRunning},
		{"events still arrive, the time just came", "subagent", "running", []e{{"r1", -time.Second, lost}, {"r1", -time.Minute, -time.Minute}}, domain.ItemRunning},
		{"only another run's arrive", "subagent", "running", []e{{"r1", 6 * time.Hour, lost}, {"r2", -time.Minute, -time.Minute}}, domain.ItemReady},
		{"an old event arrives late", "subagent", "running", []e{{"r1", 6 * time.Hour, lost}, {"r1", lost, -time.Minute}}, domain.ItemReady},
		{"dead, running since the time came", "subagent", "running", []e{{"r1", -5 * time.Minute, lost}}, domain.ItemReady},
		{"in a long call, clock 4 minutes ahead", "subagent", "running", []e{{"r1", lost, lost - 4*time.Minute}}, domain.ItemRunning},
		{"in a long call, clock 6 minutes ahead", "subagent", "running", []e{{"r1", lost, lost - 6*time.Minute}}, domain.ItemReady},
		{"in a long call, clock right", "subagent", "running", []e{{"r1", lost, lost + time.Second}}, domain.ItemRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, sw, su, at := sweepDB(t)
			var now time.Time
			if err := su.QueryRow(context.Background(), `SELECT now()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			*at = now.Add(-sweepLease - time.Minute)
			itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
			itemClaim(t, svc, "DEMO-1")
			sweepRun(t, su, c.events[0].run, c.kind, c.status, "DEMO-1", now.Add(c.events[0].ts))
			sweepExec(t, su, `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen)
				VALUES ('r2', 's1', 'demo-app', 'mac-1', 'subagent', 'running', $1, '', $1, $1)`, now.Add(-time.Minute))
			for _, e := range c.events {
				sweepEvent(t, su, e.run, now.Add(e.ts), now.Add(e.received))
			}
			*at = now
			res := sweepPass(t, sw)
			attempts := 0
			if c.state == domain.ItemReady {
				attempts = 1
			}
			it, err := svc.Get(context.Background(), "DEMO-1")
			if err != nil || it.State != c.state || it.Attempts != attempts {
				t.Errorf("%+v, %s, %d attempts, %v; want %s, %d", res, it.State, it.Attempts, err, c.state, attempts)
			}
			if err := svc.Verify(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

// What the projector stores is what the sweep looks a receipt up by: the event
// that moved last_seen is found for a subagent and for its main run.
func TestRunSeenFindsTheProjectedEvent(t *testing.T) {
	ctx := context.Background()
	app, _ := appDB(t)
	for i, ts := range []time.Duration{6 * time.Hour, -time.Hour} {
		s, a := fmt.Sprint("s", i), fmt.Sprint("a", i)
		// Nanoseconds: the column keeps microseconds of both.
		e := ev(i+1, "PostToolUse", s, a, func(e *domain.SpoolEvent) {
			e.TS = time.Now().Add(ts).Truncate(time.Microsecond).Add(501)
			e.Tool = "Read"
		})
		if _, err := (Projector{Pool: app}).Project(ctx, batch([]domain.SpoolEvent{e}, int64(i), int64(i+1))); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{s, a} {
			var last, seen, now time.Time
			if err := app.QueryRow(ctx, `SELECT r.last_seen, `+runSeen("now() - interval '2 hours'")+`, now() FROM agent_run r WHERE r.id = $1`, id).Scan(&last, &seen, &now); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			if ahead := ts > 0; ahead && (seen.After(now) || now.Sub(seen) > time.Minute) || !ahead && !seen.Equal(last) {
				t.Errorf("%s: last_seen %s, seen %s at %s; want the receipt of an event ahead, else its own time", id, last, seen, now)
			}
		}
	}
}

// A verdict that moves nothing (red, or one check of two) renews the claim
// too: somebody ran a gate. One from before the lease, or another item's,
// does not.
func TestSweepGatePostRenews(t *testing.T) {
	for _, c := range []struct {
		name, item string
		at         time.Duration
		out        domain.GateOutcome
		exit       int
		state      domain.ItemState
		attempts   int
	}{
		{"red", "DEMO-1", 2 * time.Minute, domain.GateRed, 1, domain.ItemRunning, 0},
		{"one green of two", "DEMO-1", 2 * time.Minute, domain.GateGreen, 0, domain.ItemRunning, 0},
		{"a lease ago", "DEMO-1", time.Minute, domain.GateRed, 1, domain.ItemReady, 1},
		{"another item's", "DEMO-2", 2 * time.Minute, domain.GateRed, 1, domain.ItemReady, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, sw, su, at := sweepDB(t)
			spec := itemSpec()
			spec.Checks = &[]string{"check", "lint"}
			for _, id := range []string{"DEMO-1", "DEMO-2"} {
				itemAdd(t, svc, id, spec, domain.ItemReady)
			}
			itemClaim(t, svc, "DEMO-1")
			claimed := *at
			*at = claimed.Add(c.at)
			gate := gatesvc.Service{Store: Item{Pool: su}, Now: svc.Now}
			if r, err := gate.Record(context.Background(), domain.ClassEdge, gateRun(c.item, gateSHA("a"), c.out, c.exit)); err != nil || r.Moved || r.Outcome != c.out {
				t.Fatalf("the post: %+v, %v", r, err)
			}
			*at = claimed.Add(sweepLease + time.Minute)
			res := sweepPass(t, sw)
			if it, err := svc.Get(context.Background(), "DEMO-1"); err != nil || it.State != c.state || it.Attempts != c.attempts {
				t.Errorf("%+v, %s, %d attempts, %v; want %s, %d", res, it.State, it.Attempts, err, c.state, c.attempts)
			}
		})
	}
}

// The last attempt blocks; a hold of 0 excuses nothing; a lease of 0 ends
// no claim.
func TestSweepAttemptsAndOff(t *testing.T) {
	svc, sw, su, at := sweepDB(t)
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	sweepSample(t, su, 10080, 100, at.Add(-time.Minute), at.Add(100*time.Hour))
	sw.Hold7d = 0
	for i := 1; i <= 3; i++ {
		itemClaim(t, svc, "DEMO-1")
		*at = at.Add(2 * sweepLease)
		sw.Lease = 0
		if res := sweepPass(t, sw); res.Moved() != 0 {
			t.Fatalf("lease 0: %+v", res)
		}
		sw.Lease = sweepLease
		res := sweepPass(t, sw)
		if i < 3 && !slices.Equal(res.Expired, []string{"DEMO-1"}) || i == 3 && !slices.Equal(res.Blocked, []string{"DEMO-1"}) {
			t.Fatalf("attempt %d: %+v", i, res)
		}
	}
	if s := itemState(t, svc, "DEMO-1"); s != domain.ItemBlocked {
		t.Errorf("after the last attempt: %s", s)
	}
}

// After a start or a gap in the ticks no claim ends for the grace: the
// brain did not hear the runs.
func TestSweepGrace(t *testing.T) {
	svc, sw, _, at := sweepDB(t)
	sw.Grace = 10 * time.Minute
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, svc, "DEMO-1")
	*at = at.Add(3 * sweepLease)
	quiet := func(when string) {
		t.Helper()
		for range 10 {
			if res := sweepPass(t, sw); res.Moved() != 0 {
				t.Fatalf("%s: %+v", when, res)
			}
			*at = at.Add(time.Minute)
		}
	}
	quiet("after a start")
	*at = at.Add(8 * time.Hour)
	quiet("after a gap")
	if res := sweepPass(t, sw); len(res.Expired) != 1 {
		t.Errorf("after the grace: %+v", res)
	}
}

// A grace as short as the tick (ULTRON_REAP_AFTER=1m) still lets claims
// end: a tick is not a gap. Two missed ticks are.
func TestSweepGraceOfOneTick(t *testing.T) {
	svc, sw, _, at := sweepDB(t)
	sw.Grace, sw.Every = time.Minute, time.Minute
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, svc, "DEMO-1")
	*at = at.Add(3 * sweepLease)
	sweepPass(t, sw) // the start
	*at = at.Add(2 * time.Minute)
	if res := sweepPass(t, sw); res.Moved() != 0 {
		t.Fatalf("after a gap: %+v", res)
	}
	*at = at.Add(time.Minute + time.Second)
	if res := sweepPass(t, sw); len(res.Expired) != 1 {
		t.Errorf("one tick after the gap: %+v; want the claim ended", res)
	}
}

// Only a transient block, only once its time has passed, only the first in
// a row; and the item comes back where the rules put it.
func TestSweepTransientBlocks(t *testing.T) {
	svc, sw, _, at := sweepDB(t)
	due := at.Add(time.Hour)
	block := func(id, kind string, after *time.Time) {
		t.Helper()
		itemMove(t, svc, itOperator, id, domain.OpBlock, domain.ItemData{BlockKind: kind, Reason: "r", RunAfter: after}, domain.ItemBlocked)
	}
	for _, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4"} {
		itemAdd(t, svc, id, itemSpec(), domain.ItemReady)
	}
	itemClaim(t, svc, "DEMO-1")
	block("DEMO-1", domain.BlockTransient, &due)
	block("DEMO-2", domain.BlockCapability, &due)
	block("DEMO-3", domain.BlockTransient, nil)
	block("DEMO-4", domain.BlockTransient, ptr(due.Add(time.Hour)))
	*at = due.Add(-time.Microsecond)
	if res := sweepPass(t, sw); res.Moved() != 0 {
		t.Fatalf("before run_after: %+v", res)
	}
	*at = due
	if res := sweepPass(t, sw); !slices.Equal(res.Unblocked, []string{"DEMO-1"}) || res.Moved() != 1 || itemState(t, svc, "DEMO-1") != domain.ItemReady {
		t.Fatalf("at run_after: %+v, %s", res, itemState(t, svc, "DEMO-1"))
	}
	block("DEMO-1", domain.BlockTransient, &due)
	if res := sweepPass(t, sw); res.Moved() != 0 {
		t.Errorf("the second block in a row: %+v", res)
	}
	// Nor is it read: rows the rules refuse would fill the batch for good.
	if err := sw.Store.WriteSweep(context.Background(), func(tx domain.SweepTx) error {
		ids, err := tx.TransientDue(context.Background(), *at, 50)
		if len(ids) != 0 {
			t.Errorf("read as due: %v", ids)
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	if err := svc.Verify(context.Background()); err != nil {
		t.Error(err)
	}
}

// A running row the rules refuse (edited by hand: no approval) is named and
// left alone; the claim after it still ends and the block still lifts.
func TestSweepSkipsARowTheRulesRefuse(t *testing.T) {
	svc, sw, su, at := sweepDB(t)
	var log strings.Builder
	sw.Log = slog.New(slog.NewTextHandler(&log, nil))
	due := at.Add(time.Hour)
	for _, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3"} {
		itemAdd(t, svc, id, itemSpec(), domain.ItemReady)
	}
	itemClaim(t, svc, "DEMO-1")
	*at = at.Add(time.Second)
	itemClaim(t, svc, "DEMO-2")
	itemMove(t, svc, itOperator, "DEMO-3", domain.OpBlock, domain.ItemData{BlockKind: domain.BlockTransient, Reason: "r", RunAfter: &due}, domain.ItemBlocked)
	sweepExec(t, su, `ALTER TABLE item DROP CONSTRAINT item_worked; UPDATE item SET approved_at = NULL WHERE id = 'DEMO-1'`)
	*at = at.Add(2 * sweepLease)
	res := sweepPass(t, sw)
	if !slices.Equal(res.Refused, []string{"DEMO-1"}) || !slices.Equal(res.Expired, []string{"DEMO-2"}) || !slices.Equal(res.Unblocked, []string{"DEMO-3"}) {
		t.Errorf("the pass: %+v; want DEMO-1 refused, DEMO-2 expired, DEMO-3 unblocked", res)
	}
	if !strings.Contains(log.String(), "level=WARN") || !strings.Contains(log.String(), "refused=[DEMO-1]") {
		t.Errorf("the log does not name the row: %s", log.String())
	}
	if s := itemState(t, svc, "DEMO-1"); s != domain.ItemRunning {
		t.Errorf("the refused row: %s", s)
	}
}

// A claim made before 0031: the migration changes neither its row nor its
// journal, and the first passes after it renew the one a run works on and
// end the other.
func TestSweepClaimsFromBeforeTheMigration(t *testing.T) {
	const file = "0031_item_lease.sql"
	ctx := context.Background()
	// The rows as the brain wrote them, less the column 0031 adds.
	src, _, srcSu := itemDB(t)
	for _, id := range []string{"DEMO-1", "DEMO-2"} {
		itemAdd(t, src, id, itemSpec(), domain.ItemReady)
		itemClaim(t, src, id)
	}
	claimed := itemLast(t, src, "DEMO-2").At

	db := pgtest.New(t)
	su, before := db.Pool(t, ""), fstest.MapFS{}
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
	if _, err := Migrate(ctx, su, before); err != nil {
		t.Fatal(err)
	}
	for _, tb := range []string{"item", "item_event"} {
		var rows []byte
		if err := srcSu.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(t) - 'attempts') FROM `+tb+` t`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		sweepExec(t, su, `INSERT INTO `+tb+` OVERRIDING SYSTEM VALUE SELECT * FROM jsonb_populate_recordset(NULL::`+tb+`, $1)`, rows)
	}
	sweepExec(t, su, `INSERT INTO project (slug, tier) VALUES ('demo-app', 'full');
		INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac');
		INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ('s1', 'demo-app', 'mac-1', now(), now());
		SELECT setval(pg_get_serial_sequence('item_event', 'seq'), 1000)`)
	sweepRun(t, su, "r1", "subagent", "running", "DEMO-2", claimed)
	journal := tableDigest(t, su, "item_event")
	if applied, err := Migrate(ctx, su, migrations.FS); err != nil || !slices.Contains(applied, file) {
		t.Fatalf("applied %v, %v", applied, err)
	}
	if got := tableDigest(t, su, "item_event"); got != journal || itemCount(t, su, "state = 'running' AND attempts = 0") != 2 {
		t.Errorf("the migration changed a row or an event")
	}
	now := claimed.Add(sweepLease)
	p := Item{Pool: db.Pool(t, "ultron_app")}
	svc := itemsvc.Service{Store: p, Read: Item{Pool: db.Pool(t, "ultron_ro")}, Now: func() time.Time { return now }}
	if err := svc.Verify(ctx); err != nil {
		t.Errorf("before the first pass: %v", err)
	}
	res := sweepPass(t, &itemsvc.Sweeper{Store: p, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: svc.Now, Lease: sweepLease, Hold7d: 55})
	if !slices.Equal(res.Expired, []string{"DEMO-1"}) || !slices.Equal(res.Renewed, []string{"DEMO-2"}) || res.Moved() != 2 {
		t.Errorf("the first pass: %+v", res)
	}
	if it, err := svc.Get(ctx, "DEMO-1"); err != nil || it.State != domain.ItemReady || it.Attempts != 1 {
		t.Errorf("DEMO-1: %s, %d attempts, %v", it.State, it.Attempts, err)
	}
	if err := svc.Verify(ctx); err != nil {
		t.Errorf("after it: %v", err)
	}
}

// Two brains: both wait on the item lock, the first ends the claim, the
// second finds nothing left. One attempt, one event.
func TestSweepTwoBrains(t *testing.T) {
	svc, a, su, at := sweepDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	itemClaim(t, svc, "DEMO-1")
	*at = at.Add(sweepLease)
	b := *a

	gate, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(itemLockKey)); err != nil {
		t.Fatal(err)
	}
	type out struct {
		res domain.SweepResult
		err error
	}
	outs := make(chan out, 2)
	for _, sw := range []*itemsvc.Sweeper{a, &b} {
		go func() {
			res, err := sw.Pass(ctx)
			outs <- out{res, err}
		}()
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 2 sweeps wait on the item lock", waiting)
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	x, y := <-outs, <-outs
	if x.err != nil || y.err != nil || x.res.Moved()+y.res.Moved() != 1 {
		t.Errorf("two sweeps: %+v and %+v; want one move in all", x, y)
	}
	evs, err := svc.Events(ctx, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Op == domain.OpExpire {
			n++
		}
	}
	if it, _ := svc.Get(ctx, "DEMO-1"); n != 1 || it.Attempts != 1 {
		t.Errorf("%d expire events, %d attempts; want 1 and 1", n, it.Attempts)
	}
}

// One pass moves at most a batch, oldest first, and the next takes the rest.
func TestSweepIsBounded(t *testing.T) {
	svc, sw, _, at := sweepDB(t)
	for i := range 52 {
		id := fmt.Sprintf("DEMO-%d", i+1)
		itemAdd(t, svc, id, itemSpec(), domain.ItemReady)
		itemClaim(t, svc, id)
		*at = at.Add(time.Second)
	}
	*at = at.Add(2 * sweepLease)
	if res := sweepPass(t, sw); len(res.Expired) != 50 || res.Expired[0] != "DEMO-1" {
		t.Errorf("first pass: %d, %v", len(res.Expired), res.Expired)
	}
	if res := sweepPass(t, sw); !slices.Equal(res.Expired, []string{"DEMO-51", "DEMO-52"}) {
		t.Errorf("second pass: %v", res.Expired)
	}
}

// The evidence of each claim comes from an index: the item's runs and their
// last events, its journal and the newest samples of a window.
func TestSweepPlan(t *testing.T) {
	svc, _, su, _ := sweepDB(t)
	ctx := context.Background()
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	// A few rows an item among thousands, few of them running: each index
	// has a rival that a small table would tie with it.
	sweepExec(t, su, `INSERT INTO item (id, project, kind, title, goal, context, accept, state, origin_trust, class, checks, approved_at, created_at, updated_at, last_seq)
			SELECT 'DEMO-' || g, project, kind, title, goal, context, accept, state, origin_trust, class, checks, approved_at, created_at, updated_at, last_seq
			FROM item i, generate_series(2, 600) g;
		INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, item_ref, item_id, item_key)
			SELECT 'r' || g, 's1', 'demo-app', 'mac-1', 'subagent', CASE WHEN g % 500 = 0 THEN 'running' ELSE 'done' END, now(), '', now(), now() - g * interval '1 minute',
				'DEMO-' || (g % 600 + 1), 'DEMO-' || (g % 600 + 1), '0' FROM generate_series(1, 3000) g;
		INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
			SELECT 'DEMO-' || (g % 600 + 1), 'git', 'brain', 'code', 'running', '{}', now() - g * interval '1 minute' FROM generate_series(1, 3000) g;
		INSERT INTO run_event (event_id, run_id, session_id, project_slug, host_id, ts, type, hook)
			SELECT 'e' || g, 'r' || g, 's1', 'demo-app', 'mac-1', now() - g * interval '1 minute', 'tool_post', 'PostToolUse' FROM generate_series(1, 3000) g;
		INSERT INTO gate_head (item_id, sha, at) SELECT 'DEMO-' || (g % 600 + 1), md5(g::text) || left(md5(g::text), 8), now() FROM generate_series(1, 3000) g;
		INSERT INTO limit_sample (meter, window_minutes, utilization, resets_at, sampled_at)
			SELECT 'anthropic-plan', CASE WHEN g % 2 = 0 THEN 300 ELSE 10080 END, g % 100, now(), now() - g * interval '1 minute'
			FROM generate_series(1, 3000) g;
		ANALYZE item, agent_run, run_event, item_event, gate_head, limit_sample`)
	var lines []string
	err := pgx.BeginFunc(ctx, su, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+leaseSQL, itemT0, sweepLease, 50, 90.0, 55.0)
		if err != nil {
			return err
		}
		lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	used, cond := indexScans(lines)
	if n := strings.Count(strings.Join(lines, "\n"), " on run_event "); n != used["run_event_run_ts_idx"] {
		t.Errorf("%d scans of run_event, %d by run_event_run_ts_idx", n, used["run_event_run_ts_idx"])
	}
	for index, n := range map[string]int{"agent_run_item_idx": 2, "gate_head_item_idx": 1, "item_event_item_idx": 2, "run_event_run_ts_idx": 6, "agent_run_session_idx": 5, "limit_sample_latest_idx": 4} {
		if err != nil || cond[index] != n {
			t.Errorf("%s: %d scans with an Index Cond, want %d (%v)\n%s", index, cond[index], n, err, strings.Join(lines, "\n"))
		}
	}
}

// A subagent reads its own events only and never walks its session's runs; a
// main run reads the events of all 200 siblings. Neither compiles the query.
func TestSweepReadsASubagentsOwnEvents(t *testing.T) {
	svc, sw, su, at := sweepDB(t)
	ctx := context.Background()
	*at = time.Now()
	for i, kind := range []string{"subagent", "main"} {
		id := fmt.Sprintf("DEMO-%d", i+1)
		itemAdd(t, svc, id, itemSpec(), domain.ItemReady)
		itemClaim(t, svc, id)
		sweepRun(t, su, kind, kind, "done", id, at.Add(-2*sweepLease))
		sweepEvent(t, su, kind, at.Add(-2*sweepLease), at.Add(-2*sweepLease))
	}
	sweepExec(t, su, `UPDATE item SET updated_at = $1`, at.Add(-3*sweepLease))
	sweepExec(t, su, `UPDATE item_event SET at = $1`, at.Add(-3*sweepLease))
	sweepExec(t, su, `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen)
		SELECT 'r' || g, 's1', 'demo-app', 'mac-1', 'subagent', 'done', $1, '', $1, $1 FROM generate_series(1, 200) g`, at.Add(-2*sweepLease))
	sweepExec(t, su, `ANALYZE agent_run, run_event`)
	undo := errors.New("undo")
	// The scans of run_event and of the session's runs that ran, for one claim.
	reads := func(item string) (events, walks int) {
		t.Helper()
		err := sw.Store.WriteSweep(ctx, func(tx domain.SweepTx) error {
			c := domain.LeaseCheck{At: *at, Lease: sweepLease, Limit: 50, Hold5h: 90, Hold7d: 55}
			if ls, err := tx.Lapsed(ctx, c); err != nil || len(ls) != 2 {
				t.Errorf("lapsed %+v, %v; want both claims", ls, err)
			}
			q := tx.(*itemTx).tx
			if _, err := q.Exec(ctx, `UPDATE item SET state = 'ready' WHERE id <> $1`, item); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, "SET LOCAL jit_above_cost = 0"); err != nil {
				return err
			}
			rows, err := q.Query(ctx, "EXPLAIN (ANALYZE, TIMING OFF) "+leaseSQL, c.At, c.Lease, c.Limit, c.Hold5h, c.Hold7d)
			if err != nil {
				return err
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, l := range lines {
				if strings.HasPrefix(strings.TrimSpace(l), "JIT:") {
					t.Error("the sweep compiles its query")
				}
				if m := sweepLoops.FindStringSubmatch(l); m != nil {
					n, _ := strconv.Atoi(m[2])
					if m[1] == "run_event e" {
						events += n
					} else {
						walks += n
					}
				}
			}
			return undo
		})
		if !errors.Is(err, undo) {
			t.Fatal(err)
		}
		return events, walks
	}
	if n, walks := reads("DEMO-1"); n < 1 || n > 3 || walks != 0 {
		t.Errorf("a subagent's claim: %d reads of run_event and %d walks of its session, want 1 to 3 and none", n, walks)
	}
	if n, walks := reads("DEMO-2"); n < 202 || walks < 1 {
		t.Errorf("a main run's claim: %d reads of run_event and %d walks of its session, want one read a run, 202 or more", n, walks)
	}
}

var sweepLoops = regexp.MustCompile(` on (run_event e|agent_run x)\S* .*loops=(\d+)\)`)
