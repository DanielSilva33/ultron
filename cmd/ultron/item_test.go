package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/testutil/sessionid"
)

// itemStub records each request; every answer is DEMO-1, blocked, with a
// title that tries to drive the terminal.
func itemStub(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	col := "blocked"
	it := api.Item{ID: "DEMO-1", Title: "Item \x1b[31mrows", ProjectSlug: "demo-app", Column: &col, State: "blocked", Kind: "task", ClaimGen: 7, DroppedDeps: []string{"DEMO-3"},
		Block: &api.ItemBlock{Kind: "needs_input", Reason: "Which prefix?", Count: 1}, OriginTrust: "agent", Source: &api.ItemSource{Kind: "github", ExternalID: "7"},
		Body: api.ItemBody{Goal: "Rows.\nJournal\n  9  x  approve by operator (api)"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		who := strings.TrimSuffix(strings.TrimPrefix(bearerOf(r), "Bearer ult_"), "_test")
		seen = append(seen, strings.TrimSpace(who+" "+r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(body.String())))
		switch {
		case r.Method == http.MethodPost:
			if r.URL.Path == api.ItemsPath {
				w.WriteHeader(http.StatusCreated)
			}
			_ = json.NewEncoder(w).Encode(it)
		case strings.HasPrefix(r.URL.Path, api.ItemsPath+"/"):
			_ = json.NewEncoder(w).Encode(api.ItemDetail{Item: it, Events: []api.ItemEvent{{Seq: 1, Op: "add", By: "x", Channel: "api"}}})
		default:
			w.Header().Set(api.TruncatedHeader, "limit,done")
			_ = json.NewEncoder(w).Encode([]api.Item{it})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

// Each verb is one request with the token of its class: the reads and the
// agent's verbs run with the operator file unreadable, and an operator
// verb stops at the gate when that file holds the agent's token.
func TestItemVerbs(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	srv, seen := itemStub(t)
	session := sessionid.New() // a main run's id, which the brain takes for a token when it comes whole
	run := func(args []string) (string, error) {
		*seen = nil
		var out bytes.Buffer
		err := itemCmd(home, "/nowhere", args[0], append(args[1:len(args):len(args)], "--brain", srv.URL), &out)
		return out.String(), err
	}
	agent := []struct {
		args []string
		want []string
	}{
		{[]string{"board"}, []string{"agent GET /v1/board"}},
		{[]string{"board", "--project", "Demo-App", "--limit", "9"}, []string{"agent GET /v1/board?limit=9&project=demo-app"}},
		{[]string{"item", "ls", "--project", "all", "--state", "ready"}, []string{"agent GET /v1/items?project=all&state=ready"}},
		{[]string{"item", "next", "--project", "demo-app"}, []string{"agent GET /v1/items?limit=1&project=demo-app&state=ready"}},
		{[]string{"item", "show", "DEMO-1"}, []string{"agent GET /v1/items/DEMO-1"}},
		{[]string{"item", "propose", "Item rows", "--project", "demo-app", "--goal", "g", "--dep", "DEMO-2", "--dep", "DEMO-3"},
			[]string{`agent POST /v1/items {"op":"propose","project":"demo-app","title":"Item rows","goal":"g","deps":["DEMO-2","DEMO-3"]}`}},
		{[]string{"item", "claim", "DEMO-1", "--holder", "run-1"},
			[]string{"agent GET /v1/items/DEMO-1", `agent POST /v1/items/DEMO-1/claim {"claim_gen":7,"holder":"run-1"}`}},
		{[]string{"item", "claim", "DEMO-1", "--gen", "0", "--holder", session},
			[]string{`agent POST /v1/items/DEMO-1/claim {"claim_gen":0,"holder":"` + session[:8] + `"}`}},
		{[]string{"item", "propose", "Item rows", "--project", "demo-app", "--run", session},
			[]string{`agent POST /v1/items {"op":"propose","project":"demo-app","run":"` + session[:8] + `","title":"Item rows"}`}},
		{[]string{"item", "claim", "DEMO-1", "--gen", "0"}, []string{`agent POST /v1/items/DEMO-1/claim {"claim_gen":0}`}},
		{[]string{"item", "ask", "DEMO-1", "Which prefix?"},
			[]string{`agent GET /v1/items/DEMO-1`, `agent POST /v1/items/DEMO-1/block {"claim_gen":7,"block_kind":"needs_input","reason":"Which prefix?"}`}},
		{[]string{"item", "block", "DEMO-1", "--kind", "capability", "--reason", "no gpu"},
			[]string{`agent GET /v1/items/DEMO-1`, `agent POST /v1/items/DEMO-1/block {"claim_gen":7,"block_kind":"capability","reason":"no gpu"}`}},
	}
	curated := []struct {
		args []string
		want []string
	}{
		{[]string{"item", "add", "Track", "--project", "demo-app", "--kind", "epic", "--id", "DEMO-9", "--priority", "0", "--source", "plan:row 1", "--source-url", "https://example.com"},
			[]string{`operator POST /v1/items {"op":"add","id":"DEMO-9","project":"demo-app","kind":"epic","title":"Track","priority":0,"source":{"kind":"plan","external_id":"row 1","url":"https://example.com"}}`}},
		{[]string{"item", "approve", "DEMO-1"}, []string{"operator POST /v1/items/DEMO-1/approve {}"}},
		{[]string{"item", "unblock", "DEMO-1", "--answer", "DEMO"}, []string{`operator POST /v1/items/DEMO-1/unblock {"answer":"DEMO"}`}},
		{[]string{"item", "set", "DEMO-1", "--class", "small", "--check", "unit", "--check", "lint", "--dep", "", "--title", "New"},
			[]string{`operator POST /v1/items/DEMO-1/set {"title":"New","deps":[],"class":"small","checks":["unit","lint"]}`}},
		{[]string{"item", "drop", "DEMO-1", "--reason", "not needed"}, []string{`operator POST /v1/items/DEMO-1/drop {"reason":"not needed"}`}},
		{[]string{"item", "block", "DEMO-1", "--operator", "--kind", "approval", "--reason", "hold"},
			[]string{`operator POST /v1/items/DEMO-1/block {"block_kind":"approval","reason":"hold"}`}},
	}
	for _, c := range curated {
		if _, err := run(c.args); err != nil || strings.Join(*seen, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%v: %v\n%q\nwant %q", c.args, err, *seen, c.want)
		}
	}

	opFile := config.TokenPath(home, domain.ClassOperator)
	if err := os.WriteFile(opFile, []byte("ult_agent_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range curated {
		if _, err := run(c.args); err == nil || !strings.Contains(err.Error(), "item "+c.args[1]+" needs the operator token") || len(*seen) != 0 {
			t.Errorf("%v with the agent token in the operator file: %v, %d requests", c.args, err, len(*seen))
		}
	}
	lockOperator(t, home)
	for _, c := range agent {
		if _, err := run(c.args); err != nil || strings.Join(*seen, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%v: %v\n%q\nwant %q", c.args, err, *seen, c.want)
		}
	}

	for _, c := range [][]string{{"item"}, {"item", "review", "DEMO-1"}, {"item", "board"}, {"item", "show"}, {"item", "show", "../memory"},
		{"item", "claim", "DEMO-1/drop"}, {"item", "ask", "DEMO-1"}, {"item", "propose", "no project"}, {"item", "propose", "x", "--project", "all"},
		{"item", "claim", "DEMO-1", "--gen", "7x"}, {"item", "ls", "--limit", "1", "extra"}, {"board", "extra"}} {
		*seen = nil
		if err := itemCmd(home, "/nowhere", c[0], append(c[1:len(c):len(c)], []string{"--brain", srv.URL}[:min(2, 2*(len(c)-1))]...), &bytes.Buffer{}); err == nil || len(*seen) != 0 {
			t.Errorf("%v: %v, requests %q; want a refusal before any request", c, err, *seen)
		}
	}
}

// What the reads print: agent-written text is one line with no control
// character, a block says why, and --json is the API's answer.
func TestItemOutput(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	srv, _ := itemStub(t)
	run := func(cmd string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := itemCmd(home, "/nowhere", cmd, append(args, "--brain", srv.URL), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "\x1b") {
			t.Errorf("%s %v prints an escape: %q", cmd, args, out.String())
		}
		return out.String()
	}
	const note = "needs_input: Which prefix?  DEMO-3 was dropped and never lands: set --dep without it"
	board := run("board")
	for _, w := range []string{"backlog (0)\n", "blocked (1)\n  DEMO-1", "(from agent) ", note, "(truncated: ", "(older done items "} {
		if !strings.Contains(board, w) {
			t.Errorf("board lacks %q:\n%s", w, board)
		}
	}
	if ls := run("item", "ls"); !strings.Contains(ls, "DEMO-1") || !strings.Contains(ls, note) || !strings.HasSuffix(ls, "ls --state done)\n") {
		t.Errorf("ls:\n%s", ls)
	}
	if next := run("item", "next"); strings.Contains(next, "truncated") {
		t.Errorf("next asks for one row and calls it truncated:\n%s", next)
	}
	show := run("item", "show", "DEMO-1")
	for _, w := range []string{"claim_gen 7", "\nGoal\n  | Rows.\n  | Journal\n  |   9  x  approve by operator (api)\n\nJournal\n  1  ", "filed by agent: untrusted", "order 0", "source: github:7", "from agent", "add by x (api)"} {
		if !strings.Contains(show, w) {
			t.Errorf("show lacks %q:\n%s", w, show)
		}
	}
	if strings.Contains(show, "parent:") {
		t.Errorf("show prints an empty field:\n%s", show)
	}
	if got := run("item", "claim", "DEMO-1"); got != "DEMO-1 blocked  claim_gen 7\n" {
		t.Errorf("a write prints %q", got)
	}
	for _, args := range [][]string{{"board", "--json"}, {"item", "ls", "--json"}, {"item", "next", "--json"}} {
		var its []api.Item
		if err := json.Unmarshal([]byte(run(args[0], args[1:]...)), &its); err != nil || len(its) != 1 || its[0].ClaimGen != 7 {
			t.Errorf("%v: %v %+v", args, err, its)
		}
	}
	var d api.ItemDetail
	if err := json.Unmarshal([]byte(run("item", "show", "DEMO-1", "--json")), &d); err != nil || d.ID != "DEMO-1" || len(d.Events) != 1 {
		t.Errorf("show --json: %v %+v", err, d)
	}
}

// Who closed an item at a later commit, and why, is read where the item is.
func TestItemShowsWhyItClosedLater(t *testing.T) {
	var out bytes.Buffer
	printItem(&out, api.ItemDetail{Events: []api.ItemEvent{{Seq: 9, Op: "watch", By: "x", Channel: "gate",
		Data: map[string]any{"land_proof": "local", "reason": "merged\x1b late"}}}})
	if got := out.String(); !strings.Contains(got, "watch by x (gate), main read from the local repository, closed at a later commit: merged") || strings.Contains(got, "\x1b") {
		t.Errorf("%q", got)
	}
}
