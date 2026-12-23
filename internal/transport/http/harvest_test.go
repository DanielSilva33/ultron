package httpapi

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/memory"
)

// The edge's switch is the edge's: with the brain's own off, the edge token
// gets no answer and the journal is not even opened.
func TestHarvestRoutesAreOffByDefault(t *testing.T) {
	dir := t.TempDir()
	h, tokens := memoryRouter(t, &memory.Service{Dir: dir})
	row := `{"kind":"fact","title":"T","body":"The worker restarts at night.","quote":"","replaces":""}`
	for _, r := range []req{
		{path: api.HarvestPath + "?project=demo-app"},
		{method: http.MethodPost, path: api.HarvestPath, ctype: "application/json",
			body: `{"batch":"0123456789ab","project":"demo-app","session":"s-1","said":["hello"],"rows":[` + row + `]}`},
	} {
		r.token = tokens[domain.ClassEdge]
		if w := do(h, r); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"harvest_off"`) {
			t.Errorf("%s: %d %s", r.method, w.Code, w.Body)
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the journal was touched: %v, %v", left, err)
	}
}

// The first path belongs to a brain that gave some rows trust: an edge that
// still sends there wants that, and an edge of today never does.
func TestTheFirstHarvestPathIsGone(t *testing.T) {
	h, tokens := memoryRouter(t, &fakeMemory{})
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if w := do(h, req{method: method, path: "/v1/memory/harvest", token: tokens[domain.ClassEdge], ctype: "application/json", body: `{}`}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", method, w.Code, w.Body)
		}
	}
}

// Only the edge harvests and only the operator undoes; the list is a read.
func TestHarvestRoutesHoldTheirClass(t *testing.T) {
	const batch = "0123456789ab"
	for _, c := range []struct {
		method, path, body string
		allowed            domain.Class
		call               string
	}{
		{http.MethodGet, api.HarvestPath + "?project=demo-app", "", domain.ClassEdge, "harvest_state demo-app:edge"},
		{http.MethodPost, api.HarvestPath, `{"batch":"` + batch + `"}`, domain.ClassEdge, "harvest " + batch + ":edge"},
		{http.MethodPost, api.HarvestBatchesPath + "/" + batch + "/undo", `{}`, domain.ClassOperator, "undo " + batch + ":operator"},
	} {
		svc := &fakeMemory{}
		h, tokens := memoryRouter(t, svc)
		for _, class := range domain.Classes {
			r := req{method: c.method, path: c.path, token: tokens[class], body: c.body}
			if c.method == http.MethodPost {
				r.ctype = "application/json"
			}
			want := http.StatusForbidden
			if class == c.allowed {
				want = http.StatusOK
			}
			if w := do(h, r); w.Code != want {
				t.Errorf("%s %s %s: %d %s, want %d", class, c.method, c.path, w.Code, w.Body, want)
			}
		}
		if got := strings.Join(svc.calls, " "); got != c.call {
			t.Errorf("%s %s reached the service as %q, want %q", c.method, c.path, got, c.call)
		}
	}
	h, tokens := memoryRouter(t, &fakeMemory{})
	if w := do(h, req{path: api.HarvestBatchesPath, token: tokens[domain.ClassAgent]}); w.Code != http.StatusOK {
		t.Errorf("agent list: %d", w.Code)
	}
	if w := do(h, req{method: http.MethodPost, path: api.HarvestPath, token: tokens[domain.ClassEdge], ctype: "application/json", body: `{"tier":"operator"}`}); w.Code != http.StatusUnprocessableEntity && w.Code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", w.Code)
	}
}
