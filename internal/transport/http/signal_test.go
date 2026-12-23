package httpapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
)

type fakeSignals struct {
	calls []string
	err   error
}

func (f *fakeSignals) Report(_ context.Context, by domain.Class, o domain.SignalObs) (signalsvc.Result, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s %s %v", by, o.Project, o.Kind, o.Fingerprint, o.Evidence))
	return signalsvc.Result{Count: 2, ItemID: "DEMO-4", Filed: true}, f.err
}

func signalRouter(t *testing.T, svc SignalService) (http.Handler, map[domain.Class]string) {
	t.Helper()
	_, tokens := setup(t, nil)
	hashes := map[domain.Class]string{}
	for c, tok := range tokens {
		hashes[c] = auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	d := Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}}
	if svc != nil {
		d.Signals = svc
	}
	return NewRouter(d), tokens
}

const signalBody = `{"project":"demo-app","kind":"doctor","fingerprint":"config","evidence":["run-1"]}`

// The reporter the service sees is the token's class and nothing a caller
// sends: the edge token reports nothing, and the body cannot name a class.
func TestSignalRouteClassTable(t *testing.T) {
	for class, want := range map[domain.Class]struct {
		status int
		call   string
	}{
		domain.ClassEdge:     {http.StatusForbidden, ""},
		domain.ClassAgent:    {http.StatusOK, "agent demo-app doctor config [run-1]"},
		domain.ClassOperator: {http.StatusOK, "operator demo-app doctor config [run-1]"},
	} {
		svc := &fakeSignals{}
		h, tokens := signalRouter(t, svc)
		res := do(h, req{method: http.MethodPost, ctype: "application/json", path: "/v1/signals", token: tokens[class], body: signalBody})
		if got := strings.Join(svc.calls, "; "); res.Code != want.status || got != want.call {
			t.Errorf("%s: %d, service %q; want %d, %q (%s)", class, res.Code, got, want.status, want.call, res.Body)
		}
		if want.status == http.StatusOK && strings.TrimSpace(res.Body.String()) != `{"count":2,"item_id":"DEMO-4","filed":true,"held":""}` {
			t.Errorf("%s: body %s", class, res.Body)
		}
	}
}

func TestSignalRouteRefusals(t *testing.T) {
	for _, c := range []struct {
		name, path, body string
		err              error
		status           int
		code             string
		reached          bool
	}{
		{"a field naming the reporter", "/v1/signals", `{"project":"demo-app","kind":"doctor","fingerprint":"config","by":"operator"}`, nil, 400, "invalid_json", false},
		{"a query", "/v1/signals?by=operator", signalBody, nil, 400, "invalid_query", false},
		{"a kind that is not the caller's", "/v1/signals", signalBody, fmt.Errorf("%w: no", domain.ErrSignalForbidden), 403, "forbidden", true},
		{"a fingerprint off the allowlist", "/v1/signals", signalBody, fmt.Errorf("%w: no", domain.ErrSignalInvalid), 422, "invalid_signal", true},
		{"a busy store", "/v1/signals", signalBody, domain.ErrItemBusy, 503, "busy", true},
	} {
		svc := &fakeSignals{err: c.err}
		h, tokens := signalRouter(t, svc)
		res := do(h, req{method: http.MethodPost, ctype: "application/json", path: c.path, token: tokens[domain.ClassAgent], body: c.body})
		if res.Code != c.status || !strings.Contains(res.Body.String(), `"code":"`+c.code+`"`) || (len(svc.calls) > 0) != c.reached {
			t.Errorf("%s: %d %s, service reached %v; want %d %s, reached %v", c.name, res.Code, res.Body, len(svc.calls) > 0, c.status, c.code, c.reached)
		}
	}
	// No service, no route.
	h, tokens := signalRouter(t, nil)
	if res := do(h, req{method: http.MethodPost, ctype: "application/json", path: "/v1/signals", token: tokens[domain.ClassOperator], body: signalBody}); res.Code != http.StatusNotFound {
		t.Errorf("without a signal service: %d, want 404", res.Code)
	}
}
