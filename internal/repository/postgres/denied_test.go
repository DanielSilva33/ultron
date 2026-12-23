package postgres

import (
	"context"
	"crypto/md5"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func bash(id string) func(*domain.SpoolEvent) {
	return func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.ToolUse = id; e.CmdHead = "git" }
}

// deniedOf is a run's denied tool_use ids, sorted, and its counter.
func deniedOf(t *testing.T, pool *pgxpool.Pool, run string) ([]string, int) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT tool_use FROM run_event WHERE run_id = $1 AND type = 'tool_denied' ORDER BY tool_use`, run)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT tool_denied FROM agent_run WHERE id = $1`, run).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return ids, n
}

func TestProjectorClosesOpenToolCallsAsDenied(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	cases := []struct {
		name, run string
		evs       []domain.SpoolEvent
		want      []string
	}{
		{"open at turn end", "s1", []domain.SpoolEvent{
			ev(1, "SessionStart", "s1", "", nil), ev(2, "PreToolUse", "s1", "", bash("x1")), ev(3, "Stop", "s1", "", nil),
			// the next turn has not ended: z1 is still open, not denied
			ev(4, "PreToolUse", "s1", "", bash("y1")), ev(5, "PostToolUse", "s1", "", bash("y1")),
			ev(6, "PreToolUse", "s1", "", bash("z1")),
		}, []string{"x1"}},
		{"parallel calls all closed", "s2", []domain.SpoolEvent{
			ev(11, "SessionStart", "s2", "", nil), ev(12, "PreToolUse", "s2", "", bash("a2")),
			ev(13, "PreToolUse", "s2", "", bash("b2")), ev(14, "PostToolUse", "s2", "", bash("a2")),
			ev(15, "PostToolUse", "s2", "", bash("b2")), ev(16, "Stop", "s2", "", nil),
		}, nil},
		{"parallel calls, one left open", "s3", []domain.SpoolEvent{
			ev(21, "SessionStart", "s3", "", nil), ev(22, "PreToolUse", "s3", "", bash("a3")),
			ev(23, "PreToolUse", "s3", "", bash("b3")), ev(24, "PostToolUse", "s3", "", bash("b3")),
			ev(25, "Stop", "s3", "", nil),
		}, []string{"a3"}},
		{"subagent stop", "ag4", []domain.SpoolEvent{
			ev(31, "SessionStart", "s4", "", nil), ev(32, "SubagentStart", "s4", "ag4", nil),
			ev(33, "PreToolUse", "s4", "ag4", bash("x4")), ev(34, "PreToolUse", "s4", "ag4", bash("c4")),
			ev(35, "PostToolUse", "s4", "ag4", func(e *domain.SpoolEvent) { bash("c4")(e); e.Commit = "abcdef1" }),
			ev(36, "PreToolUse", "s4", "ag4", bash("f4")), ev(37, "PostToolUseFailure", "s4", "ag4", bash("f4")),
			ev(38, "SubagentStop", "s4", "ag4", nil),
		}, []string{"x4"}},
		{"session end", "s5", []domain.SpoolEvent{
			ev(41, "SessionStart", "s5", "", nil), ev(42, "PreToolUse", "s5", "", bash("x5")), ev(43, "SessionEnd", "s5", "", nil),
		}, []string{"x5"}},
		{"session end closes a subagent that never stopped", "ag8", []domain.SpoolEvent{
			ev(71, "SessionStart", "s8", "", nil), ev(72, "SubagentStart", "s8", "ag8", nil),
			ev(73, "PreToolUse", "s8", "ag8", bash("x8")), ev(74, "SessionEnd", "s8", "", nil),
		}, []string{"x8"}},
		{"permission denied, then turn end", "s6", []domain.SpoolEvent{
			ev(51, "SessionStart", "s6", "", nil), ev(52, "PreToolUse", "s6", "", bash("x6")),
			ev(53, "PermissionDenied", "s6", "", bash("x6")), ev(54, "Stop", "s6", "", nil),
		}, []string{"x6"}},
		{"permission denied arriving after turn end", "s7", []domain.SpoolEvent{
			ev(61, "SessionStart", "s7", "", nil), ev(62, "PreToolUse", "s7", "", bash("x7")), ev(64, "Stop", "s7", "", nil),
			ev(63, "PermissionDenied", "s7", "", bash("x7")),
		}, []string{"x7"}},
	}
	for i, c := range cases {
		if _, err := p.Project(ctx, batch(c.evs, int64(i), int64(i+1))); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		ids, n := deniedOf(t, app, c.run)
		if !reflect.DeepEqual(ids, c.want) || n != len(c.want) {
			t.Errorf("%s: denied %v (counter %d), want %v", c.name, ids, n, c.want)
		}
	}
	// A shipper resend replays the Stop with z1 already stored: z1 opened
	// after the Stop, so it stays open.
	if _, err := p.Project(ctx, batch(cases[0].evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if ids, n := deniedOf(t, app, "s1"); !reflect.DeepEqual(ids, []string{"x1"}) || n != 1 {
		t.Errorf("resend: denied %v (counter %d), want [x1]", ids, n)
	}
	if _, err := p.Project(ctx, batch(cases[5].evs, 5, 6)); err != nil {
		t.Fatal(err)
	}
	if ids, n := deniedOf(t, app, "ag8"); !reflect.DeepEqual(ids, []string{"x8"}) || n != 1 {
		t.Errorf("session end resend: denied %v (counter %d), want [x8]", ids, n)
	}

	var id, hook, head string
	var ts time.Time
	if err := app.QueryRow(ctx, `SELECT event_id, hook, cmd_head, ts FROM run_event WHERE type = 'tool_denied' AND tool_use = 'x1'`).
		Scan(&id, &hook, &head, &ts); err != nil || hook != "Stop" || head != "git" || !ts.Equal(at(2)) {
		t.Errorf("x1 denial: hook=%q cmd_head=%q ts=%v err=%v", hook, head, ts, err)
	}
	if want := fmt.Sprintf("deny:%x", md5.Sum([]byte("s1/x1"))); id != want {
		t.Errorf("x1 denial id %q, want %q", id, want)
	}
	// Either path writes the Pre ts: PermissionDenied wins for x6, Stop for x7.
	for _, c := range []struct {
		tu, hook string
		pre      int
	}{{"x6", "PermissionDenied", 52}, {"x7", "Stop", 62}} {
		if err := app.QueryRow(ctx, `SELECT hook, ts FROM run_event WHERE type = 'tool_denied' AND tool_use = $1`, c.tu).
			Scan(&hook, &ts); err != nil || hook != c.hook || !ts.Equal(at(c.pre)) {
			t.Errorf("%s denial: hook=%q ts=%v err=%v", c.tu, hook, ts, err)
		}
	}
}

// A replay, whole or split into single-event batches, adds no denial, and the
// read API reports the counter.
func TestProjectorDeniedSurvivesReplay(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	p := Projector{Pool: app}
	const s = "s-replay"
	evs := []domain.SpoolEvent{
		ev(1, "SessionStart", s, "", nil), ev(2, "PreToolUse", s, "", bash("x")), ev(3, "PreToolUse", s, "", bash("y")),
		ev(4, "PostToolUse", s, "", bash("y")), ev(5, "Stop", s, "", nil),
		ev(6, "PreToolUse", s, "", bash("z")), ev(7, "PermissionDenied", s, "", bash("z")), ev(8, "Stop", s, "", nil),
	}
	for range 2 {
		if _, err := p.Project(ctx, batch(evs, 0, 100)); err != nil {
			t.Fatal(err)
		}
	}
	before := counts(t, app)
	for i, e := range evs {
		if _, err := p.Project(ctx, batch([]domain.SpoolEvent{e}, int64(i), int64(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	if after := counts(t, app); !reflect.DeepEqual(before, after) {
		t.Fatalf("counts changed on replay:\n%v\n%v", before, after)
	}
	if ids, n := deniedOf(t, app, s); strings.Join(ids, ",") != "x,z" || n != 2 {
		t.Fatalf("denied %v, counter %d", ids, n)
	}
	for _, c := range before {
		if c.Name == "tool_denied" && c.N != 2 {
			t.Errorf("doctor counts tool_denied = %d", c.N)
		}
	}
	rs, err := (Reader{Pool: ro}).Runs(ctx, api.RunFilter{Limit: 50})
	if err != nil || len(rs) != 1 || rs[0].ToolDenied != 2 || rs[0].ToolCalls != 1 {
		t.Fatalf("read runs: %+v %v", rs, err)
	}
}

// A denied call is closed: it no longer shields a quiet running run, while a
// genuinely open call still does.
func TestReaperIgnoresDeniedToolCalls(t *testing.T) {
	app, _ := appDB(t)
	p, rp := Projector{Pool: app}, Reaper{Pool: app}
	ctx := context.Background()
	evs := []domain.SpoolEvent{
		// denied at turn end, then a new turn that went quiet mid-flight
		ev(1, "SessionStart", "s-turn", "", nil), ev(2, "PreToolUse", "s-turn", "", bash("x")), ev(3, "Stop", "s-turn", "", nil),
		ev(4, "PreToolUse", "s-turn", "", bash("y")), ev(5, "PostToolUse", "s-turn", "", bash("y")),
		ev(6, "SessionStart", "s-perm", "", nil), ev(7, "PreToolUse", "s-perm", "", bash("p")),
		ev(8, "PermissionDenied", "s-perm", "", bash("p")),
		ev(9, "SessionStart", "s-open", "", nil), ev(10, "PreToolUse", "s-open", "", bash("o")),
	}
	if _, err := p.Project(ctx, batch(evs, 0, 1)); err != nil {
		t.Fatal(err)
	}
	res, err := rp.Reap(ctx, domain.ReapCutoffs{Quiet: t0.Add(10 * time.Minute), OpenTool: t0})
	if err != nil || strings.Join(res.IDs, ",") != "s-perm,s-turn" || res.Inactive != 2 {
		t.Fatalf("reap: %+v %v", res, err)
	}
}
