package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	readsvc "github.com/DanielSilva33/ultron/internal/service/read"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// A session in a folder nobody configured registers the project at the
// configured default tier; off and .ultron-ignore folders never reach the
// brain; a tier change in config.json reaches it with the next event.
func TestSessionInNewFolderIsDiscovered(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")

	home, root := t.TempDir(), filepath.Join(t.TempDir(), "www")
	for _, d := range []string{"ult-probe", "secret-lab", "quiet"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	user := config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierTelemetry, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}}
	if err := config.SaveUser(home, user); err != nil {
		t.Fatal(err)
	}

	day := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	spoolDir := config.SpoolDir(home)
	hook := func(i int, folder string) bool {
		t.Helper()
		hc, err := config.LoadHook(home)
		if err != nil {
			t.Fatal(err)
		}
		now := day.Add(time.Duration(i) * time.Minute)
		o := edge.Options{SpoolDir: spoolDir, Roots: hc.Roots, Policy: hc.Policy, Host: hc.Host.Name, Start: now, Now: func() time.Time { return now }}
		p, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "s-" + folder, "source": "startup",
			"cwd": filepath.Join(root, folder)})
		wrote, err := edge.RunHook(bytes.NewReader(p), o)
		if err != nil {
			t.Fatal(err)
		}
		return wrote
	}
	if !hook(0, "ult-probe") {
		t.Fatal("new folder not captured")
	}
	if hook(1, "secret-lab") || hook(2, "quiet") {
		t.Fatal("an off folder wrote a spool line")
	}

	h := newDiscoBrain(t, app)
	ship := func() {
		t.Helper()
		if st, err := h.edge.ShipFile(ctx, filepath.Join(spoolDir, "2026-12-17.jsonl"), 0); err != nil || st.Rejected != 0 {
			t.Fatalf("ship: %+v %v", st, err)
		}
	}
	ship()
	got := projectsBySlug(t, h.reader)
	p, ok := got["ult-probe"]
	if !ok || p.Tier != "telemetry" || !p.FirstSeen.Equal(day) || !p.LastSeen.Equal(day) || p.Host != "mac-1" {
		t.Fatalf("ult-probe not discovered as telemetry: %+v (all %v)", p, got)
	}
	for _, s := range []string{"secret-lab", "quiet"} {
		if _, ok := got[s]; ok {
			t.Errorf("%s reached the brain", s)
		}
	}

	user.Tiers["ult-probe"] = domain.TierStandard
	if err := config.SaveUser(home, user); err != nil {
		t.Fatal(err)
	}
	hook(3, "ult-probe")
	ship()
	p = projectsBySlug(t, h.reader)["ult-probe"]
	if p.Tier != "standard" || !p.FirstSeen.Equal(day) || !p.LastSeen.Equal(day.Add(3*time.Minute)) {
		t.Errorf("tier change not mirrored: %+v", p)
	}
}

type discoBrain struct {
	edge, reader *brainclient.Client
}

// newDiscoBrain serves the real router on a test server, with an edge token to
// ship and an agent token to read.
func newDiscoBrain(t *testing.T, app *pgxpool.Pool) discoBrain {
	t.Helper()
	tokens, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range []domain.Class{domain.ClassEdge, domain.ClassAgent} {
		tok, err := auth.Generate(c)
		if err != nil {
			t.Fatal(err)
		}
		tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL},
		Ingest: ingest.Service{P: postgres.Projector{Pool: app}},
		Read:   readsvc.Service{Store: postgres.Reader{Pool: app}},
	})
	return discoBrain{
		edge:   &brainclient.Client{BaseURL: srv.URL, Token: tokens[domain.ClassEdge], Host: "mac-1", HostKind: "mac"},
		reader: &brainclient.Client{BaseURL: srv.URL, Token: tokens[domain.ClassAgent]},
	}
}

func projectsBySlug(t *testing.T, c *brainclient.Client) map[string]api.Project {
	t.Helper()
	ps, err := c.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]api.Project{}
	for _, p := range ps {
		out[p.Slug] = p
	}
	return out
}
