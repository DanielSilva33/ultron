package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

type fakeTurns struct{ calls int }

func (f *fakeTurns) Ingest(context.Context, api.TurnsRequest) (api.TurnsResponse, error) {
	f.calls++
	return api.TurnsResponse{Rejected: []api.RejectedLine{}}, nil
}

func (f *fakeTurns) SearchTurns(context.Context, api.TurnSearchRequest) (api.TurnSearchResponse, error) {
	f.calls++
	return api.TurnSearchResponse{Frame: api.TurnFrame}, nil
}

// turnsRouter serves f and returns a call that posts as a class.
func turnsRouter(t *testing.T, d Deps) func(c domain.Class, path, body string) int {
	t.Helper()
	tokens, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, _ := auth.Generate(c)
		tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	d.Log, d.Auth, d.DB = slog.New(slog.NewJSONHandler(io.Discard, nil)), a, fakePinger{}
	d.AllowedHosts, d.AllowedOrigins = []string{host}, []string{"http://" + host}
	h := NewRouter(d)
	return func(c domain.Class, path, body string) int {
		return do(h, req{method: "POST", path: path, token: tokens[c], ctype: "application/json", body: body}).Code
	}
}

func TestTurnSearchRouteRefusesTheEdgeToken(t *testing.T) {
	f := &fakeTurns{}
	post := turnsRouter(t, Deps{TurnSearch: f})
	body := `{"text":"retry","project":"demo-app"}`
	if c := post(domain.ClassEdge, api.TurnSearchPath, body); c != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("edge token = %d, calls %d", c, f.calls)
	}
	if c := post(domain.ClassAgent, api.TurnSearchPath, body); c != http.StatusOK || f.calls != 1 {
		t.Fatalf("agent token = %d, calls %d", c, f.calls)
	}
}

func TestTurnsRouteTakesOnlyTheEdgeToken(t *testing.T) {
	f := &fakeTurns{}
	send := turnsRouter(t, Deps{Turns: f})
	body := `{"turns":[]}`
	post := func(c domain.Class, b string) int { return send(c, api.TurnsPath, b) }
	if c := post(domain.ClassAgent, body); c != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("agent token = %d, calls %d: an agent must not write turns", c, f.calls)
	}
	if c := post(domain.ClassEdge, body); c != http.StatusOK || f.calls != 1 {
		t.Fatalf("edge token = %d, calls %d", c, f.calls)
	}
	if c := post(domain.ClassEdge, `{"turns":[],"host":"x"}`); c != http.StatusBadRequest || f.calls != 1 {
		t.Fatalf("unknown field = %d, calls %d", c, f.calls)
	}
}

func (f *fakeTurns) Purge(context.Context, api.TurnPurgeRequest) (api.TurnPurgeResponse, error) {
	f.calls++
	return api.TurnPurgeResponse{}, nil
}

func TestTurnPurgeRouteTakesOnlyTheCuratingToken(t *testing.T) {
	f := &fakeTurns{}
	post := turnsRouter(t, Deps{TurnPurge: f})
	for _, c := range domain.Classes {
		want := http.StatusForbidden
		if c.Allows(domain.CapCurate) {
			want = http.StatusOK
		}
		if got := post(c, api.TurnPurgePath, `{"session":"s-1"}`); got != want {
			t.Errorf("%s token = %d, want %d", c, got, want)
		}
	}
	if f.calls != 1 {
		t.Fatalf("calls = %d", f.calls)
	}
}
