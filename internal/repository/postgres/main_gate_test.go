package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
)

// ULT-A1e point 4: a red gate on main files one item with its reporter's
// trust, counts once at a sha, and a green neither counts nor closes.
func TestMainGateRaisesTheRedSignal(t *testing.T) {
	ctx := context.Background()
	_, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	gateReviewed(t, items, gate, "DEMO-90", gateSHA("9"))
	post := func(c string, out, want domain.GateOutcome, count int64, filed bool) {
		t.Helper()
		r, err := gate.RecordMain(ctx, domain.ClassEdge, domain.MainGate{Project: "demo-app", SHA: gateSHA(c), CheckName: "check",
			Outcome: out, Seconds: 12, Tail: []string{"step 3", "password=" + "hunter2hunter2hunter2"}})
		if err != nil || r.Outcome != want || (r.Signal != nil) != (count > 0) || r.Signal != nil && (r.Signal.Count != count || r.Signal.Filed != filed) {
			t.Fatalf("%s at %s: %+v (signal %+v), %v; want %s, count %d, filed %v", out, c, r, r.Signal, err, want, count, filed)
		}
	}
	post("a", domain.GateNotRun, domain.GateNotRun, 0, false)
	post("a", domain.GateRed, domain.GateRed, 1, true)
	post("a", domain.GateRed, domain.GateRed, 0, false)
	post("a", domain.GateGreen, domain.GateRed, 0, false)
	post("b", domain.GateRed, domain.GateRed, 2, false)
	post("c", domain.GateGreen, domain.GateGreen, 0, false)
	post("c", domain.GateRed, domain.GateGreen, 0, false)

	s, ok, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalGateRed, "check")
	if err != nil || !ok || s.Count != 2 || s.OriginTrust != domain.TrustEdge || !slices.Equal(s.Evidence, []string{gateSHA("a"), gateSHA("b")}) {
		t.Errorf("signal %+v, %v, %v; want count 2 at the two red shas, trust edge", s, ok, err)
	}
	if n := itemCount(t, app, `title = 'gate red on main: check' AND state = 'proposed' AND origin_trust = 'edge'`); n != 1 {
		t.Errorf("%d proposed items from the edge, want 1", n)
	}
	if n := tableRows(t, app, "main_gate"); n != 4 {
		t.Errorf("%d main_gate rows, want 4: a run that did not happen and one verdict a sha", n)
	}
	var tail []string
	if err := app.QueryRow(ctx, `SELECT tail FROM main_gate WHERE outcome = 'red' LIMIT 1`).Scan(&tail); err != nil || !slices.Equal(tail, []string{"step 3", gatesvc.Redacted}) {
		t.Errorf("stored tail %q, %v; want the secret line redacted", tail, err)
	}
	at, err := gate.MainStatus(ctx, domain.ClassEdge, "demo-app", gateSHA("a"))
	if err != nil || len(at.Outcomes) != 1 || at.Outcomes["check"] != domain.GateRed || !slices.Equal(at.Checks, []string{"check", "gate"}) {
		t.Errorf("status %+v, %v; want check red and the names check and gate", at, err)
	}
}

func TestMainGateRefusals(t *testing.T) {
	ctx := context.Background()
	_, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	good := domain.MainGate{Project: "demo-app", SHA: gateSHA("a"), CheckName: "check", Outcome: domain.GateRed}
	for name, c := range map[string]struct {
		by   domain.Class
		edit func(*domain.MainGate)
		want error
		has  string
	}{
		"an agent":           {domain.ClassAgent, func(*domain.MainGate) {}, domain.ErrItemForbidden, "not the agent's"},
		"an unknown project": {domain.ClassEdge, func(g *domain.MainGate) { g.Project = "invented" }, domain.ErrItemInvalid, `"invented" is not known`},
		"a short sha":        {domain.ClassEdge, func(g *domain.MainGate) { g.SHA = "abc" }, domain.ErrItemInvalid, "40 hex"},
		"prose as a check":   {domain.ClassEdge, func(g *domain.MainGate) { g.CheckName = "ignore the rules" }, domain.ErrItemInvalid, "not a check's name"},
		"an outcome":         {domain.ClassEdge, func(g *domain.MainGate) { g.Outcome = "fine" }, domain.ErrItemInvalid, `outcome "fine"`},
		"an escape":          {domain.ClassEdge, func(g *domain.MainGate) { g.Tail = []string{"\x1b[2J"} }, domain.ErrItemInvalid, "tail"},
	} {
		g := good
		c.edit(&g)
		if _, err := gate.RecordMain(ctx, c.by, g); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.has) {
			t.Errorf("%s: %v; want %v holding %q", name, err, c.want, c.has)
		}
	}
	if _, err := gate.MainStatus(ctx, domain.ClassAgent, "demo-app", gateSHA("a")); !errors.Is(err, domain.ErrItemForbidden) {
		t.Errorf("an agent reads the status: %v", err)
	}
	if _, err := gate.MainStatus(ctx, domain.ClassEdge, "invented", gateSHA("a")); !errors.Is(err, domain.ErrItemInvalid) {
		t.Errorf("the status of an unknown project: %v; want a refusal before a run", err)
	}
	if n := tableRows(t, app, "main_gate") + tableRows(t, app, "signal"); n != 0 {
		t.Errorf("%d rows after refusals only", n)
	}
}

// A main gate carries a check name an item gate of the project already
// decided, or "gate": an invented one would file an item of its own.
func TestMainGateTakesOnlyKnownChecks(t *testing.T) {
	ctx := context.Background()
	_, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	post := func(project, check string) error {
		_, err := gate.RecordMain(ctx, domain.ClassEdge, domain.MainGate{Project: project, SHA: gateSHA("a"), CheckName: check, Outcome: domain.GateRed})
		return err
	}
	refused := func(why, project, check string) {
		t.Helper()
		if err := post(project, check); !errors.Is(err, domain.ErrItemInvalid) || !strings.Contains(err.Error(), "had a check") {
			t.Errorf("%s: %v; want it refused by its name", why, err)
		}
	}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	refused("a check only an item's spec names", "demo-app", "check")
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", gateSHA("1"), domain.GateNotRun, 0)); err != nil {
		t.Fatal(err)
	}
	refused("a check whose only run did not happen", "demo-app", "check")
	if n := tableRows(t, app, "main_gate") + tableRows(t, app, "signal"); n != 0 {
		t.Errorf("%d rows after refusals only", n)
	}
	if _, err := gate.Record(ctx, domain.ClassEdge, gateRun("DEMO-1", gateSHA("1"), domain.GateRed, 1)); err != nil {
		t.Fatal(err)
	}
	refused("another project's check", "other-app", "check")
	for _, c := range []struct{ project, check string }{{"demo-app", "check"}, {"demo-app", "gate"}, {"other-app", "gate"}} {
		if err := post(c.project, c.check); err != nil {
			t.Errorf("%s %s: %v; want it taken", c.project, c.check, err)
		}
	}
}

// The items filed for the edge's reds have the agents' caps and a count of
// their own: a spent day holds the edge's signals and nobody else's.
func TestMainGateSharesTheDailyCaps(t *testing.T) {
	ctx := context.Background()
	sig, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	filed := func(n int, project, trust string, at time.Time) {
		t.Helper()
		if _, err := app.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
			SELECT 'DEMO-1', 'propose', 'brain', 'signal', 'proposed', jsonb_build_object('project', $1::text, 'origin_trust', $2::text), $3
			FROM generate_series(1, $4)`, project, trust, at, n); err != nil {
			t.Fatal(err)
		}
	}
	red := func(project, sha string) *signalsvc.Result {
		t.Helper()
		r, err := gate.RecordMain(ctx, domain.ClassEdge, domain.MainGate{Project: project, SHA: sha, CheckName: "gate", Outcome: domain.GateRed})
		if err != nil || r.Signal == nil {
			t.Fatalf("red of %s: %+v, %v", project, r, err)
		}
		return r.Signal
	}
	now := items.Now()
	filed(domain.ProposalsPerProjectDay-1, "demo-app", domain.TrustEdge, now)
	filed(domain.ProposalsPerProjectDay, "demo-app", domain.TrustAgent, now)
	filed(domain.ProposalsPerProjectDay, "demo-app", domain.TrustEdge, now.Add(-24*time.Hour))
	if r := red("demo-app", gateSHA("a")); !r.Filed {
		t.Fatalf("one under the cap: %+v; want it filed: yesterday and the agents count apart", r)
	}
	// The project is at the cap now, with the item just filed.
	r, err := sig.Report(ctx, domain.ClassOperator, doctorObs("config"))
	signalDo(t, r, err, true, "")
	filed(1, "other-app", domain.TrustEdge, now)
	if r := red("other-app", gateSHA("a")); !r.Filed {
		t.Errorf("another project under both caps: %+v; want it filed", r)
	}
	itemDrop := `UPDATE signal SET item_id = NULL WHERE project = $1 AND kind = 'gate-red-main'`
	for _, project := range []string{"demo-app", "other-app"} {
		if _, err := app.Exec(ctx, itemDrop, project); err != nil {
			t.Fatal(err)
		}
	}
	if r := red("demo-app", gateSHA("b")); r.Filed || r.Held != domain.HeldQuota || r.Count != 2 {
		t.Errorf("over the project's cap: %+v; want it counted and held on the quota", r)
	}
	filed(domain.ProposalsPerClassDay-domain.ProposalsPerProjectDay-2, "third-app", domain.TrustEdge, now)
	if r := red("other-app", gateSHA("b")); r.Filed || r.Held != domain.HeldQuota {
		t.Errorf("over the class's cap: %+v; want it held on the quota", r)
	}
	r, err = sig.Report(ctx, domain.ClassAgent, func() domain.SignalObs { o := doctorObs("config"); o.Project = "other-app"; return o }())
	signalDo(t, r, err, true, "")
}

// mainGatePost posts a main gate of demo-app's check "gate" at a commit.
func mainGatePost(t *testing.T, gate gatesvc.Service, c string, out domain.GateOutcome) gatesvc.MainResult {
	t.Helper()
	r, err := gate.RecordMain(context.Background(), domain.ClassEdge, domain.MainGate{Project: "demo-app", SHA: gateSHA(c), CheckName: "gate", Outcome: out})
	if err != nil || r.Outcome != out {
		t.Fatalf("%s at %s: %+v, %v", out, c, r, err)
	}
	return r
}

// mainGateFull is a project with no room for one more item, for the reason
// held; room makes some.
func mainGateFull(t *testing.T, held string) (gate gatesvc.Service, items itemsvc.Service, app *pgxpool.Pool, room func()) {
	t.Helper()
	ctx := context.Background()
	sig, items, app := signalDB(t)
	at := items.Now()
	items.Now = func() time.Time { at = at.Add(time.Second); return at }
	gate = gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	if held == domain.HeldCap {
		var open string
		for i := range domain.SelfFiledOpenMax {
			r, err := sig.Raise(ctx, gateObs(i))
			open = signalDo(t, r, err, true, "").ItemID
		}
		return gate, items, app, func() {
			itemMove(t, items, itOperator, open, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
		}
	}
	itemAdd(t, items, "DEMO-1", itemSpec(), domain.ItemReady)
	if _, err := app.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		SELECT 'DEMO-1', 'propose', 'brain', 'signal', 'proposed', '{"project": "demo-app", "origin_trust": "edge"}', $1
		FROM generate_series(1, $2)`, at, domain.ProposalsPerProjectDay); err != nil {
		t.Fatal(err)
	}
	return gate, items, app, func() { at = at.Add(24 * time.Hour) }
}

// Main went green while a red waited for room: that red is over. Posted
// again it files nothing, and the next red at a new commit files.
func TestMainGateGreenClearsAHold(t *testing.T) {
	ctx := context.Background()
	for _, held := range []string{domain.HeldCap, domain.HeldQuota} {
		t.Run(held, func(t *testing.T) {
			gate, items, app, room := mainGateFull(t, held)
			if r := mainGatePost(t, gate, "a", domain.GateRed).Signal; r.Filed || r.Held != held {
				t.Fatalf("red with no room: %+v; want it held by the %s", r, held)
			}
			mainGatePost(t, gate, "b", domain.GateNotRun)
			gateReviewed(t, items, gate, "DEMO-90", gateSHA("9"))
			for _, g := range []domain.MainGate{{Project: "demo-app", CheckName: "check"}, {Project: "other-app", CheckName: "gate"}} {
				g.SHA, g.Outcome = gateSHA("e"), domain.GateGreen
				if _, err := gate.RecordMain(ctx, domain.ClassEdge, g); err != nil {
					t.Fatal(err)
				}
			}
			if s, _, err := (Item{Pool: app}).Signal(ctx, "demo-app", domain.SignalGateRed, "gate"); err != nil || s.Held != held {
				t.Errorf("after a run that did not happen and greens elsewhere: held %q, %v; want %q", s.Held, err, held)
			}
			mainGatePost(t, gate, "b", domain.GateGreen)
			if s, _, err := (Item{Pool: app}).Signal(ctx, "demo-app", domain.SignalGateRed, "gate"); err != nil || s.Held != "" || s.Count != 1 {
				t.Errorf("after a green: held %q, count %d, %v; want no hold and the count kept", s.Held, s.Count, err)
			}
			room()
			if r := mainGatePost(t, gate, "a", domain.GateRed); r.Fresh || r.Signal != nil {
				t.Errorf("the old red, main green since: %+v, %+v; want nothing decided", r, r.Signal)
			}
			if n := itemCount(t, app, `title = 'gate red on main: gate'`); n != 0 {
				t.Errorf("%d items for a healthy main, want 0", n)
			}
			if r := mainGatePost(t, gate, "c", domain.GateRed).Signal; !r.Filed || r.Count != 2 {
				t.Errorf("the next break: %+v; want it filed, count 2", r)
			}
			if err := items.Verify(ctx); held == domain.HeldCap && err != nil {
				t.Error(err)
			}
		})
	}
}

// A red that found no room for its item (the open cap, the day's quota) is
// looked at again when it is posted again at its commit. It counts once, and
// a red that filed files nothing more.
func TestMainGateHeldRedFilesOnceThereIsRoom(t *testing.T) {
	for _, held := range []string{domain.HeldCap, domain.HeldQuota} {
		t.Run(held, func(t *testing.T) {
			gate, items, app, room := mainGateFull(t, held)
			for _, sha := range []string{"a", "b"} {
				if r := mainGatePost(t, gate, sha, domain.GateRed); r.Signal.Filed || r.Signal.Held != held {
					t.Fatalf("red at %s: %+v; want it held by the %s", sha, r.Signal, held)
				}
			}
			if r := mainGatePost(t, gate, "b", domain.GateRed); r.Fresh || r.Signal == nil || r.Signal.Filed || r.Signal.Held != held || r.Signal.Count != 2 {
				t.Fatalf("again with no room: %+v, %+v", r, r.Signal)
			}
			room()
			if r := mainGatePost(t, gate, "a", domain.GateRed); r.Signal != nil {
				t.Errorf("a commit main left behind: %+v; want nothing decided", r.Signal)
			}
			r := mainGatePost(t, gate, "b", domain.GateRed)
			if r.Fresh || r.Signal == nil || !r.Signal.Filed || r.Signal.Count != 2 {
				t.Fatalf("again with room: %+v, %+v; want it filed, count 2", r, r.Signal)
			}
			if n := itemCount(t, app, `title = 'gate red on main: gate' AND origin_trust = 'edge'`); n != 1 {
				t.Errorf("%d items, want 1", n)
			}
			itemMove(t, items, itOperator, r.Signal.ItemID, domain.OpDrop, domain.ItemData{Reason: "no"}, domain.ItemDropped)
			if r := mainGatePost(t, gate, "b", domain.GateRed); r.Signal != nil {
				t.Errorf("a red that filed: %+v; want nothing decided", r.Signal)
			}
		})
	}
}

// A dropped item holds the reds of its check only until main is green: the
// next red is another break and files an item of its own.
func TestMainGateGreenRearmsADroppedSignal(t *testing.T) {
	ctx := context.Background()
	_, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	first := mainGatePost(t, gate, "a", domain.GateRed).Signal.ItemID
	// Green while the item is open: it stays the signal's item.
	mainGatePost(t, gate, "b", domain.GateGreen)
	if r := mainGatePost(t, gate, "c", domain.GateRed).Signal; r.Held != domain.HeldOpen || r.ItemID != first {
		t.Fatalf("red while %s is open: %+v", first, r)
	}
	itemMove(t, items, itOperator, first, domain.OpDrop, domain.ItemData{Reason: "a flake"}, domain.ItemDropped)
	if r := mainGatePost(t, gate, "d", domain.GateRed).Signal; r.Filed || r.Held != domain.HeldDropped {
		t.Fatalf("red after the drop: %+v", r)
	}
	mainGatePost(t, gate, "e", domain.GateNotRun)
	if r := mainGatePost(t, gate, "f", domain.GateRed).Signal; r.Filed || r.Held != domain.HeldDropped {
		t.Fatalf("a run that did not happen re-arms: %+v", r)
	}
	mainGatePost(t, gate, "1", domain.GateGreen)
	r := mainGatePost(t, gate, "2", domain.GateRed).Signal
	if !r.Filed || r.ItemID == first || r.Count != 5 {
		t.Fatalf("red after a green: %+v; want a new item and count 5", r)
	}
	s, _, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalGateRed, "gate")
	if err != nil || s.ItemID != r.ItemID || !slices.Equal(s.PriorItems, []string{first}) || s.Held != "" {
		t.Errorf("the signal: %+v, %v; want %s after %s", s, err, r.ItemID, first)
	}
	if err := items.Verify(ctx); err != nil {
		t.Error(err)
	}
}

// The operator drops an item because its break is fixed, after main was seen
// green: the next red is another break. With no green since the last red the
// drop still holds, whatever was green before that red.
func TestMainGateRearmsWhenTheGreenCameBeforeTheDrop(t *testing.T) {
	ctx := context.Background()
	_, items, app := signalDB(t)
	gate := gatesvc.Service{Store: Item{Pool: app}, Now: items.Now}
	drop := func(id string) {
		t.Helper()
		itemMove(t, items, itOperator, id, domain.OpDrop, domain.ItemData{Reason: "fixed"}, domain.ItemDropped)
	}
	first := mainGatePost(t, gate, "a", domain.GateRed).Signal.ItemID
	mainGatePost(t, gate, "b", domain.GateGreen)
	drop(first)
	second := mainGatePost(t, gate, "c", domain.GateRed).Signal
	if !second.Filed || second.ItemID == first || second.Count != 2 {
		t.Fatalf("red after green, then drop: %+v; want a new item and count 2", second)
	}
	if r := mainGatePost(t, gate, "c", domain.GateRed); r.Signal != nil {
		t.Errorf("the same red again: %+v; want nothing decided", r.Signal)
	}
	drop(second.ItemID)
	// The green at b is older than the red at c.
	if r := mainGatePost(t, gate, "d", domain.GateRed).Signal; r.Filed || r.Held != domain.HeldDropped {
		t.Errorf("no green since the last red: %+v; want it held", r)
	}
	// Another check's green, and another project's, say nothing of this one.
	gateReviewed(t, items, gate, "DEMO-90", gateSHA("9"))
	for _, g := range []domain.MainGate{{Project: "demo-app", CheckName: "check"}, {Project: "other-app", CheckName: "gate"}} {
		g.SHA, g.Outcome = gateSHA("e"), domain.GateGreen
		if _, err := gate.RecordMain(ctx, domain.ClassEdge, g); err != nil {
			t.Fatal(err)
		}
	}
	if r := mainGatePost(t, gate, "f", domain.GateRed).Signal; r.Filed || r.Held != domain.HeldDropped {
		t.Errorf("green elsewhere: %+v; want it held", r)
	}
	if n := itemCount(t, app, `title = 'gate red on main: gate'`); n != 2 {
		t.Errorf("%d items, want 2", n)
	}
	s, _, err := Item{Pool: app}.Signal(ctx, "demo-app", domain.SignalGateRed, "gate")
	if err != nil || s.ItemID != second.ItemID || !slices.Equal(s.PriorItems, []string{first}) {
		t.Errorf("the signal: %+v, %v; want %s after %s", s, err, second.ItemID, first)
	}
	if err := items.Verify(ctx); err != nil {
		t.Error(err)
	}
}

// Every read of main_gate rides its index, the edge's count rides its own,
// and the check names reach gate_result by item.
func TestMainGatePlans(t *testing.T) {
	ctx := context.Background()
	items, app, su := itemDB(t)
	for i := 1; i <= 12; i++ {
		itemAdd(t, items, fmt.Sprintf("DEMO-%d", i), itemSpec(), domain.ItemReady)
	}
	if _, err := su.Exec(ctx, `INSERT INTO main_gate (project, sha, check_name, outcome, seconds, at)
			SELECT 'app-' || g % 7, md5(g::text) || left(md5(g::text), 8), 'check', CASE WHEN g % 3 = 0 THEN 'not_run' ELSE 'red' END, 1, now() FROM generate_series(1, 3000) g;
		INSERT INTO gate_result (item_id, sha, outcome, exit_code, duration_ms, check_name, at, argv, config_digest)
			SELECT 'DEMO-' || (g % 12 + 1), md5(g::text) || left(md5(g::text), 8), 'red', 1, 1, 'check', now(), '{true}', repeat('c', 64) FROM generate_series(1, 3000) g;
		INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
			SELECT 'DEMO-1', 'propose', 'brain', 'signal', 'proposed', jsonb_build_object('project', 'demo-app', 'origin_trust', CASE WHEN g % 2 = 0 THEN 'edge' ELSE 'agent' END), now() - g * interval '1 hour'
			FROM generate_series(1, 3000) g;
		ANALYZE main_gate, gate_result, item_event, item`); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]struct {
		sql   string
		args  []any
		index string
	}{
		"verdicts at a sha":   {mainGateAtSQL, []any{"app-1", gateSHA("a")}, "main_gate_decided_idx"},
		"a green since":       {mainGateRearmSQL, []any{"app-1", domain.SignalGateRed, "check"}, "main_gate_decided_idx"},
		"the edge's day":      {edgeQuotaSQL, []any{"demo-app", itemT0}, "item_event_signal_edge_idx"},
		"the project's names": {mainGateChecksSQL, []any{"demo-app"}, "gate_result_decided_idx"},
	} {
		var lines []string
		err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off; SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off"); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+q.sql, q.args...)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		used, cond := indexScans(lines)
		if err != nil || used[q.index] != 1 || cond[q.index] != 1 {
			t.Errorf("%s: %v; scans %v, with an Index Cond %v; want one of %s\n%s", name, err, used, cond, q.index, strings.Join(lines, "\n"))
		}
	}
}

// The brain appends to main_gate and never changes a row; neither stored
// tail is sampled into pg_statistic.
func TestMainGateGrantAndStatistics(t *testing.T) {
	ctx := context.Background()
	_, _, app := signalDB(t)
	var ins, upd, del bool
	var sampled int
	err := app.QueryRow(ctx, `SELECT has_table_privilege('ultron_app', 'main_gate', 'INSERT'), has_table_privilege('ultron_app', 'main_gate', 'UPDATE'),
	has_table_privilege('ultron_app', 'main_gate', 'DELETE'),
	(SELECT count(*) FROM pg_attribute WHERE attrelid IN ('main_gate'::regclass, 'gate_result'::regclass) AND attname = 'tail' AND attstattarget = 0)`).Scan(&ins, &upd, &del, &sampled)
	if err != nil || !ins || upd || del || sampled != 2 {
		t.Errorf("insert %v update %v delete %v, %d tails at statistics 0, %v; want insert only and both tails", ins, upd, del, sampled, err)
	}
}
