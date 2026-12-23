package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func usage(i int, out int64) domain.UsageRow {
	return domain.UsageRow{MessageID: fmt.Sprintf("msg_%03d", i), Model: "claude-opus-x", Session: "sess-1",
		TS: t0.Add(time.Duration(i) * time.Second), Input: 2, Output: out, CacheCreation: 100, CacheRead: 50}
}

func TestProjectUsageIsIdempotentByMessageID(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	rows := []domain.UsageRow{usage(3, 10), usage(1, 10), usage(2, 10)}
	rows[2].Agent = "agent-1"

	if r, err := p.ProjectUsage(ctx, "mac-1", "mac", rows); err != nil || r.Accepted != 3 || r.Duplicate != 0 || len(r.NewIDs) != 3 {
		t.Fatalf("first: %+v %v", r, err)
	}
	if r, err := p.ProjectUsage(ctx, "mac-1", "mac", rows); err != nil || r.Accepted != 0 || r.Duplicate != 3 || len(r.NewIDs) != 0 {
		t.Fatalf("replay: %+v %v", r, err)
	}
	// A copy under another session, and a later line of the same call with
	// its final count: one row each, counts only grow.
	moved := usage(1, 25)
	moved.Session = "sess-resumed"
	lower := usage(2, 5)
	if r, err := p.ProjectUsage(ctx, "mac-2", "mac", []domain.UsageRow{moved, lower}); err != nil || r.Accepted != 0 || r.Duplicate != 2 {
		t.Fatalf("copies: %+v %v", r, err)
	}
	var n, out int64
	var sess, agent string
	if err := app.QueryRow(ctx, `SELECT count(*), sum(output_tokens) FROM api_usage`).Scan(&n, &out); err != nil || n != 3 || out != 25+10+10 {
		t.Fatalf("rows=%d output=%d err=%v", n, out, err)
	}
	if err := app.QueryRow(ctx, `SELECT session_id, coalesce((SELECT agent_id FROM api_usage WHERE message_id = 'msg_002'), '')
		FROM api_usage WHERE message_id = 'msg_001'`).Scan(&sess, &agent); err != nil || sess != "sess-1" || agent != "agent-1" {
		t.Fatalf("session=%q agent=%q err=%v", sess, agent, err)
	}
	for _, c := range counts(t, app) {
		if c.Name == "api_usage" && c.N != 3 {
			t.Fatalf("counts api_usage = %d", c.N)
		}
	}
}

// TE-01: a re-ship fills ctx on a row shipped without it; 'none' yields to
// 'chain'; nothing turns a value back into NULL or rewrites a chain.
func TestProjectUsageCtxOnlyImproves(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	chain := func(sys int64) *domain.Ctx {
		c := domain.Ctx{Method: domain.CtxChain}
		c.N[domain.CtxSystem], c.N[domain.CtxAssistant] = sys, 7
		return &c
	}
	read := func(id string) (method *string, sys, asst *int64) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT ctx_method, ctx_system, ctx_assistant FROM api_usage WHERE message_id = $1`, id).
			Scan(&method, &sys, &asst); err != nil {
			t.Fatal(err)
		}
		return
	}
	plain, none := usage(1, 10), usage(2, 10)
	none.Ctx = &domain.Ctx{Method: domain.CtxNone}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none}); err != nil {
		t.Fatal(err)
	}
	if m, s, _ := read("msg_001"); m != nil || s != nil {
		t.Fatalf("plain row has ctx %v %v", m, s)
	}
	if m, s, _ := read("msg_002"); m == nil || *m != "none" || s != nil {
		t.Fatalf("none row: method %v system %v", m, s)
	}
	plain.Ctx, none.Ctx = chain(40), chain(50)
	if r, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none}); err != nil || r.Duplicate != 2 {
		t.Fatalf("reship: %+v %v", r, err)
	}
	for id, want := range map[string]int64{"msg_001": 40, "msg_002": 50} {
		if m, s, a := read(id); m == nil || *m != "chain" || s == nil || *s != want || a == nil || *a != 7 {
			t.Fatalf("%s after reship: %v %v %v", id, m, s, a)
		}
	}
	plain.Ctx, none.Ctx = nil, &domain.Ctx{Method: domain.CtxNone}
	again := usage(2, 10)
	again.Ctx = chain(99)
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{again}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int64{"msg_001": 40, "msg_002": 50} {
		if m, s, _ := read(id); m == nil || *m != "chain" || s == nil || *s != want {
			t.Fatalf("%s regressed: %v %v", id, m, s)
		}
	}
}

// The table ties ctx_method to the classes: chain has all ten, none and NULL
// have none, whatever a writer other than the projector sends.
func TestUsageCtxShapeCheck(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	const ins = `INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
		cache_creation_tokens, cache_read_tokens, ctx_method, ctx_system, ctx_tools, ctx_claude_md, ctx_skills, ctx_lessons,
		ctx_file_read, ctx_tool_output, ctx_brief, ctx_handback, ctx_assistant)
		VALUES ($1, 'mac-1', 'sess-1', 'claude-opus-x', now(), 1, 1, 0, 0, $2, $3, 1, 1, 1, 1, 1, 1, 1, 1, $4)`
	if _, err := app.Exec(ctx, `INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, ins, "msg_ok", "chain", 1, 1); err != nil {
		t.Fatalf("full chain row: %v", err)
	}
	if _, err := app.Exec(ctx, `INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
		cache_creation_tokens, cache_read_tokens, ctx_method) VALUES ('msg_none', 'mac-1', 'sess-1', 'claude-opus-x', now(), 1, 1, 0, 0, 'none')`); err != nil {
		t.Fatalf("none row: %v", err)
	}
	for name, args := range map[string][]any{
		"chain with a NULL class": {"msg_bad1", "chain", 1, nil},
		"none with a class":       {"msg_bad2", "none", 1, nil},
		"NULL method with counts": {"msg_bad3", nil, 1, 1},
	} {
		_, err := app.Exec(ctx, ins, args...)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.ConstraintName != "api_usage_ctx_shape_check" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func pm(n int64) *int64 { return &n }

func chainPM(sys int64, share *int64) *domain.Ctx {
	c := domain.Ctx{Method: domain.CtxChain, ResolvedPM: share}
	c.N[domain.CtxSystem] = sys
	return &c
}

type provenance struct {
	method, version *string
	sys             *int64
	pm              *int16
	out             int64
}

func readProvenance(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) provenance {
	t.Helper()
	var p provenance
	if err := q.QueryRow(context.Background(), `SELECT ctx_method, harness_version, ctx_system, ctx_resolved_pm, output_tokens
		FROM api_usage WHERE message_id = $1`, id).Scan(&p.method, &p.version, &p.sys, &p.pm, &p.out); err != nil {
		t.Fatal(err)
	}
	return p
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// TE-01e: only the owner (the first session/agent to report a message)
// moves its ctx: a copy under another session or agent never fills NULL,
// never lifts 'none', and never brings its version or share along.
func TestProjectUsageCtxOwnerGate(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	plain, none, sub := usage(1, 10), usage(2, 10), usage(3, 10)
	none.Ctx = &domain.Ctx{Method: domain.CtxNone}
	sub.Agent, sub.Ctx = "agent-1", &domain.Ctx{Method: domain.CtxNone}
	for _, r := range []*domain.UsageRow{&plain, &none, &sub} {
		r.HarnessVersion = "2.1.339"
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none, sub}); err != nil {
		t.Fatal(err)
	}
	movedPlain, movedNone, otherAgent := plain, none, sub
	movedPlain.Session, movedNone.Session, otherAgent.Agent = "sess-resumed", "sess-resumed", "agent-2"
	for _, r := range []*domain.UsageRow{&movedPlain, &movedNone, &otherAgent} {
		r.HarnessVersion, r.Ctx = "2.1.350", chainPM(99, pm(900))
	}
	if _, err := p.ProjectUsage(ctx, "mac-2", "mac", []domain.UsageRow{movedPlain, movedNone, otherAgent}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"msg_001": "<nil>", "msg_002": "none", "msg_003": "none"} {
		if g := readProvenance(t, app, id); str(g.method) != want || str(g.version) != "2.1.339" || g.pm != nil {
			t.Fatalf("%s after a copy: %s %s %v", id, str(g.method), str(g.version), g.pm)
		}
	}
	// Control: the owner's own re-ship still improves each row.
	for _, r := range []*domain.UsageRow{&plain, &none, &sub} {
		r.HarnessVersion, r.Ctx = "2.1.350", chainPM(70, pm(800))
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none, sub}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"msg_001", "msg_002", "msg_003"} {
		if g := readProvenance(t, app, id); str(g.method) != "chain" || str(g.version) != "2.1.350" || g.pm == nil || *g.pm != 800 || *g.sys != 70 {
			t.Fatalf("%s after the owner: %s %s %v", id, str(g.method), str(g.version), g.pm)
		}
	}
}

// TE-01b: the share and the version move with ctx: written on insert and on
// the transition that writes ctx; a final chain keeps the harness that
// computed it, and a row without ctx keeps its version until ctx arrives.
func TestProjectUsageProvenanceMovesWithCtx(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	plain, none, chain, old := usage(1, 10), usage(2, 10), usage(3, 10), usage(4, 10)
	plain.HarnessVersion = "2.1.339"
	none.HarnessVersion, none.Ctx = "2.1.339", &domain.Ctx{Method: domain.CtxNone}
	chain.HarnessVersion, chain.Ctx = "2.1.340", chainPM(40, pm(612))
	old.Ctx = chainPM(30, nil) // an edge from before TE-01b
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none, chain, old}); err != nil {
		t.Fatal(err)
	}
	if g := readProvenance(t, app, "msg_001"); g.method != nil || str(g.version) != "2.1.339" || g.pm != nil {
		t.Fatalf("plain: %s %s %v", str(g.method), str(g.version), g.pm)
	}
	if g := readProvenance(t, app, "msg_002"); str(g.method) != "none" || str(g.version) != "2.1.339" || g.pm != nil {
		t.Fatalf("none: %s %s %v", str(g.method), str(g.version), g.pm)
	}
	if g := readProvenance(t, app, "msg_003"); str(g.method) != "chain" || str(g.version) != "2.1.340" || g.pm == nil || *g.pm != 612 {
		t.Fatalf("chain: %s %s %v", str(g.method), str(g.version), g.pm)
	}
	if g := readProvenance(t, app, "msg_004"); str(g.method) != "chain" || g.version != nil || g.pm != nil {
		t.Fatalf("old edge: %s %s %v", str(g.method), str(g.version), g.pm)
	}
	// Re-ship from a newer harness: NULL and none take it, the chains keep theirs.
	for _, r := range []*domain.UsageRow{&plain, &none, &chain, &old} {
		r.HarnessVersion, r.Ctx = "2.1.350", chainPM(99, pm(1000))
	}
	chain.Output = 20 // a count that grows still updates the row, not its ctx
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{plain, none, chain, old}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"msg_001", "msg_002"} {
		if g := readProvenance(t, app, id); str(g.method) != "chain" || str(g.version) != "2.1.350" || g.pm == nil || *g.pm != 1000 || *g.sys != 99 {
			t.Fatalf("%s after reship: %s %s %v", id, str(g.method), str(g.version), g.pm)
		}
	}
	if g := readProvenance(t, app, "msg_003"); str(g.version) != "2.1.340" || *g.pm != 612 || *g.sys != 40 || g.out != 20 {
		t.Fatalf("final chain rewritten: %s %v %d %d", str(g.version), *g.pm, *g.sys, g.out)
	}
	// The pre-TE-01b chain keeps its ctx and share; only its missing version fills.
	if g := readProvenance(t, app, "msg_004"); str(g.version) != "2.1.350" || g.pm != nil || *g.sys != 30 {
		t.Fatalf("old chain rewritten: %s %v %d", str(g.version), g.pm, *g.sys)
	}
}

// The version is the line's: a ctx improvement from an edge that sends none
// keeps the stored one, and a reset row takes the version its re-ship sends.
func TestProjectUsageCtxImprovementKeepsVersion(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	none, reset := usage(1, 10), usage(2, 10)
	none.HarnessVersion, none.Ctx = "2.1.339", &domain.Ctx{Method: domain.CtxNone}
	reset.HarnessVersion, reset.Ctx = "2.1.340", chainPM(40, pm(612))
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{none, reset}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ResetCtx(ctx, "2.1.340", false); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*domain.UsageRow{&none, &reset} {
		r.HarnessVersion, r.Ctx = "", chainPM(50, nil)
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{none, reset}); err != nil {
		t.Fatal(err)
	}
	for id, v := range map[string]string{"msg_001": "2.1.339", "msg_002": "2.1.340"} {
		if g := readProvenance(t, app, id); str(g.method) != "chain" || *g.sys != 50 || str(g.version) != v {
			t.Fatalf("%s: %s %v version %s", id, str(g.method), g.sys, str(g.version))
		}
	}
	if _, err := p.ResetCtx(ctx, "2.1.340", false); err != nil {
		t.Fatal(err)
	}
	reset.HarnessVersion, reset.Ctx = "2.1.341", chainPM(60, pm(700))
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{reset}); err != nil {
		t.Fatal(err)
	}
	if g := readProvenance(t, app, "msg_002"); *g.sys != 60 || *g.pm != 700 || str(g.version) != "2.1.341" {
		t.Fatalf("reship after reset: %v %v version %s", g.sys, g.pm, str(g.version))
	}
}

// 0014's checks hold whatever a writer other than the projector sends.
func TestUsageProvenanceChecks(t *testing.T) {
	app, _ := appDB(t)
	ctx := context.Background()
	const ins = `INSERT INTO api_usage (message_id, host_id, session_id, model, ts, input_tokens, output_tokens,
		cache_creation_tokens, cache_read_tokens, ctx_method, ctx_system, ctx_tools, ctx_claude_md, ctx_skills, ctx_lessons,
		ctx_file_read, ctx_tool_output, ctx_brief, ctx_handback, ctx_assistant, ctx_resolved_pm, harness_version)
		VALUES ($1, 'mac-1', 'sess-1', 'claude-opus-x', now(), 1, 1, 0, 0, $2, $3, $3, $3, $3, $3, $3, $3, $3, $3, $3, $4, $5)`
	if _, err := app.Exec(ctx, `INSERT INTO host (id, name, kind) VALUES ('mac-1', 'mac-1', 'mac') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]any{
		"chain with share":  {"msg_ok1", "chain", 1, 0, "2.1.345-beta+1"},
		"chain share 1000":  {"msg_ok2", "chain", 1, 1000, nil},
		"none with version": {"msg_ok3", "none", nil, nil, "2.1.339"},
		"no ctx, version":   {"msg_ok4", nil, nil, nil, "2.1.339"},
	} {
		if _, err := app.Exec(ctx, ins, args...); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		args       []any
		constraint string
	}{
		"share over 1000":    {[]any{"msg_bad1", "chain", 1, 1001, nil}, "api_usage_ctx_resolved_pm_check"},
		"negative share":     {[]any{"msg_bad2", "chain", 1, -1, nil}, "api_usage_ctx_resolved_pm_check"},
		"share on none":      {[]any{"msg_bad3", "none", nil, 500, nil}, "api_usage_ctx_provenance_check"},
		"share without ctx":  {[]any{"msg_bad4", nil, nil, 500, nil}, "api_usage_ctx_provenance_check"},
		"version too long":   {[]any{"msg_bad5", nil, nil, nil, strings.Repeat("1", 33)}, "api_usage_harness_version_check"},
		"version with space": {[]any{"msg_bad6", nil, nil, nil, "2.1 3"}, "api_usage_harness_version_check"},
		"version with slash": {[]any{"msg_bad7", nil, nil, nil, "2.1/3"}, "api_usage_harness_version_check"},
		"empty version":      {[]any{"msg_bad8", nil, nil, nil, ""}, "api_usage_harness_version_check"},
		"version, newline":   {[]any{"msg_bad9", nil, nil, nil, "2.1.3\n"}, "api_usage_harness_version_check"},
	} {
		_, err := app.Exec(ctx, ins, c.args...)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.ConstraintName != c.constraint {
			t.Errorf("%s: %v, want %s", name, err, c.constraint)
		}
	}
}

// reset-ctx NULLs the ctx of one exact harness version and nothing else; a
// dry run counts the same rows and writes nothing; a re-ship then refills.
func TestResetCtxScope(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	rows := []domain.UsageRow{usage(1, 10), usage(2, 10), usage(3, 10), usage(4, 10), usage(5, 10), usage(6, 10)}
	rows[0].HarnessVersion, rows[0].Ctx = "2.1.340", chainPM(40, pm(300))
	rows[1].HarnessVersion, rows[1].Ctx = "2.1.340", &domain.Ctx{Method: domain.CtxNone}
	rows[2].HarnessVersion = "2.1.340" // no ctx: nothing to reset
	rows[3].HarnessVersion, rows[3].Ctx = "2.1.341", chainPM(41, pm(900))
	rows[4].HarnessVersion, rows[4].Ctx = "2.1.340.1", chainPM(42, pm(900)) // starts with the version, is not it
	rows[5].Ctx = chainPM(43, nil)                                          // no version
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", rows); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var s string
		if err := app.QueryRow(ctx, `SELECT string_agg(concat_ws(',', message_id, ctx_method, ctx_system, ctx_assistant,
			ctx_resolved_pm, harness_version, output_tokens), ';' ORDER BY message_id) FROM api_usage`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	n, err := p.ResetCtx(ctx, "2.1.340", true)
	if err != nil || len(n) != 2 || n["chain"] != 1 || n["none"] != 1 {
		t.Fatalf("dry run %v %v", n, err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("dry run wrote:\n%s\n%s", before, after)
	}
	if n, err := p.ResetCtx(ctx, "2.1.340", false); err != nil || len(n) != 2 || n["chain"] != 1 || n["none"] != 1 {
		t.Fatalf("reset %v %v", n, err)
	}
	for _, id := range []string{"msg_001", "msg_002", "msg_003"} {
		g := readProvenance(t, app, id)
		if g.method != nil || g.sys != nil || g.pm != nil || str(g.version) != "2.1.340" || g.out != 10 {
			t.Fatalf("%s after reset: %s %v %v %s", id, str(g.method), g.sys, g.pm, str(g.version))
		}
	}
	for id, sys := range map[string]int64{"msg_004": 41, "msg_005": 42, "msg_006": 43} {
		if g := readProvenance(t, app, id); str(g.method) != "chain" || g.sys == nil || *g.sys != sys {
			t.Fatalf("%s reset out of scope: %s %v", id, str(g.method), g.sys)
		}
	}
	if n, err := p.ResetCtx(ctx, "2.1.340", false); err != nil || len(n) != 0 {
		t.Fatalf("second reset %v %v", n, err)
	}
	rows[0].Ctx = chainPM(77, pm(950))
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", rows[:1]); err != nil {
		t.Fatal(err)
	}
	if g := readProvenance(t, app, "msg_001"); str(g.method) != "chain" || *g.sys != 77 || *g.pm != 950 {
		t.Fatalf("reship after reset: %s %v %v", str(g.method), g.sys, g.pm)
	}
}

// A row stored before TE-01b (final chain, no version) takes the version of
// its own line on a re-ship, so reset-ctx can reach it; a copy under another
// session or agent does not, and the share never moves without ctx.
func TestProjectUsageFillsMissingVersionFromOwner(t *testing.T) {
	app, _ := appDB(t)
	p := Projector{Pool: app}
	ctx := context.Background()
	main, sub, copied := usage(1, 10), usage(2, 10), usage(3, 10)
	sub.Agent = "agent-1"
	for _, r := range []*domain.UsageRow{&main, &sub, &copied} {
		r.Ctx = chainPM(30, nil)
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{main, sub, copied}); err != nil {
		t.Fatal(err)
	}
	moved := copied
	moved.Session = "sess-resumed"
	other := sub
	other.Agent = "agent-2"
	for _, r := range []*domain.UsageRow{&main, &sub, &moved, &other} {
		r.HarnessVersion, r.Ctx = "2.1.345", chainPM(99, pm(800))
	}
	other.HarnessVersion = "2.1.344"
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{other}); err != nil {
		t.Fatal(err)
	}
	if g := readProvenance(t, app, "msg_002"); g.version != nil {
		t.Fatalf("a copy under another agent set the version: %s", str(g.version))
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{main, sub, moved}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"msg_001", "msg_002"} {
		if g := readProvenance(t, app, id); str(g.version) != "2.1.345" || g.pm != nil || *g.sys != 30 {
			t.Fatalf("%s: version %s pm %v sys %d", id, str(g.version), g.pm, *g.sys)
		}
	}
	if g := readProvenance(t, app, "msg_003"); g.version != nil {
		t.Fatalf("a copy under another session set the version: %s", str(g.version))
	}
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{other}); err != nil {
		t.Fatal(err)
	}
	main.HarnessVersion = "2.1.350"
	if _, err := p.ProjectUsage(ctx, "mac-1", "mac", []domain.UsageRow{main}); err != nil {
		t.Fatal(err)
	}
	if g := readProvenance(t, app, "msg_002"); str(g.version) != "2.1.345" {
		t.Fatalf("another agent rewrote the version: %s", str(g.version))
	}
	if g := readProvenance(t, app, "msg_001"); str(g.version) != "2.1.345" {
		t.Fatalf("a set version was rewritten: %s", str(g.version))
	}
}
