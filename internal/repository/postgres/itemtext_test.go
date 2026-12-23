package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestSearchItemsReadsWhatTheItemsSay(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	at := time.Date(2026, 1, 19, 8, 0, 0, 0, time.UTC)
	add := func(id, project, state, title, goal, background, accept string) {
		t.Helper()
		if _, err := app.Exec(ctx, `INSERT INTO item (id, project, kind, title, state, origin_trust, goal, context, accept, class, checks, approved_at,
			landed_sha, created_at, updated_at, last_seq) VALUES ($1, $2, 'task', $3, $4, 'agent', $5, $6, $7, 'small', '{check}', $8,
			CASE WHEN $4 = 'done' THEN repeat('a', 40) END, $8, $8, 0)`, id, project, title, state, goal, background, accept, at); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(id, text string) {
		t.Helper()
		if _, err := app.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, from_state, to_state, data, at)
			VALUES ($1, 'unblock', 'operator', 'cli', 'blocked', 'running', jsonb_strip_nulls(jsonb_build_object('answer', nullif($2, ''))), $3)`, id, text, at); err != nil {
			t.Fatal(err)
		}
	}
	add("DEMO-1", "demo-app", "done", "Walrus export", "Move the export to a worker", "The request timed out", "The export answers in a second")
	add("DEMO-2", "demo-app", "ready", "Mail", "Send the invoice", "The giraffe provider refused attachments", "A mail arrives")
	add("DEMO-3", "demo-app", "dropped", "Walrus colours", "g", "", "a")
	add("DEMO-4", "demo-app", "running", "Sign in", "Ask for a password", "", "It asks")
	add("BILL-1", "demo-billing", "ready", "Walrus invoices", "g", "", "a")
	block := func(id, kind, reason string) {
		t.Helper()
		if _, err := app.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, from_state, to_state, data, at)
			VALUES ($1, 'block', 'agent', 'cli', 'running', 'blocked', jsonb_build_object('block_kind', $2::text, 'reason', $3::text), $4)`, id, kind, reason, at); err != nil {
			t.Fatal(err)
		}
	}
	block("DEMO-4", "needs_input", "Which vault?")
	answer("DEMO-4", "use the zebra vault")
	block("DEMO-4", "capability", "no key")
	block("BILL-1", "needs_input", "Which vault for the bills?")
	block("DEMO-4", "needs_input", "Is zebra final?")
	block("DEMO-4", "needs_input", "Or is it another?")
	answer("DEMO-4", "no, the ocelot vault")
	block("DEMO-4", "needs_input", "And the key?")
	answer("DEMO-4", "")
	answer("BILL-1", "the ocelot vault")
	// Only the operator's own line is his answer, whoever else wrote one.
	for _, by := range []string{"agent", "brain"} {
		if _, err := app.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, from_state, to_state, data, at)
			VALUES ('DEMO-4', 'unblock', $1, 'cli', 'blocked', 'running', '{"answer": "yes, the pangolin vault"}', $2)`, by, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	r := Reader{Pool: ro}
	for _, c := range []struct {
		name string
		q    domain.ItemQuery
		want string
	}{
		{"title, stemmed", domain.ItemQuery{Text: "walruses"}, "DEMO-1"},
		{"goal", domain.ItemQuery{Text: "moving"}, "DEMO-1"},
		{"context", domain.ItemQuery{Text: "giraffe"}, "DEMO-2"},
		{"accept", domain.ItemQuery{Text: "second"}, "DEMO-1"},
		{"the last answer", domain.ItemQuery{Text: "ocelot"}, "DEMO-4"},
		{"an answer that is not the operator's", domain.ItemQuery{Text: "pangolin"}, ""},
		{"an answer replaced", domain.ItemQuery{Text: "zebra"}, ""},
		{"a dropped one asked for", domain.ItemQuery{Text: "walrus", Dropped: true}, "DEMO-3 DEMO-1"},
		{"more words held first", domain.ItemQuery{Text: "walrus giraffe attachments"}, "DEMO-2"},
		{"half the words", domain.ItemQuery{Text: "walrus giraffe"}, "DEMO-1 DEMO-2"},
		{"under half", domain.ItemQuery{Text: "walrus penguin heron"}, ""},
		{"a word of the text and one of the answer", domain.ItemQuery{Text: "password ocelot heron"}, "DEMO-4"},
		{"stop words of both languages", domain.ItemQuery{Text: "para the walrus com uma"}, "DEMO-1"},
		{"stop words alone", domain.ItemQuery{Text: "the para"}, ""},
		{"Portuguese stop words an English stem hides", domain.ItemQuery{Text: "este esse entre onde porque depois aquele estes walrus"}, "DEMO-1"},
		{"and those alone", domain.ItemQuery{Text: "este esse entre onde porque depois aquele estes"}, ""},
		{"a named id, before the words", domain.ItemQuery{Text: "walrus", IDs: []string{"DEMO-4"}}, "DEMO-4 DEMO-1"},
		{"a named id of another project", domain.ItemQuery{Text: "heron", IDs: []string{"BILL-1"}}, ""},
		{"a quote in the text", domain.ItemQuery{Text: `o'walrus \ 'x`}, "DEMO-1"},
		{"the limit", domain.ItemQuery{Text: "walrus giraffe", Limit: 1}, "DEMO-1"},
	} {
		c.q.Project = "demo-app"
		if c.q.Limit == 0 {
			c.q.Limit = 9
		}
		got, err := r.SearchItems(ctx, c.q)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var ids []string
		for _, h := range got {
			ids = append(ids, h.ID)
		}
		if s := strings.Join(ids, " "); s != c.want {
			t.Errorf("%s: got %q, want %q", c.name, s, c.want)
		}
	}

	it, ok, err := r.ItemText(ctx, "demo-app", "DEMO-4")
	want := domain.ItemText{ID: "DEMO-4", Project: "demo-app", Title: "Sign in", Goal: "Ask for a password", Accept: "It asks",
		Answer: "no, the ocelot vault", Question: "Is zebra final?\nOr is it another?", State: domain.ItemRunning, Trust: "agent", Updated: it.Updated, Answered: it.Answered}
	if err != nil || !ok || it != want || !it.Updated.Equal(at) || !it.Answered.Equal(at) {
		t.Errorf("read %+v, %v, %v", it, ok, err)
	}
	answer("DEMO-2", "go on")
	if it, _, err := r.ItemText(ctx, "demo-app", "DEMO-2"); err != nil || it.Answer != "go on" || it.Question != "" {
		t.Errorf("an answer nobody asked for: %+v, %v", it, err)
	}
	for _, c := range [][2]string{{"demo-app", "BILL-1"}, {"demo-app", "DEMO-99"}} {
		if it, ok, err := r.ItemText(ctx, c[0], c[1]); ok || err != nil {
			t.Errorf("%s reads %s: %+v, %v", c[0], c[1], it, err)
		}
	}

	// Many items and events, so the planner has something to avoid.
	if _, err := su.Exec(ctx, `INSERT INTO item (id, project, kind, title, state, origin_trust, created_at, updated_at, last_seq)
		SELECT 'FILL-' || n, 'demo-fill', 'task', 'filler ' || n, 'backlog', 'agent', $1, $1, 0 FROM generate_series(1, 3000) n`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO item_event (item_id, op, by, channel, to_state, data, at)
		SELECT 'FILL-' || n, 'unblock', 'operator', 'cli', 'ready', jsonb_build_object('answer', 'answer ' || n), $1 FROM generate_series(1, 3000) n`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `ANALYZE item, item_event`); err != nil {
		t.Fatal(err)
	}
	rows, err := su.Query(ctx, `EXPLAIN `+itemSearchSQL, "walrus", "demo-app", []string{}, false, 2, domain.StopWordsPT)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	_, cond := indexScans(plan)
	for _, ix := range []string{"item_tsv_idx", "item_event_answer_idx"} {
		if cond[ix] != 1 {
			t.Errorf("no index condition on %s:\n%s", ix, strings.Join(plan, "\n"))
		}
	}
}
