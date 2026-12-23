package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/service/searchlog"
)

type cannedSearcher struct{ err error }

func (c cannedSearcher) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{Degraded: "no-vector", Results: []api.SearchResult{{ID: "a.md#x", Kind: "doc"}, {ID: "mem_1", Kind: "lesson"}}}, c.err
}

func (c cannedSearcher) Get(_ context.Context, r api.GetRequest) (api.GetResponse, error) {
	return api.GetResponse{SearchResult: api.SearchResult{ID: r.ID, Kind: "lesson"}}, c.err
}

type memLogger struct {
	full     bool
	searches []domain.SearchEntry
	gets     []domain.GetEntry
}

func (l *memLogger) Search(e domain.SearchEntry) bool {
	l.searches = append(l.searches, e)
	return !l.full
}
func (l *memLogger) Get(e domain.GetEntry) bool { l.gets = append(l.gets, e); return !l.full }

// loggedCall posts one search and one get with the headers given and
// returns their statuses.
func loggedCall(t *testing.T, class domain.Class, svc Searcher, l SearchLogger, headers map[string]string) (codes string, events string) {
	t.Helper()
	tok, _ := auth.Generate(class)
	a, err := auth.NewAuthenticator(map[domain.Class]string{class: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(&logs, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, Search: svc, SearchLog: l})
	for path, body := range map[string]string{api.SearchPath: `{"text":" Key rotation ","project":"demo-app"}`, api.SearchGetPath: `{"id":"mem_1","project":"demo-app"}`} {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(ClientHeader, "test")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		codes = fmt.Sprintf("%d ", w.Code) + codes
	}
	return codes, logs.String()
}

func TestSearchIsLoggedOnlyWhenTheCallerSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		class   domain.Class
		err     error
		headers map[string]string
		want    *domain.SearchCaller
	}{
		"cli, agent":        {domain.ClassAgent, nil, map[string]string{api.SearchLogHeader: "cli", api.SessionHeader: "s-1"}, &domain.SearchCaller{Project: "demo-app", Caller: "agent", Session: "s-1"}},
		"cli, operator":     {domain.ClassOperator, nil, map[string]string{api.SearchLogHeader: "cli"}, &domain.SearchCaller{Project: "demo-app", Caller: "operator"}},
		"hook":              {domain.ClassAgent, nil, map[string]string{api.SearchLogHeader: "hook"}, &domain.SearchCaller{Project: "demo-app", Caller: "hook"}},
		"ui":                {domain.ClassAgent, nil, map[string]string{api.SearchLogHeader: "ui"}, &domain.SearchCaller{Project: "demo-app", Caller: "ui"}},
		"odd session":       {domain.ClassAgent, nil, map[string]string{api.SearchLogHeader: "cli", api.SessionHeader: "s 1; x"}, &domain.SearchCaller{Project: "demo-app", Caller: "agent"}},
		"no header":         {domain.ClassAgent, nil, map[string]string{api.SessionHeader: "s-1"}, nil},
		"another word":      {domain.ClassAgent, nil, map[string]string{api.SearchLogHeader: "operator"}, nil},
		"an answer of none": {domain.ClassAgent, search.ErrNotFound, map[string]string{api.SearchLogHeader: "cli"}, nil},
	} {
		l := &memLogger{}
		loggedCall(t, c.class, cannedSearcher{c.err}, l, c.headers)
		if c.want == nil {
			if len(l.searches)+len(l.gets) != 0 {
				t.Errorf("%s: logged %+v %+v", name, l.searches, l.gets)
			}
			continue
		}
		if len(l.searches) != 1 || len(l.gets) != 1 {
			t.Fatalf("%s: logged %d searches and %d gets, want one of each", name, len(l.searches), len(l.gets))
		}
		s, g := l.searches[0], l.gets[0]
		if s.SearchCaller != *c.want || g.SearchCaller != *c.want {
			t.Errorf("%s: by %+v and %+v, want %+v", name, s.SearchCaller, g.SearchCaller, *c.want)
		}
		if s.Query != "Key rotation" || s.K != api.SearchDefaultK || s.Degraded != "no-vector" || s.At.IsZero() ||
			!reflect.DeepEqual(s.IDs, []string{"a.md#x", "mem_1"}) || !reflect.DeepEqual(s.Classes, []string{"doc", "memory"}) {
			t.Errorf("%s: search entry %+v", name, s)
		}
		if g.What != "mem_1" || g.Class != domain.ResultMemory {
			t.Errorf("%s: get entry %+v", name, g)
		}
	}
}

func TestDroppedLogEntryDoesNotFailTheSearch(t *testing.T) {
	codes, events := loggedCall(t, domain.ClassAgent, cannedSearcher{}, &memLogger{full: true}, map[string]string{api.SearchLogHeader: "cli"})
	if codes != "200 200 " || strings.Count(events, `"search_log":"dropped"`) != 2 {
		t.Errorf("statuses %q, events %s", codes, events)
	}
	if codes, _ := loggedCall(t, domain.ClassAgent, cannedSearcher{}, nil, map[string]string{api.SearchLogHeader: "cli"}); codes != "200 200 " {
		t.Errorf("log off: statuses %q", codes)
	}
}

type fakeLogReader struct{ got []string }

func (f *fakeLogReader) note(verb string, q searchlog.Query) {
	f.got = append(f.got, fmt.Sprintf("%s %s %d %v %v", verb, q.Project, q.Limit, q.MissedOnly, !q.Since.IsZero()))
}
func (f *fakeLogReader) Searches(_ context.Context, q searchlog.Query) (api.LoggedSearches, error) {
	f.note("list", q)
	return api.LoggedSearches{}, nil
}
func (f *fakeLogReader) Groups(_ context.Context, q searchlog.Query) (api.SearchGroups, error) {
	f.note("groups", q)
	return api.SearchGroups{}, nil
}
func (f *fakeLogReader) Summary(_ context.Context, q searchlog.Query) (api.SearchSummary, error) {
	f.note("summary", q)
	return api.SearchSummary{}, nil
}
func (f *fakeLogReader) PurgeProject(_ context.Context, p string) (api.SearchLogPurged, error) {
	f.got = append(f.got, "purge "+p)
	return api.SearchLogPurged{}, nil
}

// An agent reads the log of a project it names; only the operator reads
// every project or purges one.
func TestSearchLogRoutesNeedTheirClass(t *testing.T) {
	toks, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		toks[c], _ = auth.Generate(c)
		hashes[c] = auth.Hash(toks[c])
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeLogReader{}
	h := NewRouter(Deps{Log: slog.New(slog.DiscardHandler), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host}, Searches: f})
	for _, c := range []struct {
		class        domain.Class
		method, path string
		code         int
		want         string
	}{
		{domain.ClassAgent, "GET", api.SearchLogPath + "?project=demo-app&limit=3", 200, "list demo-app 3 false false"},
		{domain.ClassAgent, "GET", api.SearchLogGroupsPath + "?project=demo-app&missed=1&since=2026-12-01T00:00:00Z", 200, "groups demo-app 0 true true"},
		{domain.ClassAgent, "GET", api.SearchLogSummaryPath + "?project=demo-app", 200, "summary demo-app 0 false false"},
		{domain.ClassOperator, "GET", api.SearchLogSummaryPath, 200, "summary  0 false false"},
		{domain.ClassAgent, "GET", api.SearchLogPath, 403, ""},
		{domain.ClassAgent, "GET", api.SearchLogGroupsPath, 403, ""},
		{domain.ClassAgent, "GET", api.SearchLogSummaryPath, 403, ""},
		{domain.ClassEdge, "GET", api.SearchLogPath + "?project=demo-app", 403, ""},
		{domain.ClassAgent, "GET", api.SearchLogPath + "?project=demo-app&since=yesterday", 400, ""},
		{domain.ClassAgent, "POST", api.SearchLogPurgePath, 403, ""},
		{domain.ClassOperator, "POST", api.SearchLogPurgePath, 200, "purge demo-app"},
	} {
		f.got = nil
		r := req{method: c.method, path: c.path, token: toks[c.class]}
		if c.method == "POST" {
			r.ctype, r.body = "application/json", `{"project":"demo-app"}`
		}
		w := do(h, r)
		if w.Code != c.code || strings.Join(f.got, "|") != c.want {
			t.Errorf("%s %s %s: %d %q, want %d %q", c.class, c.method, c.path, w.Code, f.got, c.code, c.want)
		}
	}
}

type itemSearcher struct{ cannedSearcher }

func (itemSearcher) Get(_ context.Context, r api.GetRequest) (api.GetResponse, error) {
	return api.GetResponse{SearchResult: api.SearchResult{ID: r.ID, Kind: domain.KindItem}}, nil
}

func (itemSearcher) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{Items: []api.SearchResult{{ID: "DEMO-7", Kind: domain.KindItem}},
		Now: &api.SearchNow{Runs: &api.NowItems{Items: []api.NowItem{{ID: "DEMO-1"}}}, Note: &api.NowNote{ID: "mem/now.md#status"}}}, nil
}

// The log knows what stood beside the results, so that opening it is not read
// as a verdict on them.
func TestSearchLogKeepsWhatStoodBeside(t *testing.T) {
	l := &memLogger{}
	codes, _ := loggedCall(t, domain.ClassAgent, itemSearcher{}, l, map[string]string{api.SearchLogHeader: "cli"})
	if codes != "200 200 " || len(l.searches) != 1 || strings.Join(l.searches[0].Aside, " ") != "DEMO-7 DEMO-1 mem/now.md#status" || len(l.searches[0].IDs) != 0 {
		t.Errorf("statuses %q, searches %+v", codes, l.searches)
	}
	if len(l.gets) != 1 || l.gets[0].Class != domain.ResultItem {
		t.Errorf("gets %+v", l.gets)
	}
}
