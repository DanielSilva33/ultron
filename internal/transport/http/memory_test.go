package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/memory"
)

// fakeMemory records who reached the service.
type fakeMemory struct {
	calls []string
	err   error
}

func (f *fakeMemory) hit(op string, by domain.Class) (api.MemoryResult, error) {
	f.calls = append(f.calls, op+":"+string(by))
	return api.MemoryResult{ID: "mem_01JFA0000000000000000000AA", Seq: 1}, f.err
}
func (f *fakeMemory) Remember(_ context.Context, by domain.Class, _ api.MemoryRequest) (api.MemoryResult, error) {
	return f.hit("remember", by)
}
func (f *fakeMemory) Supersede(_ context.Context, by domain.Class, id string, _ api.MemoryRequest) (api.MemoryResult, error) {
	return f.hit("supersede "+id, by)
}
func (f *fakeMemory) Forget(_ context.Context, by domain.Class, id, _ string) (api.MemoryResult, error) {
	return f.hit("forget "+id, by)
}
func (f *fakeMemory) Purge(_ context.Context, by domain.Class, id, _ string) (api.MemoryResult, error) {
	return f.hit("purge "+id, by)
}
func (f *fakeMemory) Replay(_ context.Context, by domain.Class, _ bool) (api.MemoryResult, error) {
	return f.hit("replay", by)
}
func (f *fakeMemory) Export(_ context.Context, by domain.Class) (api.MemoryResult, error) {
	return f.hit("export", by)
}
func (f *fakeMemory) Import(_ context.Context, by domain.Class) (api.MemoryResult, error) {
	return f.hit("import", by)
}
func (f *fakeMemory) Propose(_ context.Context, by domain.Class, _ api.ProposeRequest) (api.ProposeResult, error) {
	r, err := f.hit("propose", by)
	return api.ProposeResult{ID: r.ID, Seq: r.Seq}, err
}
func (f *fakeMemory) Flag(_ context.Context, by domain.Class, id string, _ api.FlagRequest) (api.ProposeResult, error) {
	r, err := f.hit("flag "+id, by)
	return api.ProposeResult{ID: r.ID, Seq: r.Seq}, err
}
func (f *fakeMemory) Inbox(_ context.Context, by domain.Class) (api.Inbox, error) {
	_, err := f.hit("inbox", by)
	return api.Inbox{Proposals: []api.InboxItem{{ID: memID, Origin: "agent"}}, Unattested: []api.InboxItem{}}, err
}
func (f *fakeMemory) Accept(_ context.Context, by domain.Class, id string, a api.MemoryAction) (api.MemoryResult, error) {
	return f.hit("accept "+id+" tier="+a.Tier+" supersedes="+a.Supersedes, by)
}
func (f *fakeMemory) Reject(_ context.Context, by domain.Class, id, reason string) (api.MemoryResult, error) {
	return f.hit("reject "+id+" reason="+reason, by)
}
func (f *fakeMemory) Merge(_ context.Context, by domain.Class, id, into string) (api.MemoryResult, error) {
	return f.hit("merge "+id+" into="+into, by)
}
func (f *fakeMemory) HarvestState(_ context.Context, by domain.Class, project string) (api.HarvestState, error) {
	_, err := f.hit("harvest_state "+project, by)
	return api.HarvestState{}, err
}
func (f *fakeMemory) Harvest(_ context.Context, by domain.Class, req api.HarvestRequest) (api.HarvestResult, error) {
	_, err := f.hit("harvest "+req.Batch, by)
	return api.HarvestResult{Batch: req.Batch}, err
}
func (f *fakeMemory) Batches(context.Context) (api.HarvestBatches, error) {
	return api.HarvestBatches{}, f.err
}
func (f *fakeMemory) UndoBatch(_ context.Context, by domain.Class, batch string) (api.HarvestUndo, error) {
	_, err := f.hit("undo "+batch, by)
	return api.HarvestUndo{Batch: batch}, err
}
func (f *fakeMemory) Verify(context.Context) api.MemoryVerify { return api.MemoryVerify{State: "ok"} }

func (f *fakeMemory) Status(context.Context) api.MemoryStatus {
	f.calls = append(f.calls, "status")
	return api.MemoryStatus{State: "ok"}
}

func memoryRouter(t *testing.T, svc MemoryService) (http.Handler, map[domain.Class]string) {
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
	return NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Memory: svc}), tokens
}

const memID = "mem_01JFA0000000000000000000AA"

var memoryWrites = []string{api.MemoryPath, api.MemoryPath + "/" + memID + "/supersede", api.MemoryPath + "/" + memID + "/forget",
	api.MemoryPath + "/" + memID + "/purge", api.MemoryReplayPath, api.MemoryExportPath, api.MemoryImportPath}

// ULT-22a Accept (route half): an agent or edge token is refused on every
// memory write and never reaches the service; the operator's reaches it with
// its class.
func TestMemoryWritesNeedTheOperatorClass(t *testing.T) {
	svc := &fakeMemory{}
	h, tokens := memoryRouter(t, svc)
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassEdge} {
		for _, path := range memoryWrites {
			w := do(h, req{method: http.MethodPost, path: path, token: tokens[c], ctype: "application/json", body: `{"body":"x"}`})
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "lacks curate") {
				t.Errorf("%s POST %s: %d %s", c, path, w.Code, w.Body)
			}
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a refused token reached the service: %v", svc.calls)
	}
	for _, path := range memoryWrites {
		if w := do(h, req{method: http.MethodPost, path: path, token: tokens[domain.ClassOperator], ctype: "application/json", body: `{}`}); w.Code != http.StatusOK {
			t.Errorf("operator POST %s: %d %s", path, w.Code, w.Body)
		}
	}
	want := "remember:operator supersede " + memID + ":operator forget " + memID + ":operator purge " + memID +
		":operator replay:operator export:operator import:operator"
	if got := strings.Join(svc.calls, " "); got != want {
		t.Fatalf("anchor: operator calls\n got %s\nwant %s", got, want)
	}
	if w := do(h, req{path: api.MemoryStatusPath, token: tokens[domain.ClassAgent]}); w.Code != http.StatusOK {
		t.Errorf("agent status: %d", w.Code)
	}
	if w := do(h, req{path: api.MemoryStatusPath, token: tokens[domain.ClassEdge]}); w.Code != http.StatusForbidden {
		t.Errorf("edge status: %d", w.Code)
	}
	if w := do(h, req{path: api.MemoryVerifyPath, token: tokens[domain.ClassAgent]}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"ok"`) {
		t.Errorf("agent verify: %d %s", w.Code, w.Body)
	}
	for _, tok := range []string{tokens[domain.ClassEdge], ""} {
		if w := do(h, req{path: api.MemoryVerifyPath, token: tok}); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
			t.Errorf("verify without the read capability: %d", w.Code)
		}
	}
}

// ULT-22b2a: the inbox and its verbs are the curating class's. An agent or
// edge token gets 403 before the service on the list and on every verb, a
// proposer-style body (origin, attested, scope) is refused, and the operator's
// fields reach the service unchanged.
func TestInboxRoutesNeedTheOperatorClass(t *testing.T) {
	svc := &fakeMemory{}
	h, tokens := memoryRouter(t, svc)
	const other = "mem_01JFA0000000000000000000BB"
	verbs := []struct{ path, body, call string }{
		{api.MemoryPath + "/" + memID + "/accept", `{"tier":"curated"}`, "accept " + memID + " tier=curated supersedes=:operator"},
		{api.MemoryPath + "/" + memID + "/accept", `{"supersedes":"` + other + `"}`, "accept " + memID + " tier= supersedes=" + other + ":operator"},
		{api.MemoryPath + "/" + memID + "/reject", `{"reason":"stale"}`, "reject " + memID + " reason=stale:operator"},
		{api.MemoryPath + "/" + memID + "/merge", `{"into":"` + other + `"}`, "merge " + memID + " into=" + other + ":operator"},
	}
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassEdge} {
		if w := do(h, req{path: api.MemoryInboxPath, token: tokens[c]}); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "lacks curate") {
			t.Errorf("%s GET inbox: %d %s", c, w.Code, w.Body)
		}
		for _, v := range verbs {
			w := do(h, req{method: http.MethodPost, path: v.path, token: tokens[c], ctype: "application/json", body: v.body})
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "lacks curate") {
				t.Errorf("%s POST %s: %d %s", c, v.path, w.Code, w.Body)
			}
		}
	}
	op := tokens[domain.ClassOperator]
	for _, body := range []string{`{"attested":true}`, `{"origin":"operator"}`, `{"scope":"global"}`, `{"tier":"curated"} {}`} {
		if w := do(h, req{method: http.MethodPost, path: verbs[0].path, token: op, ctype: "application/json", body: body}); w.Code != http.StatusBadRequest {
			t.Errorf("accept body %s: %d, want 400", body, w.Code)
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a refused request reached the service: %v", svc.calls)
	}
	w := do(h, req{path: api.MemoryInboxPath, token: op})
	var in api.Inbox
	if err := json.Unmarshal(w.Body.Bytes(), &in); w.Code != http.StatusOK || err != nil || len(in.Proposals) != 1 || in.Proposals[0].ID != memID {
		t.Fatalf("operator GET inbox: %d %s (%v)", w.Code, w.Body, err)
	}
	want := []string{"inbox:operator"}
	for _, v := range verbs {
		if w := do(h, req{method: http.MethodPost, path: v.path, token: op, ctype: "application/json", body: v.body}); w.Code != http.StatusOK {
			t.Errorf("operator POST %s: %d %s", v.path, w.Code, w.Body)
		}
		want = append(want, v.call)
	}
	if got := strings.Join(svc.calls, " | "); got != strings.Join(want, " | ") {
		t.Fatalf("anchor: operator calls\n got %s\nwant %s", got, strings.Join(want, " | "))
	}
	svc.err = memory.ErrConflict
	if w := do(h, req{method: http.MethodPost, path: verbs[0].path, token: op, ctype: "application/json", body: `{}`}); w.Code != http.StatusConflict {
		t.Errorf("a claimed link not named: %d, want 409", w.Code)
	}
}

func TestMemoryErrorsAndBodies(t *testing.T) {
	svc := &fakeMemory{}
	h, tokens := memoryRouter(t, svc)
	post := func(body string) int {
		return do(h, req{method: http.MethodPost, path: api.MemoryPath, token: tokens[domain.ClassOperator], ctype: "application/json", body: body}).Code
	}
	for body, want := range map[string]int{`{"origin":"operator","body":"x"}`: 400, `{"attested":true}`: 400, `{"body":"x"} {}`: 400, `[]`: 400} {
		if got := post(body); got != want {
			t.Errorf("body %s: %d, want %d", body, got, want)
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a bad body reached the service: %v", svc.calls)
	}
	for err, want := range map[error]int{memory.ErrForbidden: 403, memory.ErrSecret: 422, domain.ErrInvalidMemory: 400,
		memory.ErrNotFound: 404, memory.ErrConflict: 409, memory.ErrPending: 503, memory.ErrUnavailable: 503, io.ErrUnexpectedEOF: 500} {
		svc.err = err
		if got := post(`{"body":"x"}`); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

// ULT-22b1: propose and flag take the propose capability (agent and
// operator, never edge); a body naming origin, tier, status, attested or
// author is refused with code invalid before the service; a refusal carries
// its reason as the error code.
func TestProposeRoutesAndRefusals(t *testing.T) {
	svc := &fakeMemory{}
	h, tokens := memoryRouter(t, svc)
	paths := []string{api.MemoryProposePath, api.MemoryPath + "/" + memID + "/flag"}
	post := func(c domain.Class, path, body string) *httptest.ResponseRecorder {
		return do(h, req{method: http.MethodPost, path: path, token: tokens[c], ctype: "application/json", body: body})
	}
	for _, path := range paths {
		if w := post(domain.ClassEdge, path, `{}`); w.Code != http.StatusForbidden {
			t.Errorf("edge POST %s: %d", path, w.Code)
		}
		for _, field := range []string{`"origin":"operator"`, `"tier":"curated"`, `"status":"active"`, `"attested":true`,
			`"author_principal":"class:operator"`, `"source_ref":"a@` + strings.Repeat("ab", 32) + `"`, `"anchor_hash":"` + strings.Repeat("ab", 32) + `"`} {
			w := post(domain.ClassAgent, path, `{"reason":"stale",`+field+`}`)
			if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"code":"invalid"`) {
				t.Errorf("POST %s with %s: %d %s", path, field, w.Code, w.Body)
			}
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a refused call reached the service: %v", svc.calls)
	}
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		for _, path := range paths {
			if w := post(c, path, `{}`); w.Code != http.StatusOK {
				t.Errorf("%s POST %s: %d %s", c, path, w.Code, w.Body)
			}
		}
	}
	if got, want := strings.Join(svc.calls, " "), "propose:agent flag "+memID+":agent propose:operator flag "+memID+":operator"; got != want {
		t.Fatalf("anchor: calls\n got %s\nwant %s", got, want)
	}
	for reason, want := range map[string]int{domain.ReasonNonEnglish: 422, domain.ReasonRateLimited: 429, domain.ReasonSecret: 422} {
		svc.err = &memory.Refusal{Reason: reason, Message: "m"}
		w := post(domain.ClassAgent, api.MemoryProposePath, `{}`)
		if w.Code != want || !strings.Contains(w.Body.String(), `"code":"`+reason+`"`) {
			t.Errorf("%s: %d %s", reason, w.Code, w.Body)
		}
	}
}
