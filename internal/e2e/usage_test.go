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
	"github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// Usage from an off or .ultron-ignore project never reaches the brain, not
// even as token counts, and leaves no cursor behind.
func TestUsageSkipsOffAndIgnoredProjects(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	tok, err := auth.Generate(domain.ClassEdge)
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	pr := postgres.Projector{Pool: app}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{srv.Listener.Addr().String()}, AllowedOrigins: []string{"http://" + srv.Listener.Addr().String()},
		Ingest: ingest.Service{P: pr, U: pr}, Usage: ingest.Service{P: pr, U: pr},
	})
	srv.Start()
	t.Cleanup(srv.Close)

	root := filepath.Join(t.TempDir(), "code")
	for _, d := range []string{"demo-app", "secret-lab", "quiet"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "quiet", edge.IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pol := domain.Policy{Default: domain.TierStandard, Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}}
	transcripts := filepath.Join(t.TempDir(), "projects")
	for _, s := range []struct{ project, session string }{{"demo-app", "sess-on"}, {"secret-lab", "sess-off"}, {"quiet", "sess-ignored"}} {
		cwd := filepath.Join(root, s.project)
		line := `{"type":"assistant","sessionId":"` + s.session + `","cwd":"` + cwd + `","timestamp":"2026-12-17T10:00:01.000Z",` +
			`"message":{"id":"msg_` + s.session + `","model":"claude-opus-x","usage":{"input_tokens":2,"output_tokens":5}}}` + "\n"
		path := filepath.Join(transcripts, strings.NewReplacer("/", "-").Replace(cwd), s.session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(t.TempDir(), "cursors.json")
	a := &usage.Adapter{Root: transcripts, StatePath: state,
		Client: &brainclient.Client{BaseURL: srv.URL, Token: tok, Host: "mac-1", HostKind: "mac"},
		Policy: func() ([]string, domain.Policy, error) { return []string{root}, pol, nil }}
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	count := func(session string) (n int) {
		if err := app.QueryRow(ctx, `SELECT count(*) FROM api_usage WHERE session_id = $1`, session).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("sess-on") != 1 {
		t.Fatalf("anchor: the on project shipped %d rows, want 1", count("sess-on"))
	}
	for _, s := range []string{"sess-off", "sess-ignored"} {
		if n := count(s); n != 0 {
			t.Errorf("%s: %d api_usage rows, want 0", s, n)
		}
	}
	b, _ := os.ReadFile(state)
	if strings.Contains(string(b), "secret-lab") || strings.Contains(string(b), "quiet") || !strings.Contains(string(b), "demo-app") {
		t.Errorf("cursor state: %s", b)
	}
}
