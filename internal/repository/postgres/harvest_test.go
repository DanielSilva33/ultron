package postgres

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// The projector's own rule for an undo line: only an active harvested row
// retires. A harvest line leaves every other row as it is.
func TestAnUndoLineRetiresAHarvestedRowOnly(t *testing.T) {
	ctx := context.Background()
	_, app, _ := docsDB(t)
	seedMemories(t, app, func(m *domain.Memory) { m.Origin = "agent" }, func(m *domain.Memory) { m.Origin = domain.OriginHarvester })
	store := Memory{Pool: app}
	undo := func(id string) error {
		seq, sum, err := store.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		o := memOp(seq+1, journal.OpUndo, id, "", sum, nil)
		o.At, o.Sum = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), fmt.Sprintf("%064x", seq+1)
		return store.Apply(ctx, []domain.MemoryOp{o}, nil, false)
	}
	if err := undo(memID(1)); !errors.Is(err, domain.ErrMemoryLine) {
		t.Errorf("an undo line retired a row nobody harvested: %v", err)
	}
	if err := undo(memID(2)); err != nil {
		t.Fatal(err)
	}
	if m, _, err := store.Get(ctx, memID(2)); err != nil || m.Status != domain.MemoryRetired {
		t.Errorf("the harvested row = %+v, %v", m, err)
	}
	if err := undo(memID(2)); !errors.Is(err, domain.ErrMemoryLine) {
		t.Errorf("a second undo: %v", err)
	}
}

// A pass is listed from its record, and from its rows when it left none.
func TestHarvestBatchesListsWhatTheRowsName(t *testing.T) {
	ctx := context.Background()
	_, app, _ := docsDB(t)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := func(batch, scope string, at time.Time, edit func(*domain.Memory)) func(*domain.Memory) {
		return func(m *domain.Memory) {
			m.Origin, m.Scope, m.SourceRunID, m.RecordedAt, m.ValidFrom, m.Tags = "harvester", scope, "s-1", at, at, []string{"batch-" + batch}
			edit(m)
		}
	}
	as := func(*domain.Memory) {}
	const saved, broken, global = "aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc"
	seedMemories(t, app,
		row(saved, "project:demo-app", day, as),
		row(broken, "global", day.Add(2*time.Hour), as),
		row(broken, "project:demo-app", day.Add(time.Hour), as),
		row(global, "global", day.Add(3*time.Hour), as),
		row("dddddddddddd", "project:demo-app", day, func(m *domain.Memory) { m.Origin = "agent" }),
		row("not-a-batch", "project:demo-app", day, as))
	store := Memory{Pool: app}
	for _, b := range []api.HarvestBatch{
		{ID: saved, Project: "demo-app", Session: "s-1", At: day.Add(4 * time.Hour), Turns: 2, Stored: 3, Dropped: map[string]int{"authority": 2}},
		{ID: "eeeeeeeeeeee", Project: "demo-app", Session: "s-1", At: day, Turns: 1, Dropped: map[string]int{}},
	} {
		if err := store.SaveHarvest(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.HarvestBatches(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, b := range got {
		lines = append(lines, fmt.Sprintf("%.1s %s %s %s turns=%d stored=%d active=%d %v", b.ID, b.Project, b.Session, b.At.UTC().Format("15"), b.Turns, b.Stored, b.Active, b.Dropped))
	}
	want := []string{
		"a demo-app s-1 04 turns=2 stored=3 active=1 map[authority:2]",
		"c global s-1 03 turns=0 stored=1 active=1 map[]",
		"b demo-app s-1 01 turns=0 stored=2 active=2 map[]",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("batches =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if got, err = store.HarvestBatches(ctx, 1); err != nil || len(got) != 1 || got[0].ID != saved {
		t.Errorf("the newest one = %+v, %v", got, err)
	}
}

func TestHarvestSinceAddsUpThePasses(t *testing.T) {
	ctx := context.Background()
	_, app, _ := docsDB(t)
	store := Memory{Pool: app}
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if got, err := store.HarvestSince(ctx, day); err != nil || !reflect.DeepEqual(got, api.HarvestPasses{Dropped: map[string]int{}}) {
		t.Errorf("no pass = %+v, %v", got, err)
	}
	for i, b := range []api.HarvestBatch{
		{At: day.Add(-time.Second), Stored: 5, Dropped: map[string]int{"secret": 9}}, // before
		{At: day, Dropped: map[string]int{"secret": 3, "no_quote": 1}},
		{At: day.Add(time.Hour), Stored: 2, Dropped: map[string]int{"secret": 2}},
		{At: day.Add(2 * time.Hour), Dropped: map[string]int{}},
	} {
		b.ID, b.Project, b.Session, b.Turns = fmt.Sprintf("%012x", i), "demo-app", "s-1", 1
		if err := store.SaveHarvest(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	want := api.HarvestPasses{Passes: 3, Stored: 2, Dropped: map[string]int{"secret": 5, "no_quote": 1}}
	if got, err := store.HarvestSince(ctx, day); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("since the day = %+v, %v, want %+v", got, err, want)
	}
}

func TestHarvestQueries(t *testing.T) {
	ctx := context.Background()
	su, app, ro := docsDB(t)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	set := func(origin, scope string, at time.Time) func(*domain.Memory) {
		return func(m *domain.Memory) {
			m.Origin, m.Scope, m.RecordedAt, m.ValidFrom, m.Tags = origin, scope, at, at, []string{"batch-0123456789ab"}
		}
	}
	seedMemories(t, app,
		set("harvester", "project:demo-app", day),
		set("harvester", "project:demo-app", day.Add(-time.Second)),
		set("harvester", "project:demo-billing", day),
		set("harvester", "global", day),
		set("operator", "project:demo-app", day))
	store := Memory{Pool: app}
	if n, err := store.HarvestUsed(ctx, "demo-app", day); err != nil || n != 1 {
		t.Errorf("used = %d, %v", n, err)
	}
	if rows, err := store.HarvestRows(ctx, "0123456789ab"); err != nil || len(rows) != 4 {
		t.Errorf("batch rows = %d, %v, want the 4 harvested ones", len(rows), err)
	}
	if ok, err := store.HarvestSeen(ctx, "0123456789ab"); err != nil || !ok {
		t.Errorf("a batch that broke off after a row = %v, %v", ok, err)
	}
	b := api.HarvestBatch{ID: "aaaaaaaaaaaa", Project: "demo-app", Session: "s-1", At: day, Turns: 1, Dropped: map[string]int{"authority": 2}}
	if ok, err := store.HarvestSeen(ctx, b.ID); err != nil || ok {
		t.Errorf("a new batch = %v, %v", ok, err)
	}
	if err := store.SaveHarvest(ctx, b); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.HarvestSeen(ctx, b.ID); err != nil || !ok {
		t.Errorf("a batch of no row = %v, %v", ok, err)
	}
	for project, want := range map[string]int{"demo-app": 2, "": 2, "demo-billing": 0} {
		if n, ever, _, err := (Reader{Pool: ro}).HarvestLint(ctx, project, day); err != nil || n != want || ever != (want > 0) {
			t.Errorf("%q refused %d, %v, %v", project, n, ever, err)
		}
	}
	for _, sql := range []string{`UPDATE harvest_batch SET stored = 1`, `DELETE FROM harvest_batch`} {
		if _, err := app.Exec(ctx, sql); sqlState(err) != "42501" {
			t.Errorf("%s = %v, want no privilege", sql, err)
		}
	}
	docs := Docs{Pool: app}
	upsert(t, docs, "demo/a.md", "project:demo-app", "# A\n\nThe nightly backup keeps\nseven daily snapshots.\n")
	const said = "the nightly backup keeps seven daily snapshots."
	for scope, want := range map[string]bool{"project:demo-app": true, "project:demo-billing": false} {
		if ok, err := store.InDocs(ctx, []string{scope}, said); err != nil || ok != want {
			t.Errorf("in the docs of %s = %v, %v", scope, ok, err)
		}
	}
	if ok, err := store.InDocs(ctx, []string{"project:demo-app"}, "seven snapshots backup the nightly keeps daily"); err != nil || ok {
		t.Errorf("the same words in another order = %v, %v", ok, err)
	}
	if _, err := su.Exec(ctx, `UPDATE chunk SET status = 'quarantined'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.InDocs(ctx, []string{"project:demo-app"}, said); err != nil || ok {
		t.Errorf("a quarantined piece = %v, %v", ok, err)
	}
}
