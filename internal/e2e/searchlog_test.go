package e2e

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/service/searchlog"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// logBrain is a brain over the eval fixture's docs, with the search log on.
func logBrain(t *testing.T) (c *brainclient.Client, rec *searchlog.Recorder, mem *memory.Service, su *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	db := pgtest.New(t)
	su = db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	tok, _ := auth.Generate(domain.ClassAgent)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassAgent: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	mem = &memory.Service{Store: postgres.Memory{Pool: app}, Dir: t.TempDir()}
	if err := mem.Open(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mem.Close)
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{}
	for _, r := range src.Set.Corpus {
		roots[r.Name] = r.Scope
	}
	reader := postgres.Reader{Pool: ro}
	docSvc := docs.Service{Store: postgres.Docs{Pool: app}, Search: reader, Roots: roots}
	n := 0
	for _, r := range src.Set.Corpus {
		dir := os.DirFS("../eval/fixture/" + r.Root)
		err := fs.WalkDir(dir, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return err
			}
			b, err := fs.ReadFile(dir, p)
			if err == nil {
				_, err = docSvc.Upsert(ctx, api.DocRequest{Path: r.Name + "/" + p, Body: string(b)})
				n++
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n == 0 {
		t.Fatal("no fixture docs")
	}
	log := postgres.SearchLog{Pool: app}
	rec = searchlog.New(log, slog.New(slog.DiscardHandler), searchlog.QueueSize)
	t.Cleanup(rec.Close)
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.DiscardHandler), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{u.Host}, Search: search.Service{Docs: docSvc, Store: reader, Memory: postgres.Memory{Pool: ro}},
		SearchLog: rec, Searches: searchlog.Reader{Log: reader, Purge: log, Lost: rec.Lost, Now: time.Now}})
	return &brainclient.Client{BaseURL: srv.URL, Token: tok, SearchLog: api.SearchLogCLI, Session: "s-1"}, rec, mem, su
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

// ULT-AUD1a: a search and the get after it, over HTTP, down to the row; then
// the log's tables are gone and both still answer.
func TestSearchLogEndToEnd(t *testing.T) {
	c, rec, mem, su := logBrain(t)
	ctx := context.Background()
	m, err := mem.Remember(ctx, domain.ClassOperator, api.MemoryRequest{Kind: domain.KindLesson, Scope: "global", Title: "Walrus feeding", Body: "The walrus eats at noon."})
	if err != nil {
		t.Fatal(err)
	}
	ask := func() {
		t.Helper()
		res, err := c.Search(ctx, api.SearchRequest{Text: "walrus feeding", Project: "demo-app"})
		if err != nil || !slices.ContainsFunc(res.Results, func(r api.SearchResult) bool { return r.ID == m.ID }) {
			t.Fatalf("search: %+v %v", res, err)
		}
		if _, err := c.Get(ctx, api.GetRequest{ID: m.ID, Project: "demo-app"}); err != nil {
			t.Fatal(err)
		}
	}
	ask()
	var got api.LoggedSearches
	eventually(t, "the search logged as opened", func() bool {
		if got, err = c.Searches(ctx, brainclient.SearchLogQuery{Project: "demo-app"}); err != nil {
			t.Fatal(err)
		}
		return len(got.Searches) == 1 && got.Searches[0].State == api.SearchOpened
	})
	s := got.Searches[0]
	if s.Query != "walrus feeding" || s.Caller != "agent" || s.Session != "s-1" || s.Degraded != api.DegradedNoVector || s.LatencyMS <= 0 ||
		s.Opened[0].ID != m.ID || s.Opened[0].Rank < 1 || s.Results[s.Opened[0].Rank-1] != (api.LoggedResult{ID: m.ID, Class: "memory"}) {
		t.Errorf("logged %+v", s)
	}
	var hits int
	if err := su.QueryRow(ctx, `SELECT hits FROM memory WHERE id = $1`, m.ID).Scan(&hits); err != nil || hits != 1 {
		t.Errorf("hits %d (%v), want 1: listed once, opened once", hits, err)
	}
	if _, err := su.Exec(ctx, `DROP TABLE get_log, search_log`); err != nil {
		t.Fatal(err)
	}
	ask()
	eventually(t, "both failures counted", func() bool { _, f := rec.Lost(); return f == 2 })
}

// ULTRON-39: a result shown by its title alone is a listed one, so the get of
// it counts the search as opened, at its rank.
func TestAGetOfATitleOpensItsSearch(t *testing.T) {
	c, _, mem, _ := logBrain(t)
	ctx := context.Background()
	for i := range 7 {
		if _, err := mem.Remember(ctx, domain.ClassOperator, api.MemoryRequest{Kind: domain.KindLesson, Scope: "global",
			Title: fmt.Sprintf("Walrus feeding %d", i), Body: fmt.Sprintf("The walrus number %d eats at noon.", i)}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := c.Search(ctx, api.SearchRequest{Text: "walrus feeding", Project: "demo-app"})
	if err != nil || len(res.Results) < 7 || res.Results[4].Brief || !res.Results[5].Brief {
		t.Fatalf("want five full lines and titles after them: %+v %v", res.Results, err)
	}
	if _, err := c.Get(ctx, api.GetRequest{ID: res.Results[6].ID, Project: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the search logged as opened", func() bool {
		got, err := c.Searches(ctx, brainclient.SearchLogQuery{Project: "demo-app"})
		if err != nil {
			t.Fatal(err)
		}
		return len(got.Searches) == 1 && got.Searches[0].State == api.SearchOpened && got.Searches[0].Opened[0].Rank == 7
	})
}

// The log stays off the request path: over the fixture's queries, on and off
// interleaved, the median search is no slower. The p95 of both is printed by
// -v; a gate on a busy host is too noisy to hold it to a few percent.
func TestSearchLogDoesNotSlowASearch(t *testing.T) {
	c, rec, _, _ := logBrain(t)
	off := *c
	off.SearchLog = ""
	src, _ := eval.LoadFixture()
	ctx := context.Background()
	var on, without []time.Duration
	run := func(c *brainclient.Client, into *[]time.Duration, text string) {
		start := time.Now()
		if _, err := c.Search(ctx, api.SearchRequest{Text: text, Project: "demo-app"}); err != nil {
			t.Fatal(err)
		}
		*into = append(*into, time.Since(start))
	}
	for i := range 1000 {
		q := src.Set.Queries[i/2%len(src.Set.Queries)].Query
		if i%2 == 0 {
			run(c, &on, q)
			run(&off, &without, q)
		} else {
			run(&off, &without, q)
			run(c, &on, q)
		}
	}
	at := func(d []time.Duration, q float64) time.Duration {
		slices.Sort(d)
		return d[int(q*float64(len(d)-1))]
	}
	dropped, failed := rec.Lost()
	t.Logf("p50 on %v off %v, p95 on %v off %v, dropped %d, failed %d", at(on, .5), at(without, .5), at(on, .95), at(without, .95), dropped, failed)
	if dropped+failed != 0 || at(on, .5) > at(without, .5)*5/4 {
		t.Errorf("p50 %v with the log, %v without; dropped %d, failed %d", at(on, .5), at(without, .5), dropped, failed)
	}
}
