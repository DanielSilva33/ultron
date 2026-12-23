package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
)

type fakeIngester struct {
	err     error
	calls   int
	unknown int
}

func (f *fakeIngester) Ingest(_ context.Context, r api.IngestRequest) (api.IngestResponse, error) {
	f.calls++
	return api.IngestResponse{Cursor: r.End, Accepted: len(r.Lines), Rejected: []api.RejectedLine{}, UnknownEnds: f.unknown}, f.err
}

func ingestRouter(t *testing.T, f *fakeIngester) (http.Handler, map[domain.Class]string) {
	t.Helper()
	return ingestRouterLog(t, f, io.Discard)
}

func ingestRouterLog(t *testing.T, f *fakeIngester, logw io.Writer) (http.Handler, map[domain.Class]string) {
	t.Helper()
	return routerWith(t, logw, func(d *Deps) { d.Ingest = f })
}

// routerWith builds the router with one token per class; set fills in the
// route dependencies under test.
func routerWith(t *testing.T, logw io.Writer, set func(*Deps)) (http.Handler, map[domain.Class]string) {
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
	d := Deps{
		Log: slog.New(slog.NewJSONHandler(logw, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host},
	}
	set(&d)
	return NewRouter(d), tokens
}

const ingestBody = `{"host":"mac-1","host_kind":"mac","file":"2026-12-17.jsonl","offset":0,"end":3,"lines":["{}"]}`

func TestIngestRequiresIngestCapability(t *testing.T) {
	f := &fakeIngester{}
	h, tokens := ingestRouter(t, f)
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		if w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[c], ctype: "application/json", body: ingestBody}); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", c, w.Code)
		}
	}
	w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: ingestBody})
	if w.Code != http.StatusOK || f.calls != 1 {
		t.Fatalf("edge: %d %s", w.Code, w.Body)
	}
	var res api.IngestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Cursor != 3 || res.Accepted != 1 {
		t.Fatalf("body %s", w.Body)
	}
	if w := do(h, req{path: api.IngestPath, token: tokens[domain.ClassEdge]}); w.Code == http.StatusOK {
		t.Errorf("GET accepted")
	}
}

func TestIngestDecodesStrictly(t *testing.T) {
	f := &fakeIngester{}
	h, tokens := ingestRouter(t, f)
	for name, body := range map[string]string{
		"unknown field": strings.Replace(ingestBody, `"lines"`, `"extra":1,"lines"`, 1),
		"trailing":      ingestBody + `{}`,
		"not json":      `nope`,
		"wrong type":    strings.Replace(ingestBody, `"offset":0`, `"offset":"0"`, 1),
	} {
		if w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: body}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if f.calls != 0 {
		t.Errorf("service called %d times", f.calls)
	}
}

func TestIngestMapsErrors(t *testing.T) {
	cases := []struct {
		err  error
		code int
		want string
	}{
		{&domain.CursorGapError{Cursor: 42}, http.StatusConflict, `"cursor":42`},
		{errors.Join(ingest.ErrInvalid, errors.New("file")), http.StatusBadRequest, `"invalid_batch"`},
		{errors.New("db down: secret detail"), http.StatusInternalServerError, `"internal"`},
	}
	for _, c := range cases {
		h, tokens := ingestRouter(t, &fakeIngester{err: c.err})
		w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: ingestBody})
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) || strings.Contains(w.Body.String(), "secret detail") {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
}

// The file name is client input: it reaches the log only once the envelope
// has been validated.
func TestIngestLogsFileOnlyAfterValidation(t *testing.T) {
	var buf bytes.Buffer
	h, tokens := ingestRouterLog(t, &fakeIngester{err: errors.Join(ingest.ErrInvalid, errors.New("file"))}, &buf)
	body := strings.Replace(ingestBody, "2026-12-17.jsonl", "canary-not-a-day-file", 1)
	if w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: body}); w.Code != http.StatusBadRequest {
		t.Fatalf("code %d", w.Code)
	}
	if strings.Contains(buf.String(), "canary") {
		t.Fatalf("unvalidated file name logged: %s", buf.String())
	}
	buf.Reset()
	h, tokens = ingestRouterLog(t, &fakeIngester{}, &buf)
	if w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: ingestBody}); w.Code != http.StatusOK {
		t.Fatalf("code %d", w.Code)
	}
	if !strings.Contains(buf.String(), `"ingest_file":"2026-12-17.jsonl"`) {
		t.Fatalf("valid file name not logged: %s", buf.String())
	}
}

// An end that named no run is counted in the log line, not in the answer.
func TestIngestLogsUnknownEnds(t *testing.T) {
	for n, want := range map[int]bool{0: false, 2: true} {
		var buf bytes.Buffer
		h, tokens := ingestRouterLog(t, &fakeIngester{unknown: n}, &buf)
		w := do(h, req{method: "POST", path: api.IngestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: ingestBody})
		if w.Code != http.StatusOK || strings.Contains(strings.ToLower(w.Body.String()), "unknown") {
			t.Fatalf("%d: %s", w.Code, w.Body)
		}
		if got := strings.Contains(buf.String(), `"ingest_unknown_ends":2`); got != want || !want && strings.Contains(buf.String(), "unknown_ends") {
			t.Errorf("%d: %s", n, buf.String())
		}
	}
}

type fakeUsage struct {
	calls int
	last  api.UsageRequest
}

func (f *fakeUsage) IngestUsage(_ context.Context, r api.UsageRequest) (api.UsageResponse, error) {
	f.calls++
	f.last = r
	return api.UsageResponse{Accepted: len(r.Rows), Rejected: []api.RejectedLine{}}, nil
}

func TestUsageRouteNeedsIngestAndDecodesStrictly(t *testing.T) {
	tokens, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, _ := auth.Generate(c)
		tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeUsage{}
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Usage: f})
	body := `{"host":"mac-1","host_kind":"mac","rows":[{"message_id":"msg_1","model":"m","session":"s","ts":"2026-12-17T10:00:00Z","input_tokens":1,"output_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}]}`
	if w := do(h, req{method: "POST", path: api.UsagePath, token: tokens[domain.ClassAgent], ctype: "application/json", body: body}); w.Code != http.StatusForbidden {
		t.Errorf("agent: %d", w.Code)
	}
	if w := do(h, req{method: "POST", path: api.UsagePath, token: tokens[domain.ClassEdge], ctype: "application/json", body: body}); w.Code != http.StatusOK || f.calls != 1 {
		t.Fatalf("edge: %d %s", w.Code, w.Body)
	}
	text := strings.Replace(body, `"input_tokens":1`, `"text":"secret","input_tokens":1`, 1)
	if w := do(h, req{method: "POST", path: api.UsagePath, token: tokens[domain.ClassEdge], ctype: "application/json", body: text}); w.Code != http.StatusBadRequest || f.calls != 1 {
		t.Errorf("unknown field: %d", w.Code)
	}
}

// A share outside int16 is the service's to drop with its ctx: the decode
// must not reject the whole batch over it.
func TestUsageRouteDecodesAnyIntegerShare(t *testing.T) {
	tok, _ := auth.Generate(domain.ClassEdge)
	a, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeUsage{}
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Usage: f})
	body := `{"host":"mac-1","host_kind":"mac","rows":[{"message_id":"msg_1","model":"m","session":"s","ts":"2026-12-17T10:00:00Z","input_tokens":1,"output_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"ctx":{"method":"chain","system":1,"resolved_pm":40000}}]}`
	w := do(h, req{method: "POST", path: api.UsagePath, token: tok, ctype: "application/json", body: body})
	if w.Code != http.StatusOK || f.calls != 1 || len(f.last.Rows) != 1 {
		t.Fatalf("batch: %d %s", w.Code, w.Body)
	}
	if c := f.last.Rows[0].Ctx; c == nil || c.ResolvedPM == nil || int64(*c.ResolvedPM) != 40000 {
		t.Fatalf("share %+v", c)
	}
}

type fakeLimits struct{ calls int }

func (f *fakeLimits) IngestLimits(_ context.Context, r api.LimitsRequest) (api.LimitsResponse, error) {
	f.calls++
	if r.Meter != "anthropic-plan" {
		return api.LimitsResponse{}, fmt.Errorf("%w: meter", ingest.ErrInvalid)
	}
	return api.LimitsResponse{Accepted: len(r.Windows)}, nil
}

func TestLimitsRouteNeedsIngestAndValidates(t *testing.T) {
	tokens, hashes := map[domain.Class]string{}, map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, _ := auth.Generate(c)
		tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeLimits{}
	h := NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Limits: f})
	body := `{"meter":"anthropic-plan","sampled_at":"2026-12-17T10:00:00Z","windows":[{"minutes":300,"utilization":42,"resets_at":"2026-12-17T12:00:00Z"}]}`
	post := func(tok, b string) *httptest.ResponseRecorder {
		return do(h, req{method: "POST", path: api.LimitsPath, token: tok, ctype: "application/json", body: b})
	}
	if w := post("", body); w.Code != http.StatusUnauthorized || f.calls != 0 {
		t.Errorf("no token: %d", w.Code)
	}
	if w := post(tokens[domain.ClassAgent], body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Errorf("agent: %d", w.Code)
	}
	if w := post(tokens[domain.ClassEdge], body); w.Code != http.StatusOK || f.calls != 1 || !strings.Contains(w.Body.String(), `"accepted":1`) {
		t.Fatalf("edge: %d %s", w.Code, w.Body)
	}
	withPath := strings.Replace(body, `"meter"`, `"path":"/Users/alice/x.json","meter"`, 1)
	if w := post(tokens[domain.ClassEdge], withPath); w.Code != http.StatusBadRequest || f.calls != 1 {
		t.Errorf("unknown field: %d", w.Code)
	}
	if w := post(tokens[domain.ClassEdge], strings.Replace(body, "anthropic-plan", "none", 1)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_batch") {
		t.Errorf("invalid meter: %d %s", w.Code, w.Body)
	}
}

type fakeDocs struct{ calls int }

func (f *fakeDocs) Upsert(_ context.Context, r api.DocRequest) (api.DocResponse, error) {
	f.calls++
	if r.Scope != "global" {
		return api.DocResponse{}, fmt.Errorf("%w: scope", docs.ErrInvalid)
	}
	return api.DocResponse{Status: "created", Chunks: 1}, nil
}

func (f *fakeDocs) Root(context.Context, api.DocRootRequest) (api.DocRootResponse, error) {
	f.calls++
	return api.DocRootResponse{}, nil
}

func TestDocRouteIsEdgeOnlyAndValidates(t *testing.T) {
	f := &fakeDocs{}
	h, tokens := routerWith(t, io.Discard, func(d *Deps) { d.Docs = f })
	body := `{"path":"demo-app/a.md","scope":"global","body":"# A\nx\n"}`
	post := func(tok, b string) *httptest.ResponseRecorder {
		return do(h, req{method: "POST", path: api.DocsPath, token: tok, ctype: "application/json", body: b})
	}
	if w := post("", body); w.Code != http.StatusUnauthorized || f.calls != 0 {
		t.Errorf("no token: %d", w.Code)
	}
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		if w := post(tokens[c], body); w.Code != http.StatusForbidden || f.calls != 0 {
			t.Errorf("%s: %d", c, w.Code)
		}
	}
	if w := post(tokens[domain.ClassEdge], body); w.Code != http.StatusOK || f.calls != 1 || !strings.Contains(w.Body.String(), `"status":"created"`) {
		t.Fatalf("edge: %d %s", w.Code, w.Body)
	}
	if w := post(tokens[domain.ClassEdge], strings.Replace(body, `"path"`, `"tsv":"x","path"`, 1)); w.Code != http.StatusBadRequest || f.calls != 1 {
		t.Errorf("unknown field: %d", w.Code)
	}
	if w := post(tokens[domain.ClassEdge], strings.Replace(body, "global", "all", 1)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_doc") {
		t.Errorf("invalid scope: %d %s", w.Code, w.Body)
	}
	// Under MaxDocBody decoded, over the request cap once escaped: the
	// client is told the size, not that its JSON is broken.
	big := api.DocRequest{Path: "demo-app/a.md", Scope: "global", Body: strings.Repeat("<", api.MaxDocBody/2)}
	if api.DocRequestFits(big) {
		t.Fatal("escaped doc fits the request cap")
	}
	if !api.DocRequestFits(api.DocRequest{Path: "demo-app/a.md", Scope: "global", Body: strings.Repeat("a", api.MaxDocBody)}) {
		t.Fatal("plain doc at MaxDocBody does not fit")
	}
	bb, _ := json.Marshal(big)
	calls := f.calls
	if w := post(tokens[domain.ClassEdge], string(bb)); w.Code != http.StatusRequestEntityTooLarge || f.calls != calls || !strings.Contains(w.Body.String(), "too_large") {
		t.Errorf("escaped doc over the cap: %d %s", w.Code, w.Body)
	}
}

type docStore struct {
	got     []domain.Doc
	removed []string
}

func (s *docStore) ListDocs(context.Context, string) ([]domain.DocRef, error) {
	return []domain.DocRef{{Path: "notes/a.md", Scope: "global", Hash: "00"}}, nil
}

func (s *docStore) RemoveDocs(_ context.Context, _ string, paths []string) (int, error) {
	s.removed = append(s.removed, paths...)
	return len(paths), nil
}

func (s *docStore) UpsertDoc(_ context.Context, d domain.Doc) (domain.DocStatus, error) {
	s.got = append(s.got, d)
	return domain.DocCreated, nil
}

// The brain takes the scope from the root's allowlist entry: an unknown
// root is 403, a disagreeing scope 422, no scope or the same one is stored
// under the root's scope; a credential in the body is 422 and not stored.
func TestDocRouteBindsTheScopeToTheRoot(t *testing.T) {
	st := &docStore{}
	svc := docs.Service{Store: st, Roots: map[string]string{"demo-app": "project:demo-app", "notes": "global"}}
	h, tokens := routerWith(t, io.Discard, func(d *Deps) { d.Docs = svc })
	post := func(b string) *httptest.ResponseRecorder {
		return do(h, req{method: "POST", path: api.DocsPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: b})
	}
	for _, c := range []struct {
		body, code string
		status     int
	}{
		{`{"path":"other/a.md","body":"# A\nx\n"}`, "root_not_allowed", http.StatusForbidden},
		{`{"path":"Demo-App/a.md","scope":"project:demo-app","body":"# A\nx\n"}`, "root_not_allowed", http.StatusForbidden},
		{`{"path":"demo-app/a.md","scope":"global","body":"# A\nx\n"}`, "scope_mismatch", http.StatusUnprocessableEntity},
		{`{"path":"notes/a.md","scope":"project:demo-app","body":"# A\nx\n"}`, "scope_mismatch", http.StatusUnprocessableEntity},
		{`{"path":"notes/k.md","body":"# K\nkey: ` + "sk-ant-" + `api03-abcdefghijkl\n"}`, "secret_suspected", http.StatusUnprocessableEntity},
	} {
		if w := post(c.body); w.Code != c.status || !strings.Contains(w.Body.String(), c.code) {
			t.Errorf("%s: %d %s, want %d %s", c.body, w.Code, w.Body, c.status, c.code)
		}
	}
	if len(st.got) != 0 {
		t.Fatalf("refused docs reached the store: %d", len(st.got))
	}
	for _, b := range []string{`{"path":"demo-app/a.md","body":"# A\nx\n"}`, `{"path":"demo-app/b.md","scope":"project:demo-app","body":"# B\nx\n"}`} {
		if w := post(b); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", b, w.Code, w.Body)
		}
	}
	if len(st.got) != 2 || st.got[0].Scope != "project:demo-app" || st.got[1].Scope != "project:demo-app" {
		t.Fatalf("stored %+v", st.got)
	}
}

// The root route is edge only, refuses a root outside the allowlist and a
// removal that names another root, and follows the live roots.
func TestDocRootRoute(t *testing.T) {
	st := &docStore{}
	roots := domain.DocRoots{"notes": {Scope: "global"}}
	svc := docs.Service{Store: st, Roots: map[string]string{}, Live: rootsFile{&roots}}
	h, tokens := routerWith(t, io.Discard, func(d *Deps) { d.Docs = svc })
	post := func(tok, b string) *httptest.ResponseRecorder {
		return do(h, req{method: "POST", path: api.DocRootPath, token: tok, ctype: "application/json", body: b})
	}
	edge := tokens[domain.ClassEdge]
	if w := post(tokens[domain.ClassAgent], `{"root":"notes"}`); w.Code != http.StatusForbidden {
		t.Errorf("agent token: %d", w.Code)
	}
	if w := post(edge, `{"root":"other"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "root_not_allowed") {
		t.Errorf("unknown root: %d %s", w.Code, w.Body)
	}
	for _, b := range []string{`{"root":"notes","remove":["other/a.md"]}`, `{"root":"notes","remove":["notes/../other/a.md"]}`, `{"root":"notes","remove":["notesx/a.md"]}`} {
		if w := post(edge, b); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", b, w.Code, w.Body)
		}
	}
	if len(st.removed) != 0 {
		t.Fatalf("a refused request removed %v", st.removed)
	}
	w := post(edge, `{"root":"notes","remove":["notes/b.md"]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"removed":1`) || !strings.Contains(w.Body.String(), `"path":"notes/a.md"`) {
		t.Errorf("remove: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(st.removed, []string{"notes/b.md"}) {
		t.Errorf("removed %v", st.removed)
	}
	st.removed = nil
	for b, want := range map[string]int{`{"root":"notes","purge":true}`: http.StatusConflict, `{"root":"old/notes","purge":true}`: http.StatusBadRequest,
		`{"root":"","purge":true}`: http.StatusBadRequest, `{"root":"old","purge":true,"remove":["old/a.md"]}`: http.StatusBadRequest} {
		if w := post(edge, b); w.Code != want {
			t.Errorf("%s: %d %s, want %d", b, w.Code, w.Body, want)
		}
	}
	if w := post(tokens[domain.ClassAgent], `{"root":"old","purge":true}`); w.Code != http.StatusForbidden || len(st.removed) != 0 {
		t.Errorf("agent token: %d, removed %v", w.Code, st.removed)
	}
	roots = domain.DocRoots{}
	if w := post(edge, `{"root":"notes","purge":true}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `{"docs":[],"removed":1}`) || !slices.Equal(st.removed, []string{"notes/a.md"}) {
		t.Errorf("purge: %d %s, removed %v", w.Code, w.Body, st.removed)
	}
	if w := post(edge, `{"root":"notes"}`); w.Code != http.StatusForbidden {
		t.Errorf("a root dropped from the live file still answers: %d", w.Code)
	}
}

// rootsFile is a live allowlist.
type rootsFile struct{ m *domain.DocRoots }

func (r rootsFile) Get() domain.DocRoots { return *r.m }
