package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

const host = "127.0.0.1:7730"

func setup(t *testing.T, ui fstest.MapFS) (http.Handler, map[domain.Class]string) {
	t.Helper()
	tokens := map[domain.Class]string{}
	hashes := map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, err := auth.Generate(c)
		if err != nil {
			t.Fatal(err)
		}
		tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	d := Deps{
		Log:            slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Auth:           a,
		DB:             fakePinger{},
		AllowedHosts:   []string{host, "localhost:7730"},
		AllowedOrigins: []string{"http://" + host, "http://localhost:7730"},
		Version:        "test", Dirty: "false", Built: "t1",
	}
	if ui != nil {
		d.UI = ui
	}
	return NewRouter(d), tokens
}

type req struct {
	method, path, host, token, origin, ctype, body string
	noClient                                       bool
	headers                                        map[string]string
}

func do(h http.Handler, q req) *httptest.ResponseRecorder {
	if q.method == "" {
		q.method = http.MethodGet
	}
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	r.Host = host
	if q.host != "" {
		r.Host = q.host
	}
	if q.token != "" {
		r.Header.Set("Authorization", "Bearer "+q.token)
	}
	if q.origin != "" {
		r.Header.Set("Origin", q.origin)
	}
	if q.ctype != "" {
		r.Header.Set("Content-Type", q.ctype)
	}
	if !q.noClient {
		r.Header.Set(ClientHeader, "test")
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuthRejectsMissingOrInvalidToken(t *testing.T) {
	h, tokens := setup(t, nil)
	cases := map[string]req{
		"no token":          {path: "/v1/whoami"},
		"garbage token":     {path: "/v1/whoami", token: "ult_agent_nope"},
		"query-string only": {path: "/v1/whoami?token=" + tokens[domain.ClassOperator]},
		"cookie only":       {path: "/v1/whoami", headers: map[string]string{"Cookie": "token=" + tokens[domain.ClassOperator]}},
		"basic scheme":      {path: "/v1/whoami", headers: map[string]string{"Authorization": "Basic " + tokens[domain.ClassOperator]}},
		"unknown v1 route":  {path: "/v1/anything"},
	}
	for name, q := range cases {
		if w := do(h, q); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, w.Code)
		} else if !strings.Contains(w.Body.String(), `"code":"unauthorized"`) {
			t.Errorf("%s: body %s", name, w.Body)
		}
	}
}

func TestAuthAcceptsEachClass(t *testing.T) {
	h, tokens := setup(t, nil)
	for c, tok := range tokens {
		w := do(h, req{path: "/v1/whoami", token: tok})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"class":"`+string(c)+`"`) {
			t.Errorf("%s: %d %s", c, w.Code, w.Body)
		}
	}
}

func TestAuthRequiresClientHeader(t *testing.T) {
	h, tokens := setup(t, nil)
	w := do(h, req{path: "/v1/whoami", token: tokens[domain.ClassAgent], noClient: true})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}
}

func TestAuthRejectsNonJSONBody(t *testing.T) {
	h, tokens := setup(t, nil)
	tok := tokens[domain.ClassOperator]
	if w := do(h, req{method: "POST", path: "/v1/whoami", token: tok, ctype: "text/plain", body: "x"}); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %d, want 415", w.Code)
	}
	if w := do(h, req{method: "POST", path: "/v1/whoami", token: tok, ctype: "application/x-www-form-urlencoded", body: "a=b"}); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("form: %d, want 415", w.Code)
	}
}

func TestAuthCapabilityGate(t *testing.T) {
	_, tokens := setup(t, nil)
	hashes := map[domain.Class]string{}
	for c, tok := range tokens {
		hashes[c] = auth.Hash(tok)
	}
	a, _ := auth.NewAuthenticator(hashes)
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }
	h := authenticate(a, nil, require(domain.CapCurate, ok))
	cases := map[domain.Class]int{
		domain.ClassEdge:     http.StatusForbidden,
		domain.ClassAgent:    http.StatusForbidden,
		domain.ClassOperator: http.StatusNoContent,
	}
	for c, want := range cases {
		if w := do(h, req{path: "/v1/x", token: tokens[c]}); w.Code != want {
			t.Errorf("%s on curate: %d, want %d", c, w.Code, want)
		}
	}
}

func TestRebindForeignHostIsForbidden(t *testing.T) {
	h, tokens := setup(t, nil)
	tok := tokens[domain.ClassOperator]
	for _, hst := range []string{"evil.example:7730", "127.0.0.1.nip.io:7730", "127.0.0.1", "127.0.0.1:80", "localhost", "0.0.0.0:7730"} {
		for _, p := range []string{"/v1/whoami", "/healthz", "/"} {
			if w := do(h, req{path: p, host: hst, token: tok}); w.Code != http.StatusForbidden {
				t.Errorf("Host %s %s: %d, want 403", hst, p, w.Code)
			}
		}
	}
}

func TestRebindForeignOriginIsForbidden(t *testing.T) {
	h, tokens := setup(t, nil)
	tok := tokens[domain.ClassOperator]
	for _, o := range []string{"http://evil.example", "null", "http://localhost:3000", "https://127.0.0.1:7730", "http://127.0.0.1:7730.evil.example"} {
		if w := do(h, req{path: "/v1/whoami", token: tok, origin: o}); w.Code != http.StatusForbidden {
			t.Errorf("Origin %s: %d, want 403", o, w.Code)
		}
	}
	w := do(h, req{path: "/v1/whoami", token: tok, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}})
	if w.Code != http.StatusForbidden {
		t.Errorf("Sec-Fetch-Site cross-site: %d, want 403", w.Code)
	}
	if w := do(h, req{path: "/v1/whoami", token: tok, origin: "http://localhost:7730", host: "localhost:7730"}); w.Code != http.StatusOK {
		t.Errorf("same origin: %d, want 200", w.Code)
	}
}

func TestHealthz(t *testing.T) {
	h, _ := setup(t, nil)
	w := do(h, req{path: "/healthz", noClient: true})
	if want := `{"built":"t1","db":"ok","dirty":"false","status":"ok","version":"test"}`; strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("healthz body %s, want %s", w.Body, want)
	}
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"db":"ok"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Request-Id") == "" {
		t.Error("no request id")
	}
	down := NewRouter(Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), DB: fakePinger{errors.New("down")},
		AllowedHosts: []string{host},
	})
	if w := do(down, req{path: "/healthz"}); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("db down: %d, want 503", w.Code)
	}
}

func TestUISeam(t *testing.T) {
	h, _ := setup(t, nil)
	if w := do(h, req{path: "/"}); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "ui_not_built") {
		t.Errorf("api-only build: %d %s", w.Code, w.Body)
	}
	ui := fstest.MapFS{
		"index.html":    {Data: []byte("<html>ultron</html>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	h, _ = setup(t, ui)
	for _, p := range []string{"/", "/runs/abc"} {
		if w := do(h, req{path: p}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ultron") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := do(h, req{path: "/assets/app.js"}); !strings.Contains(w.Body.String(), "console.log") {
		t.Errorf("asset: %d", w.Code)
	}
}

func TestWideEventNeverLogsToken(t *testing.T) {
	var buf strings.Builder
	_, tokens := setup(t, nil)
	hashes := map[domain.Class]string{}
	for c, tok := range tokens {
		hashes[c] = auth.Hash(tok)
	}
	a, _ := auth.NewAuthenticator(hashes)
	h := NewRouter(Deps{
		Log: slog.New(slog.NewJSONHandler(&buf, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host},
	})
	tok := tokens[domain.ClassAgent]
	do(h, req{path: "/v1/whoami?token=" + tok, token: tok})
	out := buf.String()
	if strings.Contains(out, tok) || !strings.Contains(out, `"class":"agent"`) || !strings.Contains(out, `"status":200`) {
		t.Fatalf("log line: %s", out)
	}
}
