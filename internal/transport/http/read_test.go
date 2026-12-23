package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/read"
)

type fakeReader struct {
	runsQ  read.RunQuery
	window int
	err    error
	next   string
}

func (f *fakeReader) Projects(context.Context, int) ([]api.ProjectSummary, error) {
	return []api.ProjectSummary{}, f.err
}
func (f *fakeReader) Project(context.Context, string) (api.ProjectDetail, error) {
	return api.ProjectDetail{}, f.err
}
func (f *fakeReader) Runs(_ context.Context, q read.RunQuery) ([]api.AgentRun, string, error) {
	f.runsQ = q
	return []api.AgentRun{}, f.next, f.err
}
func (f *fakeReader) Limits(context.Context) (api.Limits, error) {
	return api.Limits{Meters: []api.LimitMeter{}}, f.err
}
func (f *fakeReader) Spend(context.Context) (api.SpendSummary, error) {
	return api.SpendSummary{}, f.err
}
func (f *fakeReader) Run(context.Context, string) (api.RunDetail, error) {
	return api.RunDetail{Events: []api.RunEvent{}}, f.err
}

func (f *fakeReader) MeterSteps(_ context.Context, windowMinutes int) (api.MeterSteps, error) {
	f.window = windowMinutes
	return api.MeterSteps{Steps: []api.MeterStep{}}, f.err
}

func (f *fakeReader) SessionUsage(context.Context, string) ([]api.UsageBucket, error) {
	return []api.UsageBucket{}, f.err
}

func readRouter(t *testing.T, r Reader, s Streamer, o StreamOptions) (http.Handler, map[domain.Class]string) {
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
	return NewRouter(Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: a, DB: fakePinger{},
		AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host},
		Read: r, Stream: s, StreamOptions: o, Items: &fakeItems{},
	}), tokens
}

var readPaths = []string{"/v1/projects", "/v1/projects/demo-app", "/v1/runs", "/v1/runs?live=1", "/v1/runs/agent-1", "/v1/limits", "/v1/spend", "/v1/sessions/s-1/usage", "/v1/meter/steps", "/v1/meter/steps?window=10080"}

// Read routes need the read capability: an edge token is ingest-only.
func TestReadRoutesNeedReadCapability(t *testing.T) {
	h, tokens := readRouter(t, &fakeReader{}, nil, StreamOptions{})
	for _, p := range readPaths {
		if w := do(h, req{path: p, token: tokens[domain.ClassEdge]}); w.Code != http.StatusForbidden {
			t.Errorf("edge %s: %d", p, w.Code)
		}
		if w := do(h, req{path: p}); w.Code != http.StatusUnauthorized {
			t.Errorf("no token %s: %d", p, w.Code)
		}
		for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
			if w := do(h, req{path: p, token: tokens[c]}); w.Code != http.StatusOK {
				t.Errorf("%s %s: %d %s", c, p, w.Code, w.Body)
			}
		}
	}
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e errorBody
	if err := json.Unmarshal(body, &e); err != nil || e.RequestID == "" {
		t.Fatalf("not the error envelope: %s", body)
	}
	return e.Error.Code
}

func TestRunsQueryIsStrict(t *testing.T) {
	f := &fakeReader{}
	h, tokens := readRouter(t, f, nil, StreamOptions{})
	tok := tokens[domain.ClassAgent]
	for _, p := range []string{
		"/v1/runs?limit=0", "/v1/runs?limit=-1", "/v1/runs?limit=abc", "/v1/runs?live=2", "/v1/runs?live=true", "/v1/runs?stale=yes",
		"/v1/runs?project=a&project=b", "/v1/runs?token=x", "/v1/runs?%zz", "/v1/projects?status=done",
		"/v1/limits?x=1", "/v1/meter/steps?days=1", "/v1/meter/steps?window=60", "/v1/sessions/s-1/usage?model=x",
	} {
		w := do(h, req{path: p, token: tok})
		if w.Code != http.StatusBadRequest || errorCode(t, w.Body.Bytes()) != "invalid_query" {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	w := do(h, req{path: "/v1/runs?project=demo-app&session=s-1&status=done&model=opus&q=ult&live=1&limit=5&cursor=abc", token: tok})
	want := read.RunQuery{Project: "demo-app", Session: "s-1", Status: "done", Model: "opus", Q: "ult", Cursor: "abc", Live: true, Limit: 5}
	if w.Code != http.StatusOK || f.runsQ != want {
		t.Errorf("forwarded %+v (%d)", f.runsQ, w.Code)
	}
	if w := do(h, req{path: "/v1/runs?stale=1", token: tok}); w.Code != http.StatusOK || !f.runsQ.Stale || f.runsQ.Live {
		t.Errorf("stale forwarded %+v (%d)", f.runsQ, w.Code)
	}
}

func TestReadErrorsAndShapes(t *testing.T) {
	f := &fakeReader{}
	h, tokens := readRouter(t, f, nil, StreamOptions{})
	tok := tokens[domain.ClassAgent]
	if w := do(h, req{path: "/v1/projects", token: tok}); w.Body.String() != "{\"projects\":[]}\n" {
		t.Errorf("projects envelope (ULT-06 shape): %s", w.Body)
	}
	if w := do(h, req{path: "/v1/runs", token: tok}); w.Body.String() != "[]\n" || w.Header().Get(NextCursorHeader) != "" {
		t.Errorf("runs body: %s", w.Body)
	}
	f.next = "c1"
	if w := do(h, req{path: "/v1/runs", token: tok}); w.Header().Get(NextCursorHeader) != "c1" {
		t.Errorf("next cursor header missing")
	}
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		read.ErrInvalid:          {400, "invalid_query"},
		read.ErrNotFound:         {404, "not_found"},
		errors.New("db is down"): {500, "internal"},
	} {
		f.err = err
		w := do(h, req{path: "/v1/projects/demo-app", token: tok})
		if w.Code != want.status || errorCode(t, w.Body.Bytes()) != want.code {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
}

// Both flags invalid: the 400 names live every time, not a random one.
func TestRunsFlagErrorIsDeterministic(t *testing.T) {
	h, tokens := readRouter(t, &fakeReader{}, nil, StreamOptions{})
	for range 32 {
		w := do(h, req{path: "/v1/runs?stale=yes&live=2", token: tokens[domain.ClassAgent]})
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Error.Message != "live must be 0 or 1" {
			t.Fatalf("message %q %v", e.Error.Message, err)
		}
	}
}

func TestMeterStepsWindow(t *testing.T) {
	for q, want := range map[string]int{"": 300, "?window=300": 300, "?window=10080": 10080} {
		f := &fakeReader{}
		getMeterSteps(f)(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, api.MeterStepsPath+q, nil))
		if f.window != want {
			t.Errorf("%q read window %d, want %d", q, f.window, want)
		}
	}
}
