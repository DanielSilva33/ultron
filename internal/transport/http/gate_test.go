package httpapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
)

type fakeGate struct{ calls []string }

func (f *fakeGate) Record(_ context.Context, by domain.Class, g domain.GateResult) (gatesvc.Result, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %.4s %s %s %d %d %v", by, g.ItemID, g.SHA, g.CheckName, g.Outcome, g.Exit, g.DurationMS, g.Tail))
	return gatesvc.Result{Outcome: g.Outcome, Fresh: true, State: domain.ItemReview, Moved: true}, nil
}

func (f *fakeGate) Status(_ context.Context, by domain.Class, id, sha string) (gatesvc.Status, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s status %s %.4s", by, id, sha))
	return gatesvc.Status{Project: "demo-app", State: domain.ItemRunning, Checks: []string{"check"}, Outcomes: map[string]domain.GateOutcome{"check": domain.GateRed}}, nil
}

func (f *fakeGate) Head(_ context.Context, by domain.Class, id string) (gatesvc.Head, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s head %s", by, id))
	return gatesvc.Head{Project: "demo-app", State: domain.ItemLanding, SHA: strings.Repeat("c", 40), Outcome: domain.GateGreen, Verdict: domain.ReviewApprove, By: "run-7", Approved: strings.Repeat("a", 40)}, nil
}

func (f *fakeGate) Review(_ context.Context, by domain.Class, r domain.Review) (domain.ItemState, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s verdict %s %.4s %s %s", by, r.ItemID, r.SHA, r.Verdict, r.By))
	return domain.ItemLanding, true, nil
}

func (f *fakeGate) Claim(_ context.Context, by domain.Class, id, sha string) (int64, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s claim %s %.4s", by, id, sha))
	if id == "DEMO-9" {
		return 0, fmt.Errorf("%w: alice asked for changes", domain.ErrItemEnded)
	}
	return 41, nil
}

func (f *fakeGate) Landed(_ context.Context, by domain.Class, id, head, landed, proof string) (domain.ItemState, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s landed %s %.4s %.4s %s", by, id, head, landed, proof))
	return domain.ItemDone, true, nil
}

func (f *fakeGate) LandedLater(_ context.Context, by domain.Class, id, head, landed, proof, reason string) (domain.ItemState, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s later %s %.4s %.4s %s %s", by, id, head, landed, proof, reason))
	return domain.ItemDone, true, nil
}

func (f *fakeGate) Live(_ context.Context, by domain.Class, v domain.LiveVerdict) (domain.ItemState, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s live %s %.4s %s %s", by, v.ItemID, v.SHA, v.Result, v.At.Format(time.DateOnly)))
	return domain.ItemDone, true, nil
}

// The truth table's new capability: a gate result is posted by the edge or
// the operator token, never by the agent's, and the item verbs beside it
// (review, land) stay closed to every token.
func TestGateRouteClassTable(t *testing.T) {
	body := `{"sha":"` + strings.Repeat("a", 40) + `","check":"check","outcome":"green","exit_code":0,"duration_ms":7,"tail":["check: ok"]}`
	const call = " DEMO-1 aaaa check green 0 7 [check: ok]"
	for class, want := range map[domain.Class]struct {
		status int
		call   string
	}{
		domain.ClassEdge:     {http.StatusOK, "edge" + call},
		domain.ClassOperator: {http.StatusOK, "operator" + call},
		domain.ClassAgent:    {http.StatusForbidden, ""},
	} {
		_, tokens := setup(t, nil)
		hashes := map[domain.Class]string{}
		for c, tok := range tokens {
			hashes[c] = auth.Hash(tok)
		}
		a, err := auth.NewAuthenticator(hashes)
		if err != nil {
			t.Fatal(err)
		}
		svc, items := &fakeGate{}, &fakeItems{}
		h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
			AllowedOrigins: []string{"http://" + host}, Gate: svc, Items: items})
		res := do(h, req{method: http.MethodPost, ctype: "application/json", path: "/v1/items/DEMO-1/gate", token: tokens[class], body: body})
		if got := strings.Join(svc.calls, "; "); res.Code != want.status || got != want.call {
			t.Errorf("%s: %d, service %q; want %d, %q (%s)", class, res.Code, got, want.status, want.call, res.Body)
		}
		if want.status == http.StatusOK && strings.TrimSpace(res.Body.String()) != `{"outcome":"green","fresh":true,"state":"review","moved":true}` {
			t.Errorf("%s: body %s", class, res.Body)
		}
		if want.status != http.StatusOK && !strings.Contains(res.Body.String(), "token class lacks gate") {
			t.Errorf("%s: refusal %s", class, res.Body)
		}
		for _, verb := range []string{"review", "land", "watch", "done"} {
			res := do(h, req{method: http.MethodPost, ctype: "application/json", path: "/v1/items/DEMO-1/" + verb, token: tokens[class], body: "{}"})
			if res.Code != http.StatusForbidden || len(items.calls) != 0 {
				t.Errorf("%s on %s: %d, item service %q; want 403 and no call", class, verb, res.Code, items.calls)
			}
		}
	}
}

// The read `ultron gate` makes before a run is the gate capability's too:
// the edge class holds no other read of an item.
func TestGateStatusRouteClassTable(t *testing.T) {
	sha := strings.Repeat("b", 40)
	for class, want := range map[domain.Class]struct {
		status int
		call   string
	}{
		domain.ClassEdge:     {http.StatusOK, "edge status DEMO-1 bbbb"},
		domain.ClassOperator: {http.StatusOK, "operator status DEMO-1 bbbb"},
		domain.ClassAgent:    {http.StatusForbidden, ""},
	} {
		_, tokens := setup(t, nil)
		hashes := map[domain.Class]string{}
		for c, tok := range tokens {
			hashes[c] = auth.Hash(tok)
		}
		a, err := auth.NewAuthenticator(hashes)
		if err != nil {
			t.Fatal(err)
		}
		svc := &fakeGate{}
		h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
			AllowedOrigins: []string{"http://" + host}, Gate: svc, Items: &fakeItems{}})
		res := do(h, req{method: http.MethodGet, path: "/v1/items/DEMO-1/gate?sha=" + sha, token: tokens[class]})
		if got := strings.Join(svc.calls, "; "); res.Code != want.status || got != want.call {
			t.Errorf("%s: %d, service %q; want %d, %q", class, res.Code, got, want.status, want.call)
		}
		if want.status == http.StatusOK && strings.TrimSpace(res.Body.String()) != `{"project":"demo-app","state":"running","checks":["check"],"outcomes":{"check":"red"}}` {
			t.Errorf("%s: body %s", class, res.Body)
		}
		if res = do(h, req{method: http.MethodGet, path: "/v1/items/DEMO-1/gate?sha=" + sha + "&state=done", token: tokens[class]}); want.status == http.StatusOK && res.Code != http.StatusBadRequest {
			t.Errorf("%s: an unknown query key answered %d, want 400", class, res.Code)
		}
	}
}

// A verdict, a landing and the read before them are the gate capability's:
// the edge and the operator token, never the agent's.
func TestVerdictAndLandedRouteClassTable(t *testing.T) {
	c, d := strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, route := range []struct {
		method, path, body, call, answer string
	}{
		{http.MethodGet, "/v1/items/DEMO-1/verdict", "", "head DEMO-1",
			`{"project":"demo-app","state":"landing","sha":"` + c + `","outcome":"green","verdict":"approve","by":"run-7","approved_sha":"` + strings.Repeat("a", 40) + `","landed_sha":""}`},
		{http.MethodPost, "/v1/items/DEMO-1/verdict", `{"sha":"` + c + `","verdict":"approve","by":"run-7"}`, "verdict DEMO-1 cccc approve run-7", `{"state":"landing","moved":true}`},
		{http.MethodPost, "/v1/items/DEMO-1/landed", `{"head_sha":"` + c + `","landed_sha":"` + d + `","proof":"remote"}`, "landed DEMO-1 cccc dddd remote", `{"state":"done","moved":true}`},
		{http.MethodPost, "/v1/items/DEMO-1/landed", `{"head_sha":"` + c + `","landed_sha":"` + d + `","proof":"local","reason":"merged late"}`, "later DEMO-1 cccc dddd local merged late", `{"state":"done","moved":true}`},
		{http.MethodPost, "/v1/items/DEMO-1/live", `{"sha":"` + c + `","result":"pass","at":"2026-12-17T10:00:00Z"}`, "live DEMO-1 cccc pass 2026-12-17", `{"state":"done","fresh":true}`},
		{http.MethodPost, "/v1/items/DEMO-1/landing", `{"head_sha":"` + c + `"}`, "claim DEMO-1 cccc", `{"pos":41}`},
	} {
		for class, status := range map[domain.Class]int{domain.ClassEdge: http.StatusOK, domain.ClassOperator: http.StatusOK, domain.ClassAgent: http.StatusForbidden} {
			_, tokens := setup(t, nil)
			hashes := map[domain.Class]string{}
			for c, tok := range tokens {
				hashes[c] = auth.Hash(tok)
			}
			a, err := auth.NewAuthenticator(hashes)
			if err != nil {
				t.Fatal(err)
			}
			svc, items := &fakeGate{}, &fakeItems{}
			h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
				AllowedOrigins: []string{"http://" + host}, Gate: svc, Items: items})
			r := req{method: route.method, path: route.path, token: tokens[class], body: route.body}
			if route.body != "" {
				r.ctype = "application/json"
			}
			res := do(h, r)
			wantCall := ""
			if status == http.StatusOK {
				wantCall = string(class) + " " + route.call
			}
			if got := strings.Join(svc.calls, "; "); res.Code != status || got != wantCall || len(items.calls) != 0 {
				t.Errorf("%s %s as %s: %d, gate service %q, item service %q; want %d, %q and no item call (%s)", route.method, route.path, class, res.Code, got, items.calls, status, wantCall, res.Body)
			}
			if status == http.StatusOK && strings.TrimSpace(res.Body.String()) != route.answer {
				t.Errorf("%s %s as %s: body %s", route.method, route.path, class, res.Body)
			}
			if status != http.StatusOK && !strings.Contains(res.Body.String(), "token class lacks gate") {
				t.Errorf("%s %s as %s: refusal %s", route.method, route.path, class, res.Body)
			}
			// An unknown query key and an unknown body field are refused.
			bad := r
			bad.path += "?state=done"
			if res = do(h, bad); status == http.StatusOK && res.Code != http.StatusBadRequest {
				t.Errorf("%s %s as %s: an unknown query key answered %d, want 400", route.method, route.path, class, res.Code)
			}
			if bad = r; route.body != "" && status == http.StatusOK {
				bad.body = strings.Replace(route.body, "{", `{"state":"done",`, 1)
				if res = do(h, bad); res.Code != http.StatusBadRequest {
					t.Errorf("%s %s as %s: an unknown body field answered %d, want 400", route.method, route.path, class, res.Code)
				}
			}
		}
	}
}

// A claim his word stands against is a 409 with a code of its own, which the
// lane tells from every other conflict.
func TestClaimRefusedByHisWordHasItsOwnCode(t *testing.T) {
	_, tokens := setup(t, nil)
	hashes := map[domain.Class]string{}
	for c, tok := range tokens {
		hashes[c] = auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	gate := &fakeGate{}
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host},
		AllowedOrigins: []string{"http://" + host}, Gate: gate, Items: &fakeItems{}})
	// The item verb `claim` is a worker's, on its own path: the landing's claim must not take it.
	if res := do(h, req{method: http.MethodPost, path: "/v1/items/DEMO-1/claim", token: tokens[domain.ClassAgent], ctype: "application/json", body: `{}`}); res.Code == http.StatusForbidden || len(gate.calls) != 0 {
		t.Fatalf("the item verb claim went to the gate: %d, %v", res.Code, gate.calls)
	}
	res := do(h, req{method: http.MethodPost, path: "/v1/items/DEMO-9/landing", token: tokens[domain.ClassEdge], ctype: "application/json",
		body: `{"head_sha":"` + strings.Repeat("c", 40) + `"}`})
	if got := res.Body.String(); res.Code != http.StatusConflict || !strings.Contains(got, `"approval_ended"`) || !strings.Contains(got, "alice asked for changes") {
		t.Errorf("%d %s", res.Code, got)
	}
}
