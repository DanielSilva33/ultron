package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestSearchLogReads(t *testing.T) {
	app, ro := limitsDB(t)
	ctx := context.Background()
	rd := Reader{Pool: ro}
	a, b := who("demo-app", "agent", "s1"), who("demo-billing", "agent", "s2")
	logged(t, app, a, -time.Hour, "too old", "x")
	logged(t, app, a, 0, "key rotation", "x", "y")
	opened(t, app, a, time.Minute, "y")
	opened(t, app, a, 2*time.Minute, "elsewhere") // not listed: opened, without a rank
	logged(t, app, a, time.Hour, "Where, is IT?", "x")
	logged(t, app, a, 2*time.Hour, "where is it", "x", "y", "z")
	logged(t, app, a, 3*time.Hour, "where is it!", "x", "y", "z")
	opened(t, app, a, 3*time.Hour+time.Minute, "z")
	logged(t, app, b, 3*time.Hour, "where is it", "x")
	logged(t, app, a, 4*time.Hour, "just now")
	q := domain.SearchLogQuery{Project: "demo-app", Since: slT0, Settled: slT0.Add(4*time.Hour - time.Second), Limit: 50}

	list, err := rd.Searches(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range list {
		got = append(got, fmt.Sprintf("%s %s %d/%d", s.Query, s.State, len(s.Opened), len(s.Results)))
	}
	want := "just now waiting 0/0|where is it! opened 1/3|where is it missed 0/3|Where, is IT? missed 0/1|key rotation opened 2/2"
	if strings.Join(got, "|") != want {
		t.Errorf("searches %q\n    want %q", strings.Join(got, "|"), want)
	}
	if o := list[len(list)-1].Opened; o[0].Rank != 2 || o[1].Rank != 0 {
		t.Errorf("ranks %+v, want 2 then 0", o)
	}

	groups := func(q domain.SearchLogQuery) string {
		t.Helper()
		gs, err := rd.SearchGroups(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range gs {
			out = append(out, fmt.Sprintf("%s:%s %d/%d %v", g.Project, g.Query, g.Missed, g.Searches, g.Opened))
		}
		return strings.Join(out, "|")
	}
	if got, want := groups(q), "demo-app:where is it! 2/3 [z]|demo-app:just now 0/1 []|demo-app:key rotation 0/1 [elsewhere y]"; got != want {
		t.Errorf("groups %q\n  want %q", got, want)
	}
	missed := q
	missed.Project, missed.MissedOnly = "", true
	if got, want := groups(missed), "demo-app:where is it! 2/3 [z]|demo-billing:where is it 1/1 []"; got != want {
		t.Errorf("missed groups %q\n         want %q", got, want)
	}

	s, err := rd.SearchSummary(ctx, q)
	if err != nil || s.Searches != 5 || s.Opened != 2 || s.Missed != 2 || s.MedianRank == nil || *s.MedianRank != 2.5 {
		t.Errorf("summary %+v (%v), want 5 searches, 2 opened, 2 missed, median rank 2.5", s, err)
	}
	q.Project = "nobody"
	if s, err := rd.SearchSummary(ctx, q); err != nil || s.Searches != 0 || s.MedianRank != nil {
		t.Errorf("empty summary %+v (%v)", s, err)
	}
	for name, sql := range map[string]string{"searches": searchesSQL, "summary": searchSummarySQL, "groups": groupsSQL} {
		args := []any{"demo-app", slT0, slT0}
		switch name {
		case "searches":
			args = append(args, 50)
		case "groups":
			args = append(args, true, 50)
		}
		wantPlan(t, app, name, inProject(sql, "demo-app"), args, "search_log_project_idx", "get_log_search_idx")
		args[0] = ""
		wantPlan(t, app, name+", all projects", inProject(sql, ""), args, "search_log_at_idx", "get_log_search_idx")
	}
}
