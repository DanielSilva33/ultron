package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/stream"
)

// memOwner is repository/postgres.Owner in memory; the SQL has its own test.
type memOwner struct {
	mu              sync.Mutex
	codes, sessions map[string]time.Time // hash: when it expires
}

func newMemOwner() *memOwner {
	return &memOwner{codes: map[string]time.Time{}, sessions: map[string]time.Time{}}
}

func (m *memOwner) SaveCode(_ context.Context, hash string, _, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codes[hash] = expires
	return nil
}

func (m *memOwner) Trade(_ context.Context, code, session string, at, expires time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.codes[code].After(at) {
		return false, nil
	}
	delete(m.codes, code)
	m.sessions[session] = expires
	return true, nil
}

func (m *memOwner) Session(_ context.Context, hash string, at time.Time) (domain.OwnerSession, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp := m.sessions[hash]
	return domain.OwnerSession{Since: exp.Add(-domain.OwnerSessionTTL), Until: exp}, exp.After(at), nil
}

func (m *memOwner) End(_ context.Context, hash string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, hash)
	return nil
}

func (m *memOwner) EndAll(context.Context, time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.sessions)
	clear(m.sessions)
	clear(m.codes)
	return n, nil
}

type ownerBrain struct {
	http.Handler
	tokens map[domain.Class]string
	now    time.Time
	log    bytes.Buffer
	store  *memOwner
}

func newOwnerBrain(t *testing.T, d Deps) *ownerBrain {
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
	b := &ownerBrain{tokens: tokens, now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), store: newMemOwner()}
	d.Log, d.Auth, d.DB = slog.New(slog.NewJSONHandler(&b.log, nil)), a, fakePinger{}
	d.AllowedHosts, d.AllowedOrigins = []string{host}, []string{"http://" + host}
	d.Owner = &auth.Owner{Store: b.store, Now: func() time.Time { return b.now }}
	b.Handler = NewRouter(d)
	return b
}

func (b *ownerBrain) code(t *testing.T) string {
	t.Helper()
	res := do(b, req{method: http.MethodPost, path: api.OwnerCodesPath, token: b.tokens[domain.ClassOperator]})
	var c api.OwnerCode
	if err := json.Unmarshal(res.Body.Bytes(), &c); err != nil || res.Code != http.StatusCreated || len(c.Code) != 43 {
		t.Fatalf("a code: %d %s", res.Code, res.Body)
	}
	return c.Code
}

func (b *ownerBrain) trade(code string, with ...func(*req)) *httptest.ResponseRecorder {
	q := req{method: http.MethodPost, path: api.OwnerSessionPath, ctype: "application/json", body: `{"code":"` + code + `"}`, origin: "http://" + host}
	for _, f := range with {
		f(&q)
	}
	return do(b, q)
}

// open is a browser that became the owner's: the token it keeps.
func (b *ownerBrain) open(t *testing.T) string {
	t.Helper()
	res := b.trade(b.code(t))
	var got api.OwnerToken
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != http.StatusOK || !got.Until.Equal(b.now.Add(domain.OwnerSessionTTL)) {
		t.Fatalf("trade: %d %s", res.Code, res.Body)
	}
	return got.Token
}

func (b *ownerBrain) isOwner(t *testing.T, token string) bool {
	t.Helper()
	res := do(b, req{path: api.OwnerSessionPath, token: token})
	var st api.OwnerState
	if err := json.Unmarshal(res.Body.Bytes(), &st); err != nil || res.Code != http.StatusOK || st.Owner != (st.Since != nil) || st.Owner != (st.Until != nil && st.Until.Equal(st.Since.Add(domain.OwnerSessionTTL))) {
		t.Fatalf("session: %d %s", res.Code, res.Body)
	}
	return st.Owner
}

func TestOwnerCodeOpensOneBrowserOnce(t *testing.T) {
	b := newOwnerBrain(t, Deps{})
	code := b.code(t)
	res := b.trade(code)
	var got api.OwnerToken
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != http.StatusOK || !auth.IsOwnerToken(got.Token) || strings.Contains(got.Token, code) || res.Header().Get("Set-Cookie") != "" {
		t.Fatalf("trade: %d %s %v", res.Code, res.Body, res.Header())
	}
	if !b.isOwner(t, got.Token) || b.isOwner(t, "") || b.isOwner(t, code) || b.isOwner(t, "ult_owner_"+code) || b.isOwner(t, b.tokens[domain.ClassOperator]) {
		t.Error("the token of the trade, and only that, says owner")
	}
	old := b.code(t)
	b.now = b.now.Add(domain.OwnerCodeTTL)
	for name, bad := range map[string]string{"used": code, "old": old, "wrong": strings.Repeat("A", 43), "empty": "", "long": strings.Repeat("A", 5000)} {
		if res := b.trade(bad); res.Code != http.StatusUnauthorized || !strings.Contains(res.Body.String(), `"owner_code"`) {
			t.Errorf("%s code: %d %s", name, res.Code, res.Body)
		}
	}
	if log := b.log.String(); strings.Contains(log, code) || strings.Contains(log, got.Token) || strings.Contains(log, old) {
		t.Error("a code or a token is in the log")
	}
}

// A browser sends a cookie to every port of 127.0.0.1: none may speak as him.
func TestOwnerCookieIsNobody(t *testing.T) {
	b := newOwnerBrain(t, Deps{Items: &fakeItems{}})
	token := b.open(t)
	for _, value := range []string{token, strings.TrimPrefix(token, "ult_owner_")} {
		for _, q := range []req{{path: "/v1/board"}, {method: http.MethodPost, path: "/v1/items/DEMO-1/answer", ctype: "application/json", body: `{"answer":"yes","question":1}`}} {
			q.headers = map[string]string{"Cookie": "ultron_owner=" + value}
			if res := do(b, q); res.Code != http.StatusUnauthorized {
				t.Errorf("%s with a cookie and nothing else: %d %s", q.path, res.Code, res.Body)
			}
		}
	}
	if res := do(b, req{path: api.OwnerSessionPath, headers: map[string]string{"Cookie": "ultron_owner=" + token}}); !strings.Contains(res.Body.String(), `"owner":false`) {
		t.Errorf("a cookie is his: %s", res.Body)
	}
}

func TestOwnerWrongCodesTire(t *testing.T) {
	b := newOwnerBrain(t, Deps{})
	for i := range 10 {
		if res := b.trade("x"); res.Code != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i, res.Code)
		}
	}
	good := b.code(t)
	for _, bad := range []string{"x", strings.Repeat("A", 43)} {
		if res := b.trade(bad); res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") == "" {
			t.Fatalf("after ten: %d %s", res.Code, res.Body)
		}
	}
	if res := b.trade(good); res.Code != http.StatusOK {
		t.Fatalf("junk of another program locks his own code out: %d %s", res.Code, res.Body)
	}
	b.now = b.now.Add(time.Minute)
	if res := b.trade("x"); res.Code != http.StatusUnauthorized {
		t.Fatalf("a minute later: %d %s", res.Code, res.Body)
	}
}

func TestOwnerTokenPassesTheSameChecks(t *testing.T) {
	b := newOwnerBrain(t, Deps{})
	token := b.open(t)
	other := b.code(t)
	for _, c := range []struct {
		name, code string
		q          req
	}{
		{"origin", "forbidden_origin", req{path: "/v1/whoami", origin: "http://127.0.0.1:9999"}},
		{"host", "forbidden_host", req{path: "/v1/whoami", host: "evil.example"}},
		{"client header", "missing_client_header", req{path: "/v1/whoami", noClient: true}},
		{"body", "unsupported_media_type", req{method: http.MethodPost, path: "/v1/items/DEMO-1/answer", body: "{}", ctype: "text/plain"}},
		{"state, client header", "missing_client_header", req{path: api.OwnerSessionPath, noClient: true}},
		{"end, client header", "missing_client_header", req{method: http.MethodDelete, path: api.OwnerSessionPath, noClient: true}},
		{"trade, origin", "forbidden_origin", req{method: http.MethodPost, path: api.OwnerSessionPath, ctype: "application/json", body: `{"code":"` + other + `"}`, origin: "http://evil.example"}},
		{"trade, client header", "missing_client_header", req{method: http.MethodPost, path: api.OwnerSessionPath, ctype: "application/json", body: `{"code":"` + other + `"}`, noClient: true}},
		{"trade, body", "unsupported_media_type", req{method: http.MethodPost, path: api.OwnerSessionPath, ctype: "text/plain", body: `{"code":"` + other + `"}`}},
	} {
		c.q.token = token
		if res := do(b, c.q); !strings.Contains(res.Body.String(), `"`+c.code+`"`) {
			t.Errorf("%s: %d %s", c.name, res.Code, res.Body)
		}
	}
	who := func(token string) string { return do(b, req{path: "/v1/whoami", token: token}).Body.String() }
	if got := who(token); !strings.Contains(got, `"class":"owner"`) || !strings.Contains(got, `["read","search","answer","suggest"]`) {
		t.Errorf("his browser: %s", got)
	}
	for _, bad := range []string{token[:len(token)-1], token + "A", strings.TrimPrefix(token, "ult_owner_"), "ult_owner_" + strings.Repeat("A", 43)} {
		if got := who(bad); !strings.Contains(got, `"unauthorized"`) {
			t.Errorf("%d characters that are no token of his: %s", len(bad), got)
		}
	}
}

func TestOwnerSessionEnds(t *testing.T) {
	b := newOwnerBrain(t, Deps{})
	one, two := b.open(t), b.open(t)
	status := func(token string) int { return do(b, req{path: "/v1/whoami", token: token}).Code }
	if res := do(b, req{method: http.MethodDelete, path: api.OwnerSessionPath, token: one}); res.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Code, res.Body)
	}
	if status(one) != http.StatusUnauthorized || status(two) != http.StatusOK {
		t.Errorf("after one ended: %d %d", status(one), status(two))
	}
	unused := b.code(t)
	for c, want := range map[domain.Class]int{domain.ClassEdge: 403, domain.ClassAgent: 403} {
		for _, q := range []req{{method: http.MethodDelete, path: api.OwnerSessionsPath}, {method: http.MethodPost, path: api.OwnerCodesPath}} {
			q.token = b.tokens[c]
			if res := do(b, q); res.Code != want {
				t.Errorf("%s %s %s: %d", c, q.method, q.path, res.Code)
			}
		}
	}
	if res := do(b, req{method: http.MethodDelete, path: api.OwnerSessionsPath, token: b.tokens[domain.ClassOperator]}); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"ended":1}` {
		t.Fatalf("close: %d %s", res.Code, res.Body)
	}
	if status(two) != http.StatusUnauthorized || b.isOwner(t, two) || b.trade(unused).Code != http.StatusUnauthorized {
		t.Error("a token or an open code outlived `board close`")
	}
	three := b.open(t)
	b.now = b.now.Add(domain.OwnerSessionTTL)
	if status(three) != http.StatusUnauthorized {
		t.Error("a token holds past its 90 days")
	}
}

// Every route of the brain, asked as the owner's browser: what is not a read,
// a search, an answer or an idea is refused before any service is reached.
func TestOwnerMovesNothingElse(t *testing.T) {
	// A service that is reached is a nil pointer and fails the test.
	b := newOwnerBrain(t, Deps{Items: &fakeItems{},
		Memory: struct{ MemoryService }{}, Gate: struct{ GateService }{}, Signals: struct{ SignalService }{}, Ingest: struct{ Ingester }{}, Usage: struct{ UsageIngester }{}, Limits: struct{ LimitsIngester }{}, Turns: struct{ TurnIngester }{}, TurnPurge: struct{ TurnPurger }{}, Docs: struct{ DocIngester }{}, Starts: struct{ StartService }{},
		Searches: struct{ SearchLogReader }{}})
	token := b.open(t)
	for _, p := range []string{"/v1/items", "/v1/items/DEMO-1/approve", "/v1/items/DEMO-1/claim", "/v1/items/DEMO-1/block", "/v1/items/DEMO-1/unblock", "/v1/items/DEMO-1/drop",
		"/v1/items/DEMO-1/set", "/v1/items/DEMO-1/grant", "/v1/items/DEMO-1/revoke", "/v1/items/DEMO-1/gate", "/v1/items/DEMO-1/verdict", "/v1/items/DEMO-1/landing", "/v1/items/DEMO-1/landed",
		"/v1/items/DEMO-1/live", api.IngestPath, api.UsagePath, api.LimitsPath, api.TurnsPath, api.TurnPurgePath, api.DocsPath, api.DocRootPath, api.RunStartsPath, api.OwnerCodesPath,
		"/v1/items/DEMO-1/ask", api.MemoryPath, api.MemoryProposePath, api.MemoryPath + "/x/supersede", api.MemoryPath + "/x/forget", api.MemoryPath + "/x/purge", api.MemoryPath + "/x/accept", api.MemoryPath + "/x/reject", api.MemoryPath + "/x/merge", api.MemoryReplayPath, api.MemoryExportPath, api.MemoryImportPath, api.MemoryPath + "/x/flag", api.SignalsPath, api.HarvestPath, api.HarvestBatchesPath + "/x/undo", api.SearchLogPurgePath, api.MainGatePath, "DELETE " + api.OwnerSessionsPath} {
		method, p, ok := strings.Cut(p, " ")
		if !ok {
			method, p = http.MethodPost, method
		}
		if res := do(b, req{method: method, path: p, ctype: "application/json", body: "{}", token: token}); res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "lacks") {
			t.Errorf("%s %s: %d %s", method, p, res.Code, res.Body)
		}
	}
	if res := do(b, req{path: "/v1/board", token: token}); res.Code != http.StatusOK {
		t.Errorf("the board: %d %s", res.Code, res.Body)
	}
}

// An open stream ends with the session that opened it, and only that one.
func TestOwnerStreamEndsWithItsSession(t *testing.T) {
	for _, c := range []struct {
		name      string
		heartbeat time.Duration
		end       func(b *ownerBrain, m *memOwner, one string)
		two       bool // the other browser's stream goes on
	}{
		{"board close", time.Hour, func(b *ownerBrain, _ *memOwner, _ string) {
			do(b, req{method: http.MethodDelete, path: api.OwnerSessionsPath, token: b.tokens[domain.ClassOperator]})
		}, false},
		{"its own end", time.Hour, func(b *ownerBrain, _ *memOwner, one string) {
			do(b, req{method: http.MethodDelete, path: api.OwnerSessionPath, token: one})
		}, true},
		{"its 90 days", 5 * time.Millisecond, func(_ *ownerBrain, m *memOwner, one string) {
			_ = m.End(t.Context(), auth.Hash(one), time.Time{}) // the row, with no word to the brain
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newOwnerBrain(t, Deps{Stream: stream.NewHub(8, 8), StreamOptions: StreamOptions{Heartbeat: c.heartbeat}})
			srv := httptest.NewServer(b)
			t.Cleanup(srv.Close)
			one, two := b.open(t), b.open(t)
			his, other, agent := openStream(t, srv, one), openStream(t, srv, two), openStream(t, srv, b.tokens[domain.ClassAgent])
			c.end(b, b.store, one)
			ends := func(lines <-chan string, within time.Duration) bool {
				for late := time.After(within); ; {
					select {
					case _, open := <-lines:
						if !open {
							return true
						}
					case <-late:
						return false
					}
				}
			}
			if !ends(his, 5*time.Second) {
				t.Error("the stream outlives its session")
			}
			if c.two == ends(other, 100*time.Millisecond) || ends(agent, 100*time.Millisecond) {
				t.Error("the wrong stream ended, or the other browser's did not")
			}
		})
	}
}
