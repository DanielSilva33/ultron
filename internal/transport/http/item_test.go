package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// fakeItems records who the route said was acting.
type fakeItems struct {
	page  domain.ItemPage
	view  *domain.ItemView // nil: an epic in the backlog
	check domain.ItemCheck
	calls []string
	err   error
	evs   []domain.ItemEvent
	// between runs after the first read of an item, of its row or its journal
	between func()
	hold    chan struct{} // Check says it began, then waits for this
	began   chan struct{}
}

func (f *fakeItems) Create(_ context.Context, by domain.Principal, channel string, op domain.ItemOp, id string, d domain.ItemData) (domain.Item, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s kind=%s", by, channel, op, d.Kind))
	return domain.Item{ID: "DEMO-1"}, true, f.err
}

func (f *fakeItems) Apply(_ context.Context, by domain.Principal, channel, id string, op domain.ItemOp, _ domain.ItemData) (domain.Item, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s %s", by, channel, op, id))
	return domain.Item{ID: id}, f.err
}

func (f *fakeItems) Board(context.Context, domain.ItemFilter) (domain.ItemPage, error) {
	return f.page, f.err
}

func (f *fakeItems) View(_ context.Context, id string) (domain.ItemView, error) {
	if f.view != nil {
		v := *f.view
		if f.between != nil {
			f.between()
		}
		return v, nil
	}
	return domain.ItemView{Item: domain.Item{ID: id, Kind: domain.ItemEpic, State: domain.ItemBacklog}}, nil
}

func (f *fakeItems) Check(context.Context) (domain.ItemCheck, error) {
	if f.hold != nil {
		f.began <- struct{}{}
		<-f.hold
	}
	return f.check, f.err
}

func (f *fakeItems) Answer(_ context.Context, id string, question int64, text string) (domain.Item, error) {
	f.calls = append(f.calls, fmt.Sprintf("answer %s %d %q", id, question, text))
	return domain.Item{ID: id}, f.err
}

func (f *fakeItems) Next(context.Context, domain.Item) (domain.ItemNext, error) {
	return domain.ItemNext{Who: domain.NextNobody, Text: "Nobody."}, nil
}

func (f *fakeItems) Told(_ context.Context, project string, after int64) ([]domain.ItemTold, int64, error) {
	f.calls = append(f.calls, fmt.Sprintf("told %s %d", project, after))
	return []domain.ItemTold{{Seq: 8, ItemID: "DEMO-1", Kind: "answer", Text: "DEMO"}}, 9, f.err
}

func (f *fakeItems) Here(who, project string) { f.calls = append(f.calls, "here "+who+" "+project) }

func (f *fakeItems) Events(context.Context, string) ([]domain.ItemEvent, error) {
	evs := slices.Clone(f.evs)
	if f.between != nil {
		f.between()
	}
	return evs, nil
}

func itemRouter(t *testing.T, svc ItemService, logw ...io.Writer) (http.Handler, map[domain.Class]string) {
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
	return NewRouter(Deps{Log: slog.New(slog.NewJSONHandler(io.MultiWriter(logw...), nil)), Auth: a, DB: fakePinger{}, AllowedHosts: []string{host}, AllowedOrigins: []string{"http://" + host}, Items: svc, ItemLease: 2 * time.Hour}), tokens
}

// Every route x every class: the status, and for a write the principal the
// service was called with. The principal is the token's class; the brain's
// moves have no route.
func TestItemRoutesPrincipalTable(t *testing.T) {
	type want struct {
		status int
		call   string // "" when the service must not be reached
	}
	post := func(path string) req { return req{method: http.MethodPost, path: path} }
	no := want{http.StatusForbidden, ""}
	routes := []struct {
		q                     req
		edge, agent, operator want
	}{
		{req{path: "/v1/items/verify"}, no, want{200, ""}, want{200, ""}},
		{req{path: "/v1/board"}, no, want{200, ""}, want{200, ""}},
		{req{path: "/v1/board?project=demo-app&limit=5"}, no, want{200, ""}, want{200, ""}},
		{req{path: "/v1/items?project=all&state=ready"}, no, want{200, ""}, want{200, ""}},
		{req{path: "/v1/items/DEMO-1"}, no, want{200, ""}, want{200, ""}},
		{post("/v1/items"), no, want{201, "agent api propose kind=task"}, want{201, "operator api propose kind=task"}},
	}
	for _, verb := range []string{"approve", "claim", "block", "unblock", "drop", "set", "grant", "revoke"} {
		routes = append(routes, struct {
			q                     req
			edge, agent, operator want
		}{post("/v1/items/DEMO-1/" + verb), no, want{200, "agent api " + verb + " DEMO-1"}, want{200, "operator api " + verb + " DEMO-1"}})
	}
	for _, verb := range []string{"ready", "review", "land", "watch", "done", "git", "add", "propose"} {
		routes = append(routes, struct {
			q                     req
			edge, agent, operator want
		}{post("/v1/items/DEMO-1/" + verb), no, no, no})
	}
	for _, rt := range routes {
		for class, w := range map[domain.Class]want{domain.ClassEdge: rt.edge, domain.ClassAgent: rt.agent, domain.ClassOperator: rt.operator} {
			svc := &fakeItems{}
			h, tokens := itemRouter(t, svc)
			q := rt.q
			q.token = tokens[class]
			res := do(h, q)
			got := strings.Join(svc.calls, "; ")
			if res.Code != w.status || got != w.call {
				t.Errorf("%s %s as %s: %d, service %q; want %d, %q (%s)", q.method, q.path, class, res.Code, got, w.status, w.call, res.Body)
			}
		}
	}
}

// A list row says who works on it; TestItemErrorsAndShape holds the nulls.
func TestItemCarriesItsRun(t *testing.T) {
	h, tokens := itemRouter(t, &fakeItems{page: domain.ItemPage{Items: []domain.ItemView{
		{Item: domain.Item{ID: "DEMO-1"}, Agent: "backend-dev", RunID: "run-1", Tokens: 42}}}})
	res := do(h, req{path: "/v1/items", token: tokens[domain.ClassAgent]})
	if want := `"agent":"backend-dev","tokens":42,"run_id":"run-1"`; !strings.Contains(res.Body.String(), want) {
		t.Errorf("%d %s; want %s", res.Code, res.Body, want)
	}
}

// The lane plans its sessions by the end of a claim, and only the brain knows
// how long one holds.
func TestItemSaysWhenItsClaimEnds(t *testing.T) {
	at := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	for state, want := range map[domain.ItemState]string{domain.ItemRunning: `"lease_until":"2026-12-22T18:00:00Z"`, domain.ItemReady: `"lease_until":null`, domain.ItemReview: `"lease_until":null`} {
		v := domain.ItemView{Item: domain.Item{ID: "DEMO-1", State: state, UpdatedAt: at}}
		h, tokens := itemRouter(t, &fakeItems{page: domain.ItemPage{Items: []domain.ItemView{v}}, view: &v})
		for _, path := range []string{"/v1/items", "/v1/items/DEMO-1"} {
			if res := do(h, req{path: path, token: tokens[domain.ClassAgent]}); !strings.Contains(res.Body.String(), want) {
				t.Errorf("%s of a %s item: %d %s; want %s", path, state, res.Code, res.Body, want)
			}
		}
		if got := itemOf(v, 0).LeaseUntil; got != nil {
			t.Errorf("%s with leases off: %v", state, got)
		}
	}
}

// Nothing a caller sends names the principal: a body field is refused, a
// header is ignored and a query parameter is refused.
func TestItemPrincipalIsTheTokenClass(t *testing.T) {
	for name, c := range map[string]struct {
		q      req
		status int
		call   string
	}{
		"body by":       {req{path: "/v1/items/DEMO-1/approve", body: `{"by":"operator"}`}, 400, ""},
		"body class":    {req{path: "/v1/items", body: `{"title":"t","principal":"operator"}`}, 400, ""},
		"body channel":  {req{path: "/v1/items/DEMO-1/approve", body: `{"channel":"code"}`}, 400, ""},
		"query by":      {req{path: "/v1/items/DEMO-1/approve?by=operator"}, 400, ""},
		"query on post": {req{path: "/v1/items?principal=brain"}, 400, ""},
		"header": {req{path: "/v1/items/DEMO-1/approve", headers: map[string]string{"X-Ultron-Principal": "operator", "X-Ultron-Class": "operator"}},
			200, "agent api approve DEMO-1"},
		"positive anchor": {req{path: "/v1/items", body: `{"op":"add","kind":"epic","title":"t","project":"demo-app"}`}, 201, "agent api add kind=epic"},
	} {
		svc := &fakeItems{}
		h, tokens := itemRouter(t, svc)
		c.q.method, c.q.token = http.MethodPost, tokens[domain.ClassAgent]
		if c.q.body != "" {
			c.q.ctype = "application/json"
		}
		res := do(h, c.q)
		if got := strings.Join(svc.calls, "; "); res.Code != c.status || got != c.call {
			t.Errorf("%s: %d, service %q; want %d, %q (%s)", name, res.Code, got, c.status, c.call, res.Body)
		}
	}
}

func TestItemErrorsAndShape(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"forbidden": {fmt.Errorf("%w: approve is not the agent's to do", domain.ErrItemForbidden), 403, "forbidden"},
		"conflict":  {fmt.Errorf("%w: claim lost", domain.ErrItemConflict), 409, "conflict"},
		"invalid":   {fmt.Errorf("%w: class", domain.ErrItemInvalid), 422, "invalid_item"},
		"not found": {fmt.Errorf("%w: DEMO-1", domain.ErrItemNotFound), 404, "not_found"},
		"secret":    {fmt.Errorf("%w: goal", itemsvc.ErrSecret), 422, "secret_detected"},
		"quota":     {fmt.Errorf("%w: this run", domain.ErrItemQuota), 429, "rate_limited"},
		"busy":      {fmt.Errorf("%w: another write", domain.ErrItemBusy), 503, "busy"},
		"drift":     {itemsvc.ErrDrift, 500, "internal"},
	} {
		h, tokens := itemRouter(t, &fakeItems{err: c.err})
		res := do(h, req{method: http.MethodPost, path: "/v1/items/DEMO-1/approve", token: tokens[domain.ClassOperator]})
		if res.Code != c.status || !strings.Contains(res.Body.String(), `"code":"`+c.code+`"`) {
			t.Errorf("%s: %d %s; want %d %s", name, res.Code, res.Body, c.status, c.code)
		}
	}
	h, tokens := itemRouter(t, &fakeItems{})
	res := do(h, req{path: "/v1/items/DEMO-E", token: tokens[domain.ClassAgent]})
	var got map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	// The board's first contract, lists that are never null, progress on an epic.
	for field, want := range map[string]string{"id": "DEMO-E", "column": "backlog", "state": "backlog", "agent": "<nil>", "tokens": "0", "run_id": "<nil>",
		"deps": "[]", "waiting_on": "[]", "dropped_deps": "[]", "body_omitted": "false", "touches": "[]", "checks": "[]", "questions": "[]", "events": "[]", "block": "<nil>", "progress": "map[done:0 total:0]"} {
		if v, ok := got[field]; !ok || fmt.Sprint(v) != want {
			t.Errorf("%s: %v (present %v); want %s", field, v, ok, want)
		}
	}
	if res := do(h, req{path: "/v1/board", token: tokens[domain.ClassAgent]}); strings.TrimSpace(res.Body.String()) != "[]" {
		t.Errorf("an empty board: %s; want []", res.Body)
	}
}

// A change between the two reads of an item: its journal must not name one
// that its text does not have, or a reader takes the old text for the new.
func TestItemJournalIsNoNewerThanItsText(t *testing.T) {
	f := &fakeItems{view: &domain.ItemView{Item: domain.Item{ID: "DEMO-1", Title: "old"}}}
	f.between = func() {
		f.between = nil
		f.view = &domain.ItemView{Item: domain.Item{ID: "DEMO-1", Title: "new"}}
		f.evs = []domain.ItemEvent{{Seq: 1, Op: domain.OpSet}}
	}
	h, tokens := itemRouter(t, f)
	var got api.ItemDetail
	res := do(h, req{path: "/v1/items/DEMO-1", token: tokens[domain.ClassAgent]})
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || f.between != nil {
		t.Fatalf("%v, %s", err, res.Body)
	}
	if got.Title == "old" && len(got.Events) > 0 {
		t.Errorf("the old text under the new line of the journal: %s", res.Body)
	}
}

// An op the table does not know is the caller's text: it is refused and
// never reaches the log.
func TestItemUnknownOpIsNotLogged(t *testing.T) {
	const canary = "canary-op-text"
	var log strings.Builder
	h, tokens := itemRouter(t, &fakeItems{err: domain.ErrItemInvalid}, &log)
	post := func(path, body string) {
		do(h, req{method: http.MethodPost, path: path, token: tokens[domain.ClassAgent], ctype: "application/json", body: body})
	}
	post("/v1/items", `{"op":"propose"}`)
	if !strings.Contains(log.String(), `"item_op":"propose"`) {
		t.Fatalf("anchor: a known op is not logged: %s", log.String())
	}
	post("/v1/items", `{"op":"`+canary+`"}`)
	post("/v1/items/DEMO-1/"+canary, `{}`)
	if n := strings.Count(log.String(), `"item_op"`); n != 1 {
		t.Errorf("%d ops logged, want 1: %s", n, log.String())
	}
	if strings.Contains(log.String(), `"item_op":"`+canary) {
		t.Errorf("the log holds the caller's op: %s", log.String())
	}
}

// The list is a bare array: what it leaves out is in a header.
func TestItemListSaysItIsTruncated(t *testing.T) {
	for want, page := range map[string]domain.ItemPage{"": {}, "limit": {More: true}, "done": {MoreDone: true}, "limit,done": {More: true, MoreDone: true}} {
		h, tokens := itemRouter(t, &fakeItems{page: page})
		for _, path := range []string{"/v1/board", "/v1/items"} {
			if got := do(h, req{path: path, token: tokens[domain.ClassAgent]}).Header().Get("X-Ultron-Truncated"); got != want {
				t.Errorf("%s: truncated %q; want %q", path, got, want)
			}
		}
	}
}

// An id or a project no row can have never reaches the store: a NUL byte
// would be an encoding error there, not a miss.
func TestItemBadKeysStopAtTheRoute(t *testing.T) {
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/v1/items/%00", 404}, {http.MethodGet, "/v1/items/demo-1", 404}, {http.MethodPost, "/v1/items/%00/claim", 404},
		{http.MethodGet, "/v1/board?project=%00", 400}, {http.MethodGet, "/v1/items?project=Demo", 400},
		{http.MethodGet, "/v1/items/DEMO-1", 200}, {http.MethodPost, "/v1/items/DEMO-1/claim", 200}, {http.MethodGet, "/v1/items?project=all", 200},
	} {
		svc := &fakeItems{}
		h, tokens := itemRouter(t, svc)
		res := do(h, req{method: c.method, path: c.path, token: tokens[domain.ClassAgent]})
		if res.Code != c.status || c.status != 200 && len(svc.calls) > 0 {
			t.Errorf("%s %s: %d, service %v; want %d", c.method, c.path, res.Code, svc.calls, c.status)
		}
	}
}

// Each check holds the whole journal: a second one beside it is told to come
// back, and one after it runs, a failed one before it included.
func TestItemVerifyOneAtATime(t *testing.T) {
	svc := &fakeItems{hold: make(chan struct{}), began: make(chan struct{}, 9), err: errors.New("connection refused")}
	h, tokens := itemRouter(t, svc)
	get := func() *httptest.ResponseRecorder {
		return do(h, req{path: "/v1/items/verify", token: tokens[domain.ClassAgent]})
	}
	first := make(chan int, 1)
	go func() { first <- get().Code }()
	<-svc.began
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- get() }()
	select {
	case r := <-second:
		if r.Code != 503 || r.Header().Get("Retry-After") == "" || !strings.Contains(r.Body.String(), `"busy"`) {
			t.Errorf("a second check: %d %s", r.Code, r.Body)
		}
	case <-svc.began:
		t.Error("two checks ran at once")
	}
	close(svc.hold)
	if code := <-first; code != 500 {
		t.Errorf("the first check: %d", code)
	}
	svc.err = nil
	if r := get(); r.Code != 200 {
		t.Errorf("a check after it: %d %s", r.Code, r.Body)
	}
}

// The check answers with ids and counts, never with what a row or an event
// holds; a store that fails is an error, not a drift.
func TestItemVerifyRoute(t *testing.T) {
	many := make([]string, 25)
	for i := range many {
		many[i] = fmt.Sprintf("DEMO-%d", i+10)
	}
	drift := fmt.Errorf("%w: DEMO-2 (Title)", itemsvc.ErrDrift)
	for _, c := range []struct {
		name   string
		check  domain.ItemCheck
		err    error
		status int
		want   api.ItemVerify
	}{
		{"ok", domain.ItemCheck{Items: 3, Events: 9}, nil, 200, api.ItemVerify{State: "ok", Items: 3, Events: 9}},
		{"drift", domain.ItemCheck{Items: 3, Events: 9, Drifted: []string{"DEMO-2"}}, drift, 200,
			api.ItemVerify{State: "drift", Items: 3, Events: 9, Drifted: 1, IDs: []string{"DEMO-2"}}},
		{"refused event", domain.ItemCheck{Items: 3, Events: 9, Drifted: []string{"DEMO-2"}, StoppedAt: 7}, drift, 200,
			api.ItemVerify{State: "drift", Items: 3, Events: 9, Drifted: 1, IDs: []string{"DEMO-2"}, StoppedAt: 7}},
		{"many", domain.ItemCheck{Items: 30, Drifted: many}, drift, 200, api.ItemVerify{State: "drift", Items: 30, Drifted: 25, IDs: many[:20]}},
		{"no store", domain.ItemCheck{}, errors.New("connection refused"), 500, api.ItemVerify{}},
	} {
		h, tokens := itemRouter(t, &fakeItems{check: c.check, err: c.err})
		res := do(h, req{path: "/v1/items/verify", token: tokens[domain.ClassAgent]})
		var got api.ItemVerify
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != c.status || !reflect.DeepEqual(got, c.want) || strings.Contains(res.Body.String(), "Title") {
			t.Errorf("%s: %d %s, %v; want %d %+v", c.name, res.Code, res.Body, err, c.status, c.want)
		}
	}
}
