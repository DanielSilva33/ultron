package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
)

func (f *fakeGate) MainStatus(context.Context, domain.Class, string, string) (gatesvc.MainState, error) {
	return gatesvc.MainState{Checks: []string{"check", "gate"}, Outcomes: map[string]domain.GateOutcome{"check": domain.GateRed}}, nil
}

func (f *fakeGate) RecordMain(_ context.Context, by domain.Class, g domain.MainGate) (gatesvc.MainResult, error) {
	return gatesvc.MainResult{Outcome: g.Outcome, Fresh: true, Signal: &signalsvc.Result{Count: 2, ItemID: "DEMO-4", Held: domain.HeldOpen}}, nil
}

// Both main gate routes are the gate capability's, never the agent's.
func TestMainGateRoutesClassTable(t *testing.T) {
	sha := strings.Repeat("b", 40)
	body := `{"project":"demo-app","sha":"` + sha + `","check":"check","outcome":"red","seconds":7,"tail":["broke"]}`
	for class, want := range map[domain.Class]int{domain.ClassEdge: http.StatusOK, domain.ClassOperator: http.StatusOK, domain.ClassAgent: http.StatusForbidden} {
		_, tokens := setup(t, nil)
		hashes := map[domain.Class]string{}
		for c, tok := range tokens {
			hashes[c] = auth.Hash(tok)
		}
		a, err := auth.NewAuthenticator(hashes)
		if err != nil {
			t.Fatal(err)
		}
		h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
			AllowedOrigins: []string{"http://" + host}, Gate: &fakeGate{}, Items: &fakeItems{}})
		for _, c := range []struct{ method, path, body, answer string }{
			{http.MethodPost, "/v1/gate/main", body, `{"outcome":"red","fresh":true,"count":2,"item":"DEMO-4","held":"open"}`},
			{http.MethodGet, "/v1/gate/main?project=demo-app&sha=" + sha, "", `{"checks":["check","gate"],"outcomes":{"check":"red"}}`},
		} {
			if want != http.StatusOK {
				c.answer = "token class lacks gate"
			}
			res := do(h, req{method: c.method, ctype: "application/json", path: c.path, token: tokens[class], body: c.body})
			if res.Code != want || !strings.Contains(res.Body.String(), c.answer) {
				t.Errorf("%s %s: %d %s; want %d holding %s", class, c.method, res.Code, res.Body, want, c.answer)
			}
		}
	}
}
