package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

type fakeIdeas struct {
	calls   int
	channel string
	plan    itemsvc.Plan
	err     error
}

func (f *fakeIdeas) Suggest(_ context.Context, channel, project, text string) (domain.Item, error) {
	f.calls++
	f.channel = channel
	return domain.Item{ID: "DEMO-1", Project: project, Context: text}, f.err
}

func (f *fakeIdeas) PlanIdea(_ context.Context, id string, p itemsvc.Plan) (domain.Item, []domain.Item, error) {
	f.calls++
	f.plan = p
	return domain.Item{ID: id, State: domain.ItemWatching}, []domain.Item{{ID: "DEMO-2"}}, f.err
}

func (f *fakeIdeas) View(context.Context, string) (domain.ItemView, error) {
	return domain.ItemView{Item: domain.Item{ID: "DEMO-1", Kind: domain.ItemIdea, State: domain.ItemReady}}, nil
}

func ideaRouter(t *testing.T, f *fakeIdeas) func(c domain.Class, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	ideaRoutes(mux, f, nil, 0)
	return func(c domain.Class, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyClass, c)))
		return w
	}
}

func TestIdeaRouteClassTable(t *testing.T) {
	const idea, cards = `{"project":"demo-app","text":"a week on the home page"}`, `{"claim_gen":2,"class":"small","check":"check","cards":[{"title":"t","goal":"g","accept":"a"}]}`
	for _, c := range []struct {
		class domain.Class
		path  string
		body  string
		want  int
	}{
		{domain.ClassOperator, api.IdeasPath, idea, 201},
		{domain.ClassAgent, api.IdeasPath, idea, 403},
		{domain.ClassEdge, api.IdeasPath, idea, 403},
		{domain.ClassEdge, api.IdeasPath + "/DEMO-1/cards", cards, 201},
		{domain.ClassAgent, api.IdeasPath + "/DEMO-1/cards", cards, 403},
		{domain.ClassOperator, api.IdeasPath, `{"project":"demo-app","text":"x","class":"small"}`, 400},
		{domain.ClassEdge, api.IdeasPath + "/DEMO-1/cards", `{"claim_gen":2,"approve":true}`, 400},
	} {
		f := &fakeIdeas{}
		w := ideaRouter(t, f)(c.class, c.path, c.body)
		if w.Code != c.want || (f.calls > 0) != (c.want == 201) {
			t.Errorf("%s POST %s %.40s = %d after %d calls, want %d: %s", c.class, c.path, c.body, w.Code, f.calls, c.want, w.Body)
		}
	}
	f := &fakeIdeas{}
	w := ideaRouter(t, f)(domain.ClassOperator, api.IdeasPath, idea)
	var it api.Item
	if err := json.Unmarshal(w.Body.Bytes(), &it); err != nil || it.Kind != "idea" || it.State != "ready" || it.Progress == nil || f.channel != "web" {
		t.Errorf("item = %+v by %q, %v", it, f.channel, err)
	}
}

func TestIdeaErrors(t *testing.T) {
	for want, err := range map[string]error{"secret_detected": itemsvc.ErrSecret, "invalid_item": domain.ErrItemInvalid, "conflict": domain.ErrItemConflict} {
		w := ideaRouter(t, &fakeIdeas{err: fmt.Errorf("%w: x", err)})(domain.ClassOperator, api.IdeasPath, `{"project":"demo-app","text":"x"}`)
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%v = %d %s", err, w.Code, w.Body)
		}
	}
}
