package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// appDB migrates a throwaway database and returns a pool acting as
// ultron_app, the brain's runtime role.
func appDB(t *testing.T) (app, admin *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	admin = db.Pool(t, "")
	if _, err := Migrate(context.Background(), admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return db.Pool(t, "ultron_app"), admin
}

var t0 = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func ev(i int, hook, session, agent string, mut func(*domain.SpoolEvent)) domain.SpoolEvent {
	e := domain.SpoolEvent{
		ID: fmt.Sprintf("%032x", i), TS: t0.Add(time.Duration(i) * time.Second), Hook: hook,
		Session: session, Agent: agent, Project: "demo-app", Tier: domain.TierFull,
	}
	if session == "" {
		e.Project, e.Tier = "", ""
	}
	if agent != "" {
		e.AgentType = "backend-dev"
	}
	if mut != nil {
		mut(&e)
	}
	e.Type = domain.TypeOf(e.Hook, e.AgentType, e.Commit)
	return e
}

func intp(n int) *int { return &n }

// sample is one main session that spawns one subagent, plus a hook error.
func sample() []domain.SpoolEvent {
	const s, a = "sess-1", "agent-1"
	return []domain.SpoolEvent{
		ev(1, "SessionStart", s, "", func(e *domain.SpoolEvent) { e.Source = "startup"; e.Cwd = "." }),
		ev(2, "PreToolUse", s, "", func(e *domain.SpoolEvent) { e.Tool = "Agent"; e.ToolUse = "tu-1"; e.Model = "opus"; e.Desc = "spawn" }),
		ev(3, "SubagentStart", s, a, nil),
		ev(4, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.Exit = intp(0); e.Model = "sonnet"; e.Effort = "high" }),
		ev(5, "PostToolUseFailure", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.Exit = intp(1); e.Model = "sonnet" }),
		ev(6, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash"; e.Commit = "abcdef1"; e.Model = "sonnet" }),
		ev(7, "SubagentStop", s, a, func(e *domain.SpoolEvent) { e.Handback = "done @abcdef1"; e.Model = "sonnet" }),
		ev(8, "PreCompact", s, "", nil),
		ev(9, "PostToolUse", s, "", func(e *domain.SpoolEvent) { e.Tool = "Agent"; e.ToolUse = "tu-1"; e.Model = "opus" }),
		ev(10, "Stop", s, "", func(e *domain.SpoolEvent) { e.Model = "opus"; e.Effort = "xhigh" }),
		ev(11, "hook_error", "", "", func(e *domain.SpoolEvent) { e.Err = "decode" }),
	}
}

func batch(evs []domain.SpoolEvent, off, end int64) domain.SpoolBatch {
	return domain.SpoolBatch{Host: "mac-1", HostKind: "mac", File: "2026-12-17.jsonl", Offset: off, End: end, Events: evs}
}

func counts(t *testing.T, pool *pgxpool.Pool) []Count {
	t.Helper()
	c, err := Counts(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type runRow struct {
	ID, Kind, Status, Model, Effort string
	Calls, Fails, Compactions       int
	Started, LastSeen               time.Time
	Ended                           *time.Time
	Handback                        *string
}

func runs(t *testing.T, pool *pgxpool.Pool) []runRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, kind, status, coalesce(model, ''), coalesce(effort, ''),
		tool_calls, tool_failures, compactions, started_at, last_seen, ended_at, handback FROM agent_run ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []runRow
	for rows.Next() {
		var r runRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.Status, &r.Model, &r.Effort, &r.Calls, &r.Fails, &r.Compactions,
			&r.Started, &r.LastSeen, &r.Ended, &r.Handback); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestProjectorReplayIsIdempotent(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	evs := sample()

	first, err := p.Project(ctx, batch(evs, 0, 1000))
	if err != nil {
		t.Fatal(err)
	}
	if first.Accepted != len(evs) || first.Duplicate != 0 || first.Cursor != 1000 || len(first.NewIDs) != len(evs) || first.NewIDs[0] != evs[0].ID {
		t.Fatalf("first: %+v", first)
	}
	before, rb := counts(t, app), runs(t, app)

	again, err := p.Project(ctx, batch(evs, 0, 1000))
	if err != nil {
		t.Fatal(err)
	}
	if again.Accepted != 0 || again.Duplicate != len(evs) || again.Cursor != 1000 || len(again.NewIDs) != 0 {
		t.Fatalf("replay: %+v", again)
	}
	if after := counts(t, app); !reflect.DeepEqual(before, after) {
		t.Fatalf("counts changed on replay:\n%v\n%v", before, after)
	}
	if ra := runs(t, app); !reflect.DeepEqual(rb, ra) {
		t.Fatalf("runs changed on replay:\n%+v\n%+v", rb, ra)
	}

	want := map[string]int64{"host": 1, "project": 1, "session": 1, "agent_run": 2, "run_event": 11,
		"ingest_cursor": 1, "tool_calls": 4, "tool_failures": 1, "compactions": 1, "runs_done": 1}
	for _, c := range before {
		if want[c.Name] != c.N {
			t.Errorf("%s = %d, want %d", c.Name, c.N, want[c.Name])
		}
	}
	if len(rb) != 2 {
		t.Fatalf("runs: %+v", rb)
	}
	sub, main := rb[0], rb[1]
	if sub.ID != "agent-1" || sub.Kind != "subagent" || sub.Status != "done" || sub.Calls != 3 || sub.Fails != 1 ||
		sub.Model != "sonnet" || sub.Effort != "high" || sub.Ended == nil || sub.Handback == nil || *sub.Handback != "done @abcdef1" {
		t.Errorf("subagent run: %+v", sub)
	}
	if main.ID != "sess-1" || main.Kind != "main" || main.Status != "idle" || main.Calls != 1 || main.Compactions != 1 ||
		main.Model != "opus" || main.Effort != "xhigh" || main.Ended != nil {
		t.Errorf("main run: %+v", main)
	}

	var orphan, model, source string
	if err := app.QueryRow(ctx, `SELECT coalesce(run_id, 'null') FROM run_event WHERE hook = 'hook_error'`).Scan(&orphan); err != nil || orphan != "null" {
		t.Errorf("hook_error run_id = %q, %v", orphan, err)
	}
	if err := app.QueryRow(ctx, `SELECT model, source FROM session`).Scan(&model, &source); err != nil || model != "opus" || source != "startup" {
		t.Errorf("session model=%q source=%q err=%v (a subagent's model must not win)", model, source, err)
	}
}

// Any arrival order converges on the same runs: the status of the latest
// event by (ts, id) wins.
func TestProjectorIsOrderIndependent(t *testing.T) {
	forward, _ := appDB(t)
	backward, _ := appDB(t)
	ctx := context.Background()
	evs := sample()
	if _, err := (Projector{Pool: forward}).Project(ctx, batch(evs, 0, 10)); err != nil {
		t.Fatal(err)
	}
	rev := slices.Clone(evs)
	slices.Reverse(rev)
	for i, e := range rev {
		if _, err := (Projector{Pool: backward}).Project(ctx, batch([]domain.SpoolEvent{e}, int64(i), int64(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	if f, b := runs(t, forward), runs(t, backward); !reflect.DeepEqual(f, b) {
		t.Fatalf("runs differ by arrival order:\nforward  %+v\nbackward %+v", f, b)
	}
}

func TestProjectorCursor(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	evs := sample()

	if r, err := p.Project(ctx, batch(evs[:3], 0, 300)); err != nil || r.Cursor != 300 {
		t.Fatalf("first: %+v %v", r, err)
	}
	_, err := p.Project(ctx, batch(evs[3:], 400, 900))
	var gap *domain.CursorGapError
	if !errors.As(err, &gap) || gap.Cursor != 300 {
		t.Fatalf("gap not refused: %v", err)
	}
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM run_event`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("gap batch wrote events: %d %v", n, err)
	}
	if r, err := p.Project(ctx, batch(evs[1:2], 100, 200)); err != nil || r.Cursor != 300 || r.Duplicate != 1 {
		t.Fatalf("replay behind the cursor: %+v %v", r, err)
	}
	if r, err := p.Project(ctx, batch(evs[3:], 300, 900)); err != nil || r.Cursor != 900 || r.Accepted != len(evs)-3 {
		t.Fatalf("contiguous batch: %+v %v", r, err)
	}
	var stored int64
	if err := app.QueryRow(ctx, `SELECT byte_offset FROM ingest_cursor`).Scan(&stored); err != nil || stored != 900 {
		t.Fatalf("stored cursor %d %v", stored, err)
	}
}

func TestRolesAreSplit(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	if _, err := (Projector{Pool: app}).Project(ctx, batch(sample(), 0, 10)); err != nil {
		t.Fatal(err)
	}
	denied := map[string]string{
		"app delete":       `DELETE FROM run_event`,
		"app truncate":     `TRUNCATE run_event`,
		"app ddl":          `CREATE TABLE evil (id int)`,
		"app drop":         `DROP TABLE run_event`,
		"app migrations":   `INSERT INTO schema_migrations (version, name, checksum) VALUES (99, 'x', 'y')`,
		"app edit history": `UPDATE schema_migrations SET checksum = 'x'`,
	}
	for name, q := range denied {
		if _, err := app.Exec(ctx, q); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	if err := CheckSchema(ctx, app, migrations.FS); err != nil {
		t.Errorf("app cannot read schema_migrations: %v", err)
	}

	db := pgtest.New(t)
	admin := db.Pool(t, "")
	if _, err := Migrate(ctx, admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
	ro := db.Pool(t, "ultron_ro")
	if _, err := ro.Exec(ctx, `INSERT INTO host (id, name, kind) VALUES ('h', 'h', 'mac')`); err == nil {
		t.Error("ro: insert allowed")
	}
	if _, err := Counts(ctx, ro); err != nil {
		t.Errorf("ro cannot count: %v", err)
	}
}

func TestCheckSchemaRefusesPendingMigrations(t *testing.T) {
	db := pgtest.New(t)
	admin := db.Pool(t, "")
	ctx := context.Background()
	if err := CheckSchema(ctx, admin, migrations.FS); err == nil {
		t.Fatal("empty database accepted")
	}
	if _, err := Migrate(ctx, admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(ctx, admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
}

// The role is a random temporary one: tests never change ultron_app's or
// ultron_ro's cluster-wide password.
func TestSetRolePasswordAuthenticatesWithSCRAM(t *testing.T) {
	db := pgtest.New(t)
	admin := db.Pool(t, "")
	ctx := context.Background()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	role := "ultron_pwtest_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })
	if err := SetRolePassword(ctx, admin, role, "s3cret-pw"); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := admin.QueryRow(ctx, `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, role).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) < 14 || stored[:14] != "SCRAM-SHA-256$" {
		t.Fatalf("stored verifier %.14q", stored)
	}
	try := func(pw string) error {
		cfg, err := pgxpool.ParseConfig(db.URL)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.User, cfg.ConnConfig.Password = role, pw
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return err
		}
		defer pool.Close()
		return pool.Ping(ctx)
	}
	if err := try("s3cret-pw"); err != nil {
		t.Fatalf("right password refused: %v", err)
	}
	if err := try("wrong"); err == nil {
		t.Fatal("wrong password accepted")
	}
}

// Discovery: the first event of a slug creates its row; tier follows the
// latest event whatever the arrival order, and a tie keeps the lower tier.
func TestProjectorDiscoversProjectsAndMirrorsTier(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	at := func(i int, slug string, tier domain.Tier) domain.SpoolEvent {
		return ev(i, "SessionStart", "s-"+slug, "", func(e *domain.SpoolEvent) { e.Project, e.Tier = slug, tier })
	}
	steps := []struct {
		evs  []domain.SpoolEvent
		want map[string]domain.Tier
	}{
		{[]domain.SpoolEvent{at(10, "demo-new", domain.TierTelemetry)}, map[string]domain.Tier{"demo-new": domain.TierTelemetry}},
		// a later event carries the new config tier
		{[]domain.SpoolEvent{at(20, "demo-new", domain.TierStandard)}, map[string]domain.Tier{"demo-new": domain.TierStandard}},
		// an older one arriving late changes nothing but first_seen
		{[]domain.SpoolEvent{at(5, "demo-new", domain.TierFull)}, map[string]domain.Tier{"demo-new": domain.TierStandard}},
		// same instant, two tiers: the lower one wins, in a batch and across batches
		{[]domain.SpoolEvent{at(30, "demo-app", domain.TierFull), at(30, "demo-app", domain.TierTelemetry)}, map[string]domain.Tier{"demo-app": domain.TierTelemetry}},
		{[]domain.SpoolEvent{at(30, "demo-app", domain.TierStandard)}, map[string]domain.Tier{"demo-app": domain.TierTelemetry}},
	}
	var off int64
	for i, st := range steps {
		for j := range st.evs {
			st.evs[j].ID = fmt.Sprintf("%032x", 1000*i+j)
		}
		if _, err := p.Project(ctx, batch(st.evs, off, off+10)); err != nil {
			t.Fatal(err)
		}
		off += 10
		recs := listAll(t, app)
		got := map[string]api.ProjectSummary{}
		for _, r := range recs {
			got[r.Slug] = r
		}
		for slug, want := range st.want {
			if tier := got[slug].Tier; tier == nil || *tier != string(want) {
				t.Errorf("step %d: %s tier %v, want %s", i, slug, tier, want)
			}
		}
	}
	recs := listAll(t, app)
	if len(recs) != 2 || recs[0].Slug != "demo-app" || recs[1].Slug != "demo-new" {
		t.Fatalf("list order (last_seen desc): %+v", recs)
	}
	n := recs[1]
	if n.FirstSeen == nil || n.LastSeen == nil || !n.FirstSeen.Equal(t0.Add(5*time.Second)) || !n.LastSeen.Equal(t0.Add(20*time.Second)) || n.Host != "mac-1" {
		t.Errorf("demo-new seen %v..%v host %q", n.FirstSeen, n.LastSeen, n.Host)
	}
}

// listAll reads the registry through the read API's query. The window starts
// in the future so no project counts as live and the order is last_seen desc.
func listAll(t *testing.T, pool *pgxpool.Pool) []api.ProjectSummary {
	t.Helper()
	now := time.Now().Add(24 * time.Hour)
	ps, err := (Reader{Pool: pool}).Projects(context.Background(), api.ProjectWindow{LiveSince: now, DayStart: now, WeekStart: now}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// Two hosts ingest concurrently, each seeing the same projects in opposite
// order. Project rows must be locked in one global order, or Postgres kills
// one transaction with a deadlock (40P01).
func TestProjectorConcurrentHostsDoNotDeadlock(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	const nProjects, rounds = 40, 15
	slugs := make([]string, nProjects)
	for i := range slugs {
		slugs[i] = fmt.Sprintf("proj-%02d", i)
	}
	hostBatch := func(host string, round int, order []string) domain.SpoolBatch {
		var evs []domain.SpoolEvent
		for i, slug := range order {
			n := round*10000 + i
			if host == "mac-2" {
				n += 5000
			}
			evs = append(evs, ev(n, "PostToolUse", host+"-"+slug, "", func(e *domain.SpoolEvent) { e.Project = slug; e.Tool = "Bash" }))
		}
		return domain.SpoolBatch{Host: host, HostKind: "mac", File: "2026-12-17.jsonl", Offset: 0, End: int64(round+1) * 100, Events: evs}
	}
	rev := slices.Clone(slugs)
	slices.Reverse(rev)
	var deadlocks int
	for round := 0; round < rounds; round++ {
		errs := make(chan error, 2)
		start := make(chan struct{})
		for _, h := range []struct {
			host  string
			order []string
		}{{"mac-1", slugs}, {"mac-2", rev}} {
			go func() {
				<-start
				_, err := (Projector{Pool: app}).Project(ctx, hostBatch(h.host, round, h.order))
				errs <- err
			}()
		}
		close(start)
		for range 2 {
			if err := <-errs; err != nil {
				if strings.Contains(err.Error(), "40P01") {
					deadlocks++
					continue
				}
				t.Fatal(err)
			}
		}
	}
	if deadlocks > 0 {
		t.Fatalf("%d deadlocks in %d rounds", deadlocks, rounds)
	}
}

// A table no migration granted stays closed to both runtime roles.
func TestFutureTablesGrantNothing(t *testing.T) {
	db := pgtest.New(t)
	admin := db.Pool(t, "")
	ctx := context.Background()
	if _, err := Migrate(ctx, admin, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `CREATE TABLE future_secret (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool(t, "ultron_app").Exec(ctx, `INSERT INTO future_secret VALUES (1)`); err == nil {
		t.Error("app: insert into an ungranted table allowed")
	}
	if _, err := db.Pool(t, "ultron_ro").Exec(ctx, `SELECT * FROM future_secret`); err == nil {
		t.Error("ro: select from an ungranted table allowed")
	}
}

type sessionRow struct{ Model, Effort, Perm, Source, Cwd string }

func sessionOf(t *testing.T, pool *pgxpool.Pool, id string) sessionRow {
	t.Helper()
	var r sessionRow
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(model, ''), coalesce(effort, ''), coalesce(perm, ''),
		coalesce(source, ''), coalesce(cwd, '') FROM session WHERE id = $1`, id).Scan(&r.Model, &r.Effort, &r.Perm, &r.Source, &r.Cwd); err != nil {
		t.Fatal(err)
	}
	return r
}

// Session attributes converge whatever the arrival order: model, effort and
// perm follow the latest event by (ts, id) that carries them; source and cwd
// the earliest.
func TestProjectorSessionIsOrderIndependent(t *testing.T) {
	const s = "sess-2"
	evs := []domain.SpoolEvent{
		ev(1, "SessionStart", s, "", func(e *domain.SpoolEvent) { e.Source = "startup"; e.Cwd = "."; e.Perm = "default" }),
		ev(2, "PreToolUse", s, "", func(e *domain.SpoolEvent) { e.Model = "opus"; e.Effort = "high"; e.Perm = "default"; e.Cwd = "./sub" }),
		ev(3, "PostToolUse", s, "", func(e *domain.SpoolEvent) { e.Model = "sonnet"; e.Effort = "high"; e.Perm = "acceptEdits" }),
		ev(4, "SessionStart", s, "", func(e *domain.SpoolEvent) { e.Source = "compact"; e.Model = "sonnet"; e.Cwd = "./other" }),
		ev(5, "PostToolUse", s, "", func(e *domain.SpoolEvent) { e.Model = "opus"; e.Effort = "xhigh"; e.Perm = "plan" }),
		ev(6, "PreCompact", s, "", nil),
		ev(7, "PostToolUse", s, "agent-9", func(e *domain.SpoolEvent) { e.Model = "haiku"; e.Effort = "low" }),
	}
	want := sessionRow{Model: "opus", Effort: "xhigh", Perm: "plan", Source: "startup", Cwd: "."}
	ctx := context.Background()
	orders := map[string][]int{"forward": {0, 1, 2, 3, 4, 5, 6}, "backward": {6, 5, 4, 3, 2, 1, 0}, "mixed": {5, 2, 0, 6, 4, 1, 3}}
	for name, order := range orders {
		app, _ := appDB(t)
		for i, k := range order {
			if _, err := (Projector{Pool: app}).Project(ctx, batch([]domain.SpoolEvent{evs[k]}, int64(i), int64(i+1))); err != nil {
				t.Fatal(err)
			}
		}
		if got := sessionOf(t, app, s); got != want {
			t.Errorf("%s: session %+v, want %+v", name, got, want)
		}
	}
}

// Run model and effort follow the latest event that carries them, by (ts, id),
// whatever the arrival order (05-followups, ULT-05 OOS; same class as m4).
func TestProjectorRunIsOrderIndependent(t *testing.T) {
	const s, a = "sess-3", "agent-3"
	evs := []domain.SpoolEvent{
		ev(1, "SubagentStart", s, a, nil),
		ev(2, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Model = "sonnet"; e.Effort = "high" }),
		ev(3, "PostToolUse", s, a, func(e *domain.SpoolEvent) { e.Model = "opus"; e.Effort = "low" }),
		ev(4, "PreToolUse", s, a, func(e *domain.SpoolEvent) { e.Tool = "Bash" }),
		ev(5, "PostToolUse", s, "", func(e *domain.SpoolEvent) { e.Model = "haiku"; e.Effort = "xhigh" }),
	}
	ctx := context.Background()
	orders := map[string][]int{"forward": {0, 1, 2, 3, 4}, "backward": {4, 3, 2, 1, 0}, "mixed": {1, 3, 2, 4, 0}}
	for name, order := range orders {
		app, _ := appDB(t)
		for i, k := range order {
			if _, err := (Projector{Pool: app}).Project(ctx, batch([]domain.SpoolEvent{evs[k]}, int64(i), int64(i+1))); err != nil {
				t.Fatal(err)
			}
		}
		got := map[string][2]string{}
		for _, r := range runs(t, app) {
			got[r.ID] = [2]string{r.Model, r.Effort}
		}
		want := map[string][2]string{a: {"opus", "low"}, s: {"haiku", "xhigh"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: model/effort %v, want %v", name, got, want)
		}
	}
}

// A downgrade below standard nulls the project's stored paths (session,
// run, event, project) and its standard-only text (handback, command head,
// commit subject, description) and nobody else's; an older standard event replayed
// after it is purged in its own batch; an upgrade refills the cwd.
func TestProjectorPurgesPathsOnDowngrade(t *testing.T) {
	app, admin := appDB(t)
	ctx := context.Background()
	p := Projector{Pool: app}
	in := func(slug string, tier domain.Tier) func(*domain.SpoolEvent) {
		return func(e *domain.SpoolEvent) { e.Project, e.Tier = slug, tier }
	}
	paths := func(slug, sess, agent string, i int, tier domain.Tier) []domain.SpoolEvent {
		set := in(slug, tier)
		return []domain.SpoolEvent{
			ev(i, "SessionStart", sess, "", func(e *domain.SpoolEvent) {
				set(e)
				e.Cwd = ".worktrees/repo/ITEM-1"
				e.Repo, e.Item = "repo", "ITEM-1"
			}),
			ev(i+1, "SubagentStart", sess, agent, func(e *domain.SpoolEvent) { set(e); e.Cwd = ".worktrees/repo/ITEM-2" }),
			ev(i+2, "PostToolUse", sess, agent, func(e *domain.SpoolEvent) { set(e); e.Tool = "Edit"; e.Target = ".worktrees/repo/ITEM-2/a.go" }),
			ev(i+3, "PostToolUse", sess, agent, func(e *domain.SpoolEvent) {
				set(e)
				e.Tool, e.CmdHead, e.Subject, e.Desc, e.Handback = "Bash", "git commit", "Add the parser", "ship it", "done: parser"
			}),
		}
	}
	text := func(slug string) int {
		t.Helper()
		var n int
		err := admin.QueryRow(ctx, `SELECT
			(SELECT count(*) FILTER (WHERE cmd_head IS NOT NULL) + count(*) FILTER (WHERE subject IS NOT NULL)
				+ count(*) FILTER (WHERE description IS NOT NULL) FROM run_event WHERE project_slug = $1)
			+ (SELECT count(*) FROM agent_run WHERE project_slug = $1 AND handback IS NOT NULL)`, slug).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	var off int64
	step := func(evs []domain.SpoolEvent) {
		t.Helper()
		for j := range evs {
			evs[j].ID = fmt.Sprintf("%032x", 100*off+int64(j))
		}
		if _, err := p.Project(ctx, batch(evs, off, off+10)); err != nil {
			t.Fatal(err)
		}
		off += 10
	}
	stored := func(slug string) int {
		t.Helper()
		var n int
		err := admin.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM session WHERE project_slug = $1 AND (cwd IS NOT NULL OR repo IS NOT NULL OR item IS NOT NULL OR cwd_key IS NOT NULL))
			+ (SELECT count(*) FROM agent_run WHERE project_slug = $1 AND (cwd IS NOT NULL OR cwd_key IS NOT NULL))
			+ (SELECT count(*) FROM run_event WHERE project_slug = $1 AND target IS NOT NULL)
			+ (SELECT count(*) FROM project WHERE slug = $1 AND root_path IS NOT NULL)`, slug).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	step(append(paths("demo-app", "s-1", "a-1", 1, domain.TierFull), paths("demo-other", "s-2", "a-2", 1, domain.TierStandard)...))
	if _, err := admin.Exec(ctx, `UPDATE project SET root_path = '/Users/alice/www/' || slug`); err != nil {
		t.Fatal(err)
	}
	// Anchor: the paths are there before the downgrade.
	if n := stored("demo-app"); n != 5 {
		t.Fatalf("anchor: demo-app stores %d paths, want 5 (session, 2 runs, event, project)", n)
	}
	if n := text("demo-app"); n != 4 {
		t.Fatalf("anchor: demo-app stores %d texts, want 4 (head, subject, description, handback)", n)
	}
	step([]domain.SpoolEvent{ev(10, "Stop", "s-1", "", in("demo-app", domain.TierTelemetry))})
	if n := stored("demo-app"); n != 0 {
		t.Errorf("after the downgrade demo-app stores %d paths", n)
	}
	if n := text("demo-app"); n != 0 {
		t.Errorf("after the downgrade demo-app stores %d texts", n)
	}
	if n := stored("demo-other"); n != 5 {
		t.Errorf("demo-other stores %d paths, want 5 (untouched)", n)
	}
	if n := text("demo-other"); n != 4 {
		t.Errorf("demo-other stores %d texts, want 4 (untouched)", n)
	}
	// A late standard event (spooled before the downgrade) does not stick.
	step(paths("demo-app", "s-3", "a-3", 5, domain.TierFull))
	if n := stored("demo-app") + text("demo-app"); n != 0 {
		t.Errorf("after a late standard batch demo-app stores %d paths and texts", n)
	}
	// Upgrade: the session's next cwd sticks again.
	step([]domain.SpoolEvent{ev(20, "PostToolUse", "s-1", "", func(e *domain.SpoolEvent) {
		in("demo-app", domain.TierStandard)(e)
		e.Tool, e.Cwd = "Bash", ".worktrees/repo/ITEM-3"
	})})
	var cwd *string
	if err := admin.QueryRow(ctx, `SELECT cwd FROM session WHERE id = 's-1'`).Scan(&cwd); err != nil || cwd == nil || *cwd != ".worktrees/repo/ITEM-3" {
		t.Errorf("after the upgrade session cwd %v (%v)", cwd, err)
	}
}

// The purge reaches each table through an index led by project_slug; on
// run_event that is run_event_standard_idx, whose predicate is the purge's.
func TestPurgeProjectPathsUsesIndexes(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+purgeProjectPaths, "demo-app")
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		text := strings.Join(lines, "\n")
		if strings.Contains(text, "Seq Scan") {
			t.Errorf("sequential scan\n%s", text)
		}
		for _, idx := range []string{"session_project_seen_idx", "agent_run_project_started_idx", "run_event_standard_idx", "project_pkey"} {
			if !strings.Contains(text, idx) {
				t.Errorf("plan does not use %s\n%s", idx, text)
			}
		}
		at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "run_event_standard_idx") })
		if at < 0 || at+1 >= len(lines) || !strings.Contains(lines[at+1], "Index Cond: (project_slug = 'demo-app'::text)") {
			t.Errorf("run_event_standard_idx without the slug as its Index Cond\n%s", text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
