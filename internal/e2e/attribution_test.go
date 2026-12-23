package e2e

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// TE-01 end to end: rows shipped before attribution existed get their
// classes from a re-ship (ultron backfill), and the doctor check reads them
// back from the brain within 5% of the stored input.
func TestAttributionReshipAndDoctor(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	edgeTok, _ := auth.Generate(domain.ClassEdge)
	readTok, _ := auth.Generate(domain.ClassOperator)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(edgeTok), domain.ClassOperator: auth.Hash(readTok)})
	if err != nil {
		t.Fatal(err)
	}
	pr := postgres.Projector{Pool: app}
	ing := ingest.Service{P: pr, U: pr}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{srv.Listener.Addr().String()}, AllowedOrigins: []string{"http://" + srv.Listener.Addr().String()},
		Ingest: ing, Usage: ing, Read: read.Service{Store: postgres.Reader{Pool: ro}},
	})
	srv.Start()
	t.Cleanup(srv.Close)
	client := bfClient{
		edge: &brainclient.Client{BaseURL: srv.URL, Token: edgeTok, Host: "mac-1", HostKind: "mac", Backfill: true},
		read: &brainclient.Client{BaseURL: srv.URL, Token: readTok},
	}

	code := filepath.Join(t.TempDir(), "code")
	cwd := filepath.Join(code, "demo-app")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	roots := edge.ExpandRoots([]string{code})
	cwd = filepath.Join(roots[0], "demo-app")
	const session = "0b6c7e0e-aaaa-bbbb-cccc-444455556666"
	transcripts := filepath.Join(t.TempDir(), "projects")
	path := filepath.Join(transcripts, strings.NewReplacer("/", "-").Replace(cwd), session+".jsonl")
	writeFile(t, path, attrfix.Demo(session, cwd)...)
	pol := domain.Policy{Default: domain.TierStandard}
	tier := func(c string) domain.Tier { return edge.ResolveProject(c, roots, pol).Tier }

	// What a pre-TE-01 adapter shipped: the same rows with no ctx.
	rows, _, err := usage.AttributeTranscript(path, 0, tier)
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows %d err %v", len(rows), err)
	}
	for i := range rows {
		rows[i].Ctx = nil
	}
	if res, err := client.SendUsage(ctx, rows); err != nil || res.Accepted != 4 {
		t.Fatalf("pre-TE-01 ship: %+v %v", res, err)
	}
	o := backfill.Options{Root: transcripts, Sessions: []string{session}, Roots: []string{code}, Policy: pol,
		Host: "mac-1", HostKind: "mac", Client: client, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	if _, err := backfill.Backfill(ctx, o); err != nil {
		t.Fatal(err)
	}
	runs, err := client.SessionRuns(ctx, session)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %+v %v", runs, err)
	}
	rep := attr.FromRuns(runs)
	var out strings.Builder
	if err := rep.Check(&out); err != nil || rep.Attributed != 4 || rep.Calls != 4 || rep.Input != runs[0].Tokens.Input+runs[0].Tokens.CacheRead+runs[0].Tokens.CacheWrite {
		t.Fatalf("doctor: %v attributed=%d input=%d tokens=%+v\n%s", err, rep.Attributed, rep.Input, runs[0].Tokens, out.String())
	}
	if !strings.Contains(out.String(), "assistant") || strings.Contains(out.String(), "demo-app") {
		t.Fatalf("report:\n%s", out.String())
	}
}
