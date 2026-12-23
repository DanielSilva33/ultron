package e2e

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// ULT-21a: the real router over a real database. Two projects, one shared
// scope and global hold a doc and a memory each that all match one query;
// the billing rows are the leak traps, one per leg.
func TestSearchRoute(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	toks := map[domain.Class]string{}
	hashes := map[domain.Class]string{}
	for _, c := range domain.Classes {
		toks[c], _ = auth.Generate(c)
		hashes[c] = auth.Hash(toks[c])
	}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	mem := &memory.Service{Store: postgres.Memory{Pool: app}, Dir: t.TempDir()}
	if err := mem.Open(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mem.Close)
	reader := postgres.Reader{Pool: ro}
	roots := map[string]string{"demo-app": "project:demo-app", "demo-billing": "project:demo-billing", "shared": "shared:demo", "handbook": "global"}
	docSvc := docs.Service{Store: postgres.Docs{Pool: app}, Search: reader, Roots: roots}
	var logs bytes.Buffer
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.NewJSONHandler(&logs, nil)), Auth: authn,
		DB: postgres.Pinger{Pool: app}, AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL}, Memory: mem, Docs: docSvc,
		Search: search.Service{Docs: docSvc, Store: reader, Memory: postgres.Memory{Pool: ro}}})

	for path, body := range map[string]string{
		"demo-app/runbook.md":     "# Deploy\n\n## Signing key rotation\nRotate the signing key in the app vault before a deploy.\n",
		"demo-app/old.md":         "# Old deploy\n\nStatus: superseded by runbook.md.\n\n## Signing key rotation\nRotate the signing key by hand.\n",
		"demo-billing/runbook.md": "# Billing deploy\n\n## Signing key rotation\nRotate the signing key of the billing ledger. Signing key rotation, signing key.\n",
		"shared/policy.md":        "# Policy\n\n## Signing key rotation\nEvery signing key rotates each quarter.\n",
		"handbook/keys.md":        "# Handbook\n\n## Signing key rotation\nA signing key is never emailed.\n",
	} {
		if _, err := docSvc.Upsert(ctx, api.DocRequest{Path: path, Body: body}); err != nil {
			t.Fatal(path, err)
		}
	}
	remember := func(scope, title, body string) string {
		t.Helper()
		res, err := mem.Remember(ctx, domain.ClassOperator, api.MemoryRequest{Kind: domain.KindLesson, Scope: scope, Title: title, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	memApp := remember("project:demo-app", "Signing key rotation", "The app signing key rotation needs a restart.")
	memBilling := remember("project:demo-billing", "Signing key rotation", "The billing signing key rotation, signing key, signing key.")
	memShared := remember("shared:demo", "Signing key rotation day", "Signing key rotation happens on Mondays.")
	memGlobal := remember("global", "Signing key rule", "A signing key rotation is logged.")
	memOld := remember("project:demo-app", "Signing key rotation, old", "The signing key rotation was monthly.")
	sup, err := mem.Supersede(ctx, domain.ClassOperator, memOld, api.MemoryRequest{Body: "The signing key rotation is quarterly."})
	if err != nil {
		t.Fatal(err)
	}
	memNew := sup.ID

	client := func(c domain.Class) *brainclient.Client { return &brainclient.Client{BaseURL: srv.URL, Token: toks[c]} }
	const text = "signing key rotation"
	idsOf := func(res api.SearchResponse) []string {
		var out []string
		for _, r := range res.Results {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		return out
	}
	const (
		docApp, docOld   = "demo-app/runbook.md#signing-key-rotation", "demo-app/old.md#signing-key-rotation"
		docBilling       = "demo-billing/runbook.md#signing-key-rotation"
		docShared, docGl = "shared/policy.md#signing-key-rotation", "handbook/keys.md#signing-key-rotation"
	)
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }
	wide := api.SearchRequest{Text: text, K: 20, MaxTokens: api.SearchMaxTokens}

	// Agent and operator may search; the answer is the same and says it is
	// degraded. Edge ingests only (asserted below).
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		req := wide
		req.Project = "demo-app"
		res, err := client(c).Search(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		want := sorted(docApp, docShared, docGl, memApp, memShared, memGlobal, memNew)
		if got := idsOf(res); !slices.Equal(got, want) {
			t.Errorf("%s in demo-app:\n got %v\nwant %v", c, got, want)
		}
		if res.Degraded != api.DegradedNoVector || !slices.Equal(res.Scopes, []string{"project:demo-app", "global", "shared:*"}) || res.More != 0 {
			t.Errorf("%s: degraded %q scopes %v more %d", c, res.Degraded, res.Scopes, res.More)
		}
		for _, r := range res.Results {
			if strings.HasPrefix(r.Scope, "project:") && r.Scope != "project:demo-app" {
				t.Errorf("%s: leak %s (%s)", c, r.ID, r.Scope)
			}
		}
	}
	ag := client(domain.ClassAgent)
	// The other project sees its own rows and not demo-app's.
	billing := wide
	billing.Project = "demo-billing"
	if res, err := ag.Search(ctx, billing); err != nil || !slices.Equal(idsOf(res), sorted(docBilling, docShared, docGl, memBilling, memShared, memGlobal)) {
		t.Errorf("demo-billing: %v %v", idsOf(res), err)
	}
	// No project, and a project nothing is filed under: shared and global only.
	for _, project := range []string{"", "nope", domain.OtherProject} {
		req := wide
		req.Project = project
		if res, err := ag.Search(ctx, req); err != nil || !slices.Equal(idsOf(res), sorted(docShared, docGl, memShared, memGlobal)) {
			t.Errorf("project %q: %v %v", project, idsOf(res), err)
		}
	}
	// A project cannot be widened into a scope list or a pattern.
	var se *brainclient.StatusError
	for _, project := range []string{"demo-app,demo-billing", "project:demo-billing", "%", "*", "demo-billing' OR '1'='1"} {
		req := wide
		req.Project = project
		if _, err := ag.Search(ctx, req); !errors.As(err, &se) || se.Status != 400 {
			t.Errorf("project %q: %v", project, err)
		}
	}
	// Stale rows come back only when asked for, with their status.
	stale := wide
	stale.Project, stale.IncludeStale = "demo-app", true
	res, err := ag.Search(ctx, stale)
	if err != nil || !slices.Contains(idsOf(res), docOld) || !slices.Contains(idsOf(res), memOld) || slices.Contains(idsOf(res), docBilling) {
		t.Fatalf("include_stale: %v %v", idsOf(res), err)
	}
	for _, r := range res.Results {
		if (r.ID == docOld || r.ID == memOld) && r.Status != "superseded" {
			t.Errorf("%s status %q", r.ID, r.Status)
		}
	}

	// Defaults: five lines within 600 tokens, each line in the index shape,
	// and the two behind them by title.
	def, err := ag.Search(ctx, api.SearchRequest{Text: text, Project: "demo-app"})
	if err != nil || len(def.Results) != api.SearchDefaultK+2 || def.Tokens > api.SearchDefaultTokens || def.More != 0 {
		t.Fatalf("defaults: %d lines, %d tokens, %d more, %v", len(def.Results), def.Tokens, def.More, err)
	}
	sum := mdchunk.EstimateTokens(api.SearchIndexHead)
	for i, r := range def.Results {
		line := r.Line()
		sum += mdchunk.EstimateTokens(line)
		if i >= api.SearchDefaultK {
			if !r.Brief || r.Snippet != "" || line != r.ID+" · "+r.Title {
				t.Errorf("title line: %q", line)
			}
			continue
		}
		if len([]rune(r.Snippet)) > api.SnippetMax || r.Snippet == "" || strings.ContainsAny(line, "\n\r\t") ||
			!strings.HasPrefix(line, r.ID+" · "+r.Kind+" · ") || !strings.HasSuffix(line, " · "+r.Status+"]") || len(r.Date) != 10 {
			t.Errorf("line: %q", line)
		}
	}
	if sum != def.Tokens {
		t.Errorf("tokens %d, the lines add up to %d", def.Tokens, sum)
	}
	// The budget cuts whole lines and says how many it left out; above the
	// default k there are no titles.
	five := 0
	for _, r := range def.Results[:api.SearchDefaultK] {
		five += mdchunk.EstimateTokens(r.Line())
	}
	tight, err := ag.Search(ctx, api.SearchRequest{Text: text, Project: "demo-app", K: 20, MaxTokens: five - 1})
	if err != nil || len(tight.Results) != api.SearchDefaultK-1 || tight.Tokens >= five || tight.More != 3 {
		t.Errorf("budget: %d lines, %d tokens, %d more, %v", len(tight.Results), tight.Tokens, tight.More, err)
	}
	for _, bad := range []api.SearchRequest{{Text: ""}, {Text: " "}, {Text: "a\x1b[2J"}, {Text: strings.Repeat("a", api.SearchMaxText+1)},
		{Text: text, K: api.SearchMaxK + 1}, {Text: text, K: -1}, {Text: text, MaxTokens: api.SearchMaxTokens + 1}} {
		if _, err := ag.Search(ctx, bad); !errors.As(err, &se) || se.Status != 400 {
			t.Errorf("request k=%d max=%d len=%d: %v", bad.K, bad.MaxTokens, len(bad.Text), err)
		}
	}

	// get: own, shared and global ids read back; another project's answer
	// exactly like an id that does not exist.
	for _, id := range []string{docApp, docShared, docGl, memApp, memShared, memGlobal, docOld, memOld} {
		got, err := client(domain.ClassAgent).Get(ctx, api.GetRequest{ID: id, Project: "demo-app"})
		if err != nil || got.ID != id || !strings.Contains(strings.ToLower(got.Body), "signing key") {
			t.Errorf("get %s: %+v %v", id, got, err)
		}
	}
	// The edge token ingests only: search and get answer 403.
	if _, err := client(domain.ClassEdge).Get(ctx, api.GetRequest{ID: docApp, Project: "demo-app"}); !errors.As(err, &se) || se.Status != 403 {
		t.Errorf("edge get: want 403, got %v", err)
	}
	if _, err := client(domain.ClassEdge).Search(ctx, api.SearchRequest{Text: text}); !errors.As(err, &se) || se.Status != 403 {
		t.Errorf("edge search: want 403, got %v", err)
	}
	old, _ := ag.Get(ctx, api.GetRequest{ID: memOld, Project: "demo-app"})
	if old.Status != "superseded" || !slices.Contains(old.Links, "superseded_by "+memNew) {
		t.Errorf("get of a superseded memory: status %q links %v", old.Status, old.Links)
	}
	_, missing := ag.Get(ctx, api.GetRequest{ID: "demo-app/none.md#x", Project: "demo-app"})
	for _, req := range []api.GetRequest{
		{ID: docBilling, Project: "demo-app"}, {ID: memBilling, Project: "demo-app"}, {ID: docBilling}, {ID: memBilling, Project: "nope"},
		{ID: docApp, Project: "demo-billing"}, {ID: memApp}, {ID: "mem_01JFA0000000000000000000ZZ", Project: "demo-app"},
	} {
		_, err := ag.Get(ctx, req)
		if !errors.As(err, &se) || se.Status != 404 || err.Error() != missing.Error() {
			t.Errorf("get %s from %q: %v", req.ID, req.Project, err)
		}
	}
	if _, err := ag.Get(ctx, api.GetRequest{ID: docApp, Project: "demo-app,demo-billing"}); !errors.As(err, &se) || se.Status != 400 {
		t.Errorf("get with a widened project: %v", err)
	}

	// Telemetry: the language and counts, never the text or an id.
	logs.Reset()
	if _, err := ag.Search(ctx, api.SearchRequest{Text: "onde está a rotação da signing key canary-needle", Project: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.Get(ctx, api.GetRequest{ID: memApp, Project: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	line := logs.String()
	for _, want := range []string{`"query_lang":"pt"`, `"search_degraded":"no-vector"`, `"search_results":`, `"search_project":"demo-app"`, `"path":"/v1/search"`, `"get_kind":"lesson"`} {
		if !strings.Contains(line, want) {
			t.Errorf("wide event lacks %s:\n%s", want, line)
		}
	}
	for _, leak := range []string{"canary-needle", "rotação", memApp, "restart"} {
		if strings.Contains(line, leak) {
			t.Errorf("wide event holds %q:\n%s", leak, line)
		}
	}
}
