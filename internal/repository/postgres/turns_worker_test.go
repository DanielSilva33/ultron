package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestWorkerTurnsComeLastAndAreNobodysWord(t *testing.T) {
	su, app, ro := docsDB(t)
	ctx := context.Background()
	worker := func(r *domain.Turn) {
		r.Role, r.Origin, r.Item, r.Session = domain.TurnWorker, domain.OriginAgent, "DEMO-1", "w-1"
		r.Text, r.TS = "walrus walrus: which walrus provider?", r.TS.Add(time.Hour)
	}
	seedTurns(t, app, worker,
		func(r *domain.Turn) { r.Text = "a long sentence that names the walrus once among many other words" },
		func(r *domain.Turn) {
			r.Text, r.Role, r.Origin = "the walrus is an older and longer final answer of a session", domain.TurnFinal, domain.OriginAgent
		})
	r := Reader{Pool: ro}
	find := func(role string, limit int) string {
		t.Helper()
		hits, err := r.SearchTurns(ctx, domain.TurnQuery{Text: "walrus", Project: "demo-app", Role: role, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, strings.TrimSpace(h.Role+" "+h.Item))
		}
		return strings.Join(out, ", ")
	}
	if got := find("", 9); !strings.HasSuffix(got, ", worker DEMO-1") || strings.Count(got, ",") != 2 {
		t.Errorf("all roles: %s", got)
	}
	if got := find("", 2); strings.Contains(got, "worker") {
		t.Errorf("a worker took a person's place: %s", got)
	}
	if got := find(domain.TurnHuman, 9); got != "human" {
		t.Errorf("human: %s", got)
	}
	if got := find(domain.TurnWorker, 9); got != "worker DEMO-1" {
		t.Errorf("worker: %s", got)
	}
	// Its question is none of the owner's: not one he asked a search, and
	// not one the board shows him.
	groups, err := r.SearchGroups(ctx, domain.SearchLogQuery{Limit: 9})
	if err != nil || len(groups) != 0 {
		t.Errorf("the owner's questions: %+v, %v", groups, err)
	}
	if now, err := r.NowItems(ctx, "demo-app"); err != nil || len(now) != 0 {
		t.Errorf("what waits for the owner: %+v, %v", now, err)
	}
	for _, set := range []string{"item = NULL", "origin = 'typed'", "role = 'human'", "role = 'final'"} {
		if _, err := su.Exec(ctx, `UPDATE turn SET `+set+` WHERE role = 'worker'`); err == nil {
			t.Errorf("the table took a worker's turn with %s", set)
		}
	}
}
