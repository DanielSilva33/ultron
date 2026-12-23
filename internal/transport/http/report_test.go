package httpapi

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/report"
)

type weekStore struct{ got string }

func (s *weekStore) WeekReport(_ context.Context, project string, since time.Time, _ domain.DocRoots) (api.WeekReport, error) {
	s.got = project + " " + since.Format(time.DateOnly)
	return api.WeekReport{}, nil
}

func (s *weekStore) Harvest(context.Context, string, time.Time, time.Time) (api.Harvest, error) {
	return api.Harvest{}, nil
}

func (s *weekStore) HarvestLint(context.Context, string, time.Time) (int, bool, []string, error) {
	return 0, false, nil, nil
}
func (s *weekStore) MemoryTexts(context.Context, string) ([]domain.RescanText, error) {
	return []domain.RescanText{{ID: "mem_1", Text: "plain words"}, {ID: "mem_2", Text: "key " + "AKIA" + "QWERTYUIOPASDFGH"}}, nil
}

func (s *weekStore) ProbePicks(_ context.Context, project string, from, to time.Time, _ domain.DocRoots, n int) ([]domain.ProbePick, error) {
	s.got = project + " " + from.Format(time.DateTime) + " " + to.Sub(from).String()
	return []domain.ProbePick{{ID: "a.md#x", Title: "Key: rotation", Scope: "project:demo-app"}}, nil
}

// The probe searches and leaves no line in the search log, even when the
// caller asks for one.
func TestProbeStaysOutOfTheSearchLog(t *testing.T) {
	st, log := &weekStore{}, &memLogger{}
	s := cannedSearcher{}
	tok, _ := auth.Generate(domain.ClassAgent)
	a, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassAgent: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC) }
	h := NewRouter(Deps{Log: slog.New(slog.DiscardHandler), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host}, Search: s, SearchLog: log,
		Report: report.Service{Store: st, Search: s, Roots: func() domain.DocRoots { return nil }, Now: now}})
	w := do(h, req{method: "GET", path: api.ProbePath + "?project=demo-app", token: tok, headers: map[string]string{api.SearchLogHeader: api.SearchLogCLI}})
	if w.Code != 200 || st.got != "demo-app 2026-12-21 00:00:00 24h0m0s" || len(log.searches) != 0 {
		t.Errorf("%d %s, picks %q, logged %d", w.Code, w.Body, st.got, len(log.searches))
	}
}

// Over every project a class that cannot curate gets the counts and the
// ranks, never what the pieces are; the week stays closed to it.
func TestProbeOfEveryProjectIsCountsForAnAgent(t *testing.T) {
	toks, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		toks[c], _ = auth.Generate(c)
		hashes[c] = auth.Hash(toks[c])
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	p := &pieces{}
	h := NewRouter(Deps{Log: slog.New(slog.DiscardHandler), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host}, Report: p})
	const counts = `"day":"2026-12-21","found":1,"pieces":[{"id":"","title":"","rank":2},{"id":"","title":"","rank":0}],"degraded":"no-vector"}`
	const full = `"day":"2026-12-21","found":1,"pieces":[{"id":"a.md#x","title":"Key: rotation","rank":2},{"id":"b.md#y","title":"Other","rank":0}],"degraded":"no-vector"}`
	for _, c := range []struct {
		class       domain.Class
		path, query string
		code        int
		want        string
	}{
		{domain.ClassAgent, api.ProbePath, "?day=2026-12-21", 200, "{" + counts},
		{domain.ClassAgent, api.ProbePath, "?project=demo-app", 200, `{"project":"demo-app",` + full},
		{domain.ClassOperator, api.ProbePath, "", 200, "{" + full},
		{domain.ClassEdge, api.ProbePath, "", 403, ""},
		{domain.ClassAgent, api.WeekReportPath, "", 403, ""},
	} {
		p.asked = 0
		w := do(h, req{method: "GET", path: c.path + c.query, token: toks[c.class]})
		if w.Code != c.code || c.code == 200 && strings.TrimSpace(w.Body.String()) != c.want || (p.asked == 1) != (c.code == 200) {
			t.Errorf("%s %s%s: %d, asked %d times\n%s\nwant %d\n%s", c.class, c.path, c.query, w.Code, p.asked, w.Body, c.code, c.want)
		}
	}
}

// pieces is a Reporter whose probe found one piece of two.
type pieces struct{ asked int }

func (p *pieces) Week(context.Context, string, time.Time) (api.WeekReport, error) {
	p.asked++
	return api.WeekReport{}, nil
}

func (p *pieces) Probe(_ context.Context, project string, _ time.Time) (api.Probe, error) {
	p.asked++
	return api.Probe{Project: project, Day: "2026-12-21", Found: 1, Degraded: "no-vector",
		Pieces: []api.ProbePiece{{ID: "a.md#x", Title: "Key: rotation", Rank: 2}, {ID: "b.md#y", Title: "Other"}}}, nil
}

func TestReportRoutesNeedTheirClass(t *testing.T) {
	toks, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		toks[c], _ = auth.Generate(c)
		hashes[c] = auth.Hash(toks[c])
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	st := &weekStore{}
	now := func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	h := NewRouter(Deps{Log: slog.New(slog.DiscardHandler), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
		Report: report.Service{Store: st, Roots: func() domain.DocRoots { return domain.DocRoots{} }, Now: now}})
	for _, c := range []struct {
		class domain.Class
		query string
		code  int
		want  string
	}{
		{domain.ClassAgent, "?project=demo-app", 200, "demo-app 2026-12-15"},
		{domain.ClassAgent, "?project=demo-app&since=2026-12-01T00:00:00Z", 200, "demo-app 2026-12-01"},
		{domain.ClassOperator, "", 200, " 2026-12-15"},
		{domain.ClassAgent, "", 403, ""},
		{domain.ClassEdge, "?project=demo-app", 403, ""},
		{domain.ClassAgent, "?project=demo-app&since=monday", 400, ""},
		{domain.ClassAgent, "?project=demo%20app", 400, ""},
	} {
		st.got = ""
		if w := do(h, req{method: "GET", path: api.WeekReportPath + c.query, token: toks[c.class]}); w.Code != c.code || st.got != c.want {
			t.Errorf("%s %q: %d %q, want %d %q", c.class, c.query, w.Code, st.got, c.code, c.want)
		} else if c.code == 200 && (!strings.Contains(w.Body.String(), `"rescanned":2,"secrets":1,"secret_ids":["mem_2"]`) || strings.Contains(w.Body.String(), "AKIA") || !strings.Contains(w.Body.String(), `"no_roots":true`)) {
			t.Errorf("the rescan did not name its row, or the empty allowlist is silent: %s", w.Body)
		}
	}
}
