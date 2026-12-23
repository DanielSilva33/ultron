package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestNowItemsReadsTheBoardOfOneProject(t *testing.T) {
	su, _, ro := docsDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(id, project, state, kind string, priority, hours int) {
		t.Helper()
		_, err := su.Exec(ctx, `INSERT INTO item (id, project, kind, title, state, origin_trust, goal, accept, class, checks, approved_at,
			landed_sha, block_kind, block_reason, block_from, priority, created_at, updated_at, last_seq)
			VALUES ($1, $2, 'task', 'title of ' || $1, $3, 'operator', 'g', 'a', 'small', '{check}', $6, CASE WHEN $3 = 'done' THEN repeat('a', 40) END,
			nullif($4, ''), CASE WHEN $4 <> '' THEN 'why ' || $1 END, CASE WHEN $4 <> '' THEN 'running' END, $5, $6, $6, 0)`,
			id, project, state, kind, priority, t0.Add(time.Duration(hours)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
	}
	add("DEMO-1", "demo-app", "review", "", 0, 1)
	for i := 2; i <= 6; i++ {
		add(fmt.Sprintf("DEMO-%d", i), "demo-app", "running", "", 2, 10-i) // the newest number is the oldest
	}
	add("DEMO-10", "demo-app", "blocked", "needs_input", 2, 1)
	add("DEMO-11", "demo-app", "blocked", "dependency", 0, 1)
	add("DEMO-12", "demo-app", "blocked", "transient", 0, 1)
	add("DEMO-13", "demo-app", "blocked", "approval", 1, 1)
	add("DEMO-20", "demo-app", "ready", "", 2, 1)
	add("DEMO-21", "demo-app", "ready", "", 1, 2)
	for i := 30; i < 35; i++ {
		add(fmt.Sprintf("DEMO-%d", i), "demo-app", "done", "", 2, i)
	}
	add("DEMO-40", "demo-app", "dropped", "", 0, 99)
	add("BILL-1", "demo-billing", "running", "", 0, 1)
	add("BILL-3", "demo-billing", "watching", "", 0, 1)
	add("BILL-2", "demo-billing", "done", "", 0, 100)

	read := func(project string) string {
		t.Helper()
		items, err := Reader{Pool: ro}.NowItems(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			s := fmt.Sprintf("%s %s/%d", it.Group, it.ID, it.Total)
			if it.Reason != "" {
				s += " " + it.BlockKind + " " + it.Reason
			}
			if it.Title != "title of "+it.ID || it.Updated.IsZero() {
				t.Errorf("row %+v", it)
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
	}
	want := `done DEMO-34/5
done DEMO-33/5
done DEMO-32/5
next DEMO-21/2
runs DEMO-6/6
runs DEMO-5/6
runs DEMO-4/6
waits DEMO-13/2 approval why DEMO-13
waits DEMO-10/2 needs_input why DEMO-10`
	if got := read("demo-app"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := read("demo-billing"); got != "done BILL-2/1\nruns BILL-1/2\nruns BILL-3/2" {
		t.Errorf("the other project:\n%s", got)
	}
	if got := read("nobody"); got != "" {
		t.Errorf("a project with no item: %s", got)
	}
}

// The id shown opens what is shown: the first section with a text of its own,
// whatever titles stand above it.
func TestDocHeadReadsTheFirstLines(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	const scope = "project:demo-app"
	upsert(t, p, "mem/titled.md", scope, "# Demo App\n\n## Notes\n\n## CURRENT STATE\n\nThe demo is up.\n\n## Next\n\nThe worker.\n")
	upsert(t, p, "mem/bare.md", scope, "---\nstate: current\n---\nSTATUS: up\n\n# Next\n\nThe worker.\n")
	upsert(t, p, "mem/title.md", scope, "# STATUS: up\n")
	upsert(t, p, "mem/old.md", scope, "---\nstatus: superseded\n---\n# STATUS\n\nold\n")
	for _, c := range []struct {
		path string
		want domain.DocHead
	}{
		{"mem/titled.md", domain.DocHead{Scope: scope, Slug: "current-state", Heading: true, Status: "active", Text: "## CURRENT STATE\n\nThe demo is up."}},
		{"mem/bare.md", domain.DocHead{Scope: scope, Status: "active", Text: "STATUS: up"}},
		{"mem/title.md", domain.DocHead{Scope: scope, Slug: "status-up", Heading: true, Status: "active", Text: "# STATUS: up"}},
		{"mem/old.md", domain.DocHead{Scope: scope, Slug: "status", Heading: true, Status: "superseded", Text: "# STATUS\n\nold"}},
	} {
		got, ok, err := r.DocHead(ctx, c.path)
		if err != nil || !ok || got != c.want {
			t.Errorf("%s: %+v %v %v\nwant %+v", c.path, got, ok, err, c.want)
		}
		var slug *string
		if got.Heading {
			slug = &got.Slug
		}
		if sec, ok, err := r.DocSection(ctx, c.path, slug, 8000); err != nil || !ok || !strings.Contains(sec.Body, got.Text) {
			t.Errorf("%s: the id shown opens %q (%v, %v), not %q", c.path, sec.Body, ok, err, got.Text)
		}
	}
	if _, ok, err := r.DocHead(ctx, "mem/none.md"); ok || err != nil {
		t.Errorf("no doc: %v %v", ok, err)
	}
	// Nothing below a title the index took out of results is shown.
	if _, err := app.Exec(ctx, `UPDATE chunk SET status = 'quarantined' WHERE slug = 'demo-app'`); err != nil {
		t.Fatal(err)
	}
	if got, _, err := r.DocHead(ctx, "mem/titled.md"); err != nil || got.Status != domain.DocQuarantined {
		t.Errorf("below a quarantined title: %+v %v", got, err)
	}
}
