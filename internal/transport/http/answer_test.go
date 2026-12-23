package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

type heard []string

func (h *heard) ItemChanged(id, project string) { *h = append(*h, id+" "+project) }

func TestAnswerIsTheOwnersOnly(t *testing.T) {
	for who, want := range map[string]int{"owner": 200, "operator": 200, "agent": 403, "edge": 403, "nobody": 401} {
		svc, pages := &fakeItems{}, &heard{}
		b := newOwnerBrain(t, Deps{Items: svc, ItemNotify: pages})
		q := req{method: http.MethodPost, path: "/v1/items/DEMO-1/answer", ctype: "application/json", body: `{"answer":"Use DEMO","question":7}`}
		switch who {
		case "owner":
			q.token = b.open(t)
		case "nobody":
		default:
			q.token = b.tokens[domain.Class(who)]
		}
		res := do(b, q)
		reached := strings.Join(svc.calls, "; ") == `answer DEMO-1 7 "Use DEMO"` && len(*pages) == 1
		if res.Code != want || reached != (want == 200) {
			t.Errorf("%s: %d %s, service %q, pages %q", who, res.Code, res.Body, svc.calls, *pages)
		}
		if want == 200 && (!strings.Contains(res.Body.String(), `"next":{"who":"nobody","text":"Nobody."}`) || !strings.Contains(res.Body.String(), `"events":[]`)) {
			t.Errorf("%s: the answer is not the item as a read gives it: %s", who, res.Body)
		}
	}
}

func TestAnswerRefusals(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrItemStale, 409, "stale_question"}, {domain.ErrItemConflict, 409, "conflict"}, {itemsvc.ErrSecret, 422, "secret_detected"},
		{domain.ErrItemInvalid, 422, "invalid_item"}, {domain.ErrItemNotFound, 404, "not_found"},
	} {
		b := newOwnerBrain(t, Deps{Items: &fakeItems{err: fmt.Errorf("%w: x", c.err)}})
		res := do(b, req{method: http.MethodPost, path: "/v1/items/DEMO-1/answer", ctype: "application/json", body: `{"answer":"x","question":7}`, token: b.open(t)})
		if res.Code != c.status || !strings.Contains(res.Body.String(), `"`+c.code+`"`) {
			t.Errorf("%v: %d %s", c.err, res.Code, res.Body)
		}
	}
	b := newOwnerBrain(t, Deps{Items: &fakeItems{}})
	if res := do(b, req{method: http.MethodPost, path: "/v1/items/DEMO-1/answer", ctype: "application/json", body: `{"answer":"x","by":"agent"}`, token: b.open(t)}); res.Code != 400 {
		t.Errorf("a field nobody knows: %d %s", res.Code, res.Body)
	}
}

// The loop and a waiting session are known by the name of their own reads.
func TestWhoReadsTheBoardIsNoted(t *testing.T) {
	list, told := "/v1/items?project=demo-app", api.AnswersPath+"?project=demo-app&after=4"
	for _, c := range []struct{ path, client, who, want string }{
		{list, api.ClientLane, "agent", "here lane demo-app"},
		{list, "ultron-cli", "agent", ""},
		{list, api.ClientLane, "owner", ""},
		{"/v1/items", api.ClientLane, "agent", "here lane "},
		{told, api.ClientWait, "agent", "here session demo-app; told demo-app 4"},
		{told, "ultron-cli", "agent", "told demo-app 4"},
		{told, api.ClientWait, "owner", "told demo-app 4"},
	} {
		svc := &fakeItems{}
		b := newOwnerBrain(t, Deps{Items: svc})
		q := req{path: c.path, headers: map[string]string{ClientHeader: c.client}}
		if c.who == "owner" {
			q.token = b.open(t)
		} else {
			q.token = b.tokens[domain.Class(c.who)]
		}
		if res := do(b, q); res.Code != 200 || strings.Join(svc.calls, "; ") != c.want {
			t.Errorf("%s as %s %s: %d, %q, want %q", c.path, c.who, c.client, res.Code, svc.calls, c.want)
		}
	}
	b := newOwnerBrain(t, Deps{Items: &fakeItems{}})
	for _, bad := range []string{"", "?project=all%20x", "?project=demo-app&after=-1", "?project=demo-app&after=x"} {
		if res := do(b, req{path: api.AnswersPath + bad, token: b.tokens[domain.ClassAgent]}); res.Code != 400 {
			t.Errorf("%q: %d", bad, res.Code)
		}
	}
}
