// Package e2e drives the hook, the spool, the ingest API and the projector
// together against a throwaway ultron-pg database.
package e2e

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// Replaying one spool file twice leaves every count unchanged (ULT-04
// Verify), and every line the hook writes passes ingest validation.
func TestReplayingASpoolFileTwiceChangesNoCount(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")

	dir := t.TempDir()
	day := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	names, payloads := edge.Fixtures()
	for i, p := range payloads {
		now := day.Add(time.Duration(i) * time.Second)
		o := edge.Options{SpoolDir: dir, Roots: []string{edge.FixtureRoot}, Policy: edge.FixturePolicy(), Host: "mac-1", Start: now, Now: func() time.Time { return now }}
		if wrote, err := edge.RunHook(bytes.NewReader(p), o); !wrote || err != nil {
			t.Fatalf("%s: wrote=%v err=%v", names[i], wrote, err)
		}
	}
	file := spool.Path(dir, day)

	tok, err := auth.Generate(domain.ClassEdge)
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL},
		Ingest: ingest.Service{P: postgres.Projector{Pool: app}},
	})
	c := &brainclient.Client{BaseURL: srv.URL, Token: tok, Host: "mac-1", HostKind: "mac"}

	first, err := c.ShipFile(ctx, file, 0)
	if err != nil {
		t.Fatal(err)
	}
	if first.Lines != len(payloads) || first.Accepted != len(payloads) || first.Rejected != 0 {
		t.Fatalf("first ship: %+v (fixtures %d)", first, len(payloads))
	}
	before, err := postgres.Counts(ctx, ro)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.ShipFile(ctx, file, 0)
	if err != nil {
		t.Fatal(err)
	}
	if second.Accepted != 0 || second.Duplicate != len(payloads) || second.Cursor != first.Cursor {
		t.Fatalf("replay: %+v", second)
	}
	after, err := postgres.Counts(ctx, ro)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("counts changed on replay:\n%v\n%v", before, after)
	}
	t.Logf("counts: %v", after)
}
