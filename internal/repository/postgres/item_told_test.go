package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

func asked(t *testing.T, svc itemsvc.Service, id, kind, question string) (seq int64) {
	t.Helper()
	itemMove(t, svc, domain.PrincipalOperator, id, domain.OpBlock, domain.ItemData{BlockKind: kind, Reason: question}, domain.ItemBlocked)
	return itemLast(t, svc, id).Seq
}

func TestItemAnswer(t *testing.T) {
	ctx := context.Background()
	svc, _, su := itemDB(t)
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	first := asked(t, svc, "DEMO-1", domain.BlockNeedsInput, "Which prefix?")
	for name, c := range map[string]struct {
		seq  int64
		text string
		want error
	}{
		"empty": {first, " \n", domain.ErrItemInvalid}, "long": {first, strings.Repeat("abc ", 1001), domain.ErrItemInvalid},
		"secret": {first, "use " + "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789", itemsvc.ErrSecret}, "no question": {0, "yes", domain.ErrItemStale}, "another line": {first - 1, "yes", domain.ErrItemStale},
	} {
		if _, err := svc.Answer(ctx, "DEMO-1", c.seq, c.text); !errors.Is(err, c.want) || itemLast(t, svc, "DEMO-1").Seq != first {
			t.Errorf("%s: %v, want %v and nothing written", name, err, c.want)
		}
	}
	it, err := svc.Answer(ctx, "DEMO-1", first, "Use DEMO.\nNothing else.\n")
	last := itemLast(t, svc, "DEMO-1")
	if err != nil || it.State != domain.ItemReady || last.Op != domain.OpUnblock || last.By != domain.PrincipalOperator || last.Channel != "web" || last.Data.Answer != "Use DEMO.\nNothing else." {
		t.Fatalf("the answer: %s %v %+v", it.State, err, last)
	}
	if _, err := svc.Answer(ctx, "DEMO-1", first, "again"); !errors.Is(err, domain.ErrItemConflict) || errors.Is(err, domain.ErrItemStale) {
		t.Errorf("no open question: %v", err)
	}
	second := asked(t, svc, "DEMO-1", domain.BlockApproval, "May it be sent?")
	if _, err := svc.Answer(ctx, "DEMO-1", first, "for the old one"); !errors.Is(err, domain.ErrItemStale) {
		t.Errorf("the question before: %v", err)
	}
	if _, err := svc.Answer(ctx, "DEMO-1", second, "yes"); err != nil {
		t.Errorf("an approval: %v", err)
	}
	other := asked(t, svc, "DEMO-1", domain.BlockCapability, "no docker")
	if _, err := svc.Answer(ctx, "DEMO-1", other, "yes"); !errors.Is(err, domain.ErrItemConflict) {
		t.Errorf("a block that asks nothing: %v", err)
	}
	if _, err := svc.Answer(ctx, "DEMO-9", 1, "yes"); !errors.Is(err, domain.ErrItemNotFound) {
		t.Errorf("no such item: %v", err)
	}
	if err := svc.Verify(ctx); err != nil {
		t.Error(err)
	}

	itemMove(t, svc, domain.PrincipalOperator, "DEMO-1", domain.OpUnblock, domain.ItemData{}, domain.ItemReady)
	seq := asked(t, svc, "DEMO-1", domain.BlockNeedsInput, "A or B?")
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = svc.Answer(ctx, "DEMO-1", seq, fmt.Sprintf("answer %d", i)) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), domain.ErrItemConflict) {
		t.Errorf("two answers at once: %v", errs)
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM item_event WHERE op = 'unblock' AND seq > $1`, seq).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d answers kept: %v", n, err)
	}
}

// What the owner said is a handful of lines among all the journal's.
func TestItemToldPlan(t *testing.T) {
	_, _, su := itemDB(t)
	ctx := context.Background()
	if _, err := su.Exec(ctx, `
		INSERT INTO item (goal, accept, class, checks, approved_at, id, project, kind, title, state, origin_trust, priority, created_at, updated_at, last_seq)
		SELECT 'g', 'a', 'small', '{check}', now(), 'DEMO-' || g, 'demo-app', 'task', 't', 'backlog', 'agent', 1, now(), now(), 0 FROM generate_series(1, 1000) g;
		INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		SELECT 'DEMO-' || (1 + g % 1000), CASE WHEN g % 100 = 0 THEN 'unblock' ELSE 'set' END, 'operator', 'web', 'backlog', '{}', now() - g * interval '1 minute' FROM generate_series(1, 20000) g;
		ANALYZE item; ANALYZE item_event`); err != nil {
		t.Fatal(err)
	}
	rows, err := su.Query(ctx, "EXPLAIN "+toldSQL, "demo-app", time.Now().Add(-24*time.Hour), 0, toldMax)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if used, cond := indexScans(lines); err != nil || used["item_event_told_idx"] != 1 || cond["item_event_told_idx"] != 1 {
		t.Errorf("%v\n%s", err, strings.Join(lines, "\n"))
	}
}

func TestItemNext(t *testing.T) {
	ctx := context.Background()
	svc, _, su := itemDB(t)
	now := itemT0.Add(24 * time.Hour)
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	it, err := svc.Get(ctx, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	svc.Now, svc.Seen = func() time.Time { return now }, &itemsvc.Presence{}
	want := func(step, who, text string) {
		t.Helper()
		if n, err := svc.Next(ctx, it); err != nil || n.Who != who || !strings.Contains(n.Text, text) {
			t.Errorf("%s: %+v %v, want %s", step, n, err, who)
		}
	}
	want("nothing seen", "nobody", "ultron lane service start demo-app")
	if _, err := su.Exec(ctx, `INSERT INTO host (id, name, kind) VALUES ('h', 'mac-1', 'mac') ON CONFLICT DO NOTHING;
		INSERT INTO project (slug) VALUES ('Demo-App'), ('other') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	run := func(id, project, kind string, seen time.Time, ended *time.Time) {
		t.Helper()
		if _, err := su.Exec(ctx, `INSERT INTO session (id, project_slug, host_id, started_at, last_seen) VALUES ($1, $2, 'h', $3, $3)`, id, project, seen); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event, started_at, last_seen, ended_at)
			VALUES ($1, $1, $2, 'h', $3, 'idle', $4, 'e', $4, $4, $5)`, id, project, kind, seen, ended); err != nil {
			t.Fatal(err)
		}
	}
	run("s-old", "Demo-App", "main", now.Add(-10*time.Minute), nil)
	run("s-other", "other", "main", now, nil)
	run("s-sub", "Demo-App", "subagent", now, nil)
	run("s-ended", "Demo-App", "main", now, &now)
	want("an old one, another project's, a subagent, an ended one", "nobody", "")
	run("s-1", "Demo-App", "main", now.Add(-9*time.Minute), nil)
	want("a session that nothing wakes", "session", "next brief")

	ok := now.Add(time.Hour)
	it.LaneUntil = &ok
	svc.Here(domain.NextLane, "other")
	want("another project's loop", "session", "")
	svc.Here(domain.NextLane, "demo-app")
	want("the loop", "lane", "free turn, unless a usage limit")
	it.State = domain.ItemBacklog
	want("the loop, something open", "lane", "once it is ready")
	it.State = domain.ItemReady
	it.LaneUntil = nil
	want("the loop, no ok, a session", "session", "")
	now = now.Add(9 * time.Minute)
	want("the loop, no ok, nobody else", "nobody", "ultron lane approve DEMO-1")
	it.LaneUntil = &ok
	want("the loop nine minutes ago", "lane", "")
	now = now.Add(time.Minute)
	want("the loop ten minutes ago", "nobody", "")
	svc.Here(domain.NextSession, "demo-app")
	want("a session that waits", "session", "takes it up now")
	it.State = domain.ItemDone
	want("done", "nobody", "done")
}

func TestItemTold(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := itemDB(t)
	told := func(after int64) (out string, head int64) {
		t.Helper()
		ts, head, err := svc.Told(ctx, "demo-app", after)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range ts {
			out += fmt.Sprintf("%s %s %q %v; ", x.ItemID, x.Kind, x.Text, x.Taken)
		}
		return out, head
	}
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady) // an add that is no idea
	itemAdd(t, svc, "DEMO-2", itemSpec(), domain.ItemReady)
	other := itemSpec()
	other.Project = "other"
	itemAdd(t, svc, "DEMO-3", other, domain.ItemReady)
	ask := func(id, text string) {
		t.Helper()
		if _, err := svc.Answer(ctx, id, asked(t, svc, id, domain.BlockNeedsInput, "Which?"), text); err != nil {
			t.Fatal(err)
		}
	}
	ask("DEMO-1", "one")
	ask("DEMO-3", "of another project")
	got, head := told(0)
	if got != `DEMO-1 answer "one" false; ` || head != itemLast(t, svc, "DEMO-3").Seq {
		t.Fatalf("one answer: %s, head %d", got, head)
	}
	if got, _ := told(head); got != "" {
		t.Errorf("after the head: %s", got)
	}
	ask("DEMO-2", "two")
	if got, _ := told(head); got != `DEMO-2 answer "two" false; ` {
		t.Errorf("new since the head: %s", got)
	}
	itemClaim(t, svc, "DEMO-1")
	idea, err := svc.Suggest(ctx, "web", "demo-app", "dark mode\n\nfor the night")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := told(0); got != `DEMO-1 answer "one" true; DEMO-2 answer "two" false; `+idea.ID+` idea "dark mode\n\nfor the night" false; ` {
		t.Errorf("one taken, one idea: %s", got)
	}
	itemClaim(t, svc, idea.ID)
	if got, _ := told(0); !strings.Contains(got, idea.ID+` idea "dark mode\n\nfor the night" true; `) {
		t.Errorf("the idea is taken: %s", got)
	}
	svc.Now = func() time.Time { return itemT0.Add(25 * time.Hour) }
	if got, _ := told(0); got != "" {
		t.Errorf("a day later: %s", got)
	}
}
