package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"errors"
	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// proofStub is a brain that answers the verdict and landed routes of DEMO-1.
type proofStub struct {
	head   api.GateHead
	refuse bool
	calls  []string
	auth   map[string]bool
}

func (s *proofStub) serve(t *testing.T) *httptest.Server {
	s.auth = map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.auth[bearerOf(r)] = true
		body, _ := io.ReadAll(r.Body)
		s.calls = append(s.calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/DEMO-1/verdict":
			_ = json.NewEncoder(w).Encode(s.head)
		case s.refuse:
			w.WriteHeader(http.StatusConflict)
		case r.URL.Path == "/v1/items/DEMO-1/verdict":
			_ = json.NewEncoder(w).Encode(api.MoveResponse{State: "landing", Moved: strings.Contains(string(body), `"approve"`)})
		case r.URL.Path == "/v1/items/DEMO-1/landed":
			_ = json.NewEncoder(w).Encode(api.MoveResponse{State: "done", Moved: true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// proofHome is an ULTRON_HOME with an edge token and one root, code, under
// which the project folders of a test live.
func proofHome(t *testing.T) (home, code string) {
	t.Helper()
	home, code = t.TempDir(), filepath.Join(t.TempDir(), "code")
	cfg := strings.Replace(goodConfig, "/Users/alice/code", code, 1)
	if cfg == goodConfig {
		t.Fatal("the fixture config has no root to replace")
	}
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("ult_edge_test\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ULTRON_HOME", home)
	return home, code
}

// ULT-A1 a4: `ultron item review` posts a verdict about the sha it is
// given, spelled out in full, with the edge token.
func TestItemReviewCmd(t *testing.T) {
	a := strings.Repeat("a", 40)
	for _, c := range []struct {
		name   string
		args   []string
		refuse bool
		edge   bool // a reviewer's verdict: the edge token's
		call   string
		out    string
		errHas string
	}{
		{name: "approve", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "approve", "--by", "run-7"},
			call: `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"approve","by":"run-7"}`, out: "review DEMO-1 @aaaaaaaaaaaa: approve, item moved to landing (the verdict of run-7, on this commit alone)\n", edge: true},
		{name: "changes of a run", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "changes", "--by", "run-7"},
			call: `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"changes","by":"run-7"}`, out: "review DEMO-1 @aaaaaaaaaaaa: changes, item stays in landing (the verdict of run-7, on this commit alone)\n", edge: true},
		{name: "his approve", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "approve"},
			call: `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"approve"}`, out: "review DEMO-1 @aaaaaaaaaaaa: approve, item moved to landing (your own word, which opens the way for this commit)\n"},
		{name: "a reviewer with no name", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "changes", "--by", ""}, errHas: "--by: want the run or name"},
		{name: "his words, for a run", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "changes", "--by", "run-7", "--why", "no"}, errHas: "--why is for your own verdict"},
		{name: "changes, flags first, nobody named", args: []string{"review", "--verdict", "changes", "--sha", a, "DEMO-1"},
			call: `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"changes"}; GET /v1/items/DEMO-1/verdict`, out: "review DEMO-1 @aaaaaaaaaaaa: changes, item stays in landing (your own word, which ends every approval from before it)\n"},
		{name: "no sha", args: []string{"review", "DEMO-1", "--verdict", "approve"}, errHas: "--sha: want the 40 hex digits"},
		{name: "a short sha", args: []string{"review", "DEMO-1", "--sha", "aaaaaaa", "--verdict", "approve"}, errHas: "--sha: want the 40 hex digits"},
		{name: "a verdict of its own", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "lgtm"}, errHas: "--verdict: want approve or changes"},
		{name: "no verdict", args: []string{"review", "DEMO-1", "--sha", a}, errHas: "--verdict: want approve or changes"},
		{name: "no item", args: []string{"review", "--sha", a, "--verdict", "approve"}, errHas: "want 1 argument(s), got 0"},
		{name: "not an item id", args: []string{"review", "../board", "--sha", a, "--verdict", "approve"}, errHas: "is not an item id"},
		{name: "a land flag", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "approve", "--main", "main"}, errHas: "flag provided but not defined: -main"},
		{name: "the brain refuses", args: []string{"review", "DEMO-1", "--sha", a, "--verdict", "approve"}, refuse: true,
			call: `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"approve"}`, errHas: "409"},
	} {
		home, _ := proofHome(t)
		writeTokens(t, home)
		stub := &proofStub{refuse: c.refuse}
		t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
		var out bytes.Buffer
		err := itemCmd(home, t.TempDir(), "item", c.args, &out)
		if (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("%s: %v; want an error holding %q", c.name, err, c.errHas)
		}
		if got := strings.Join(stub.calls, "; "); got != c.call || out.String() != c.out {
			t.Errorf("%s: calls %q, printed %q; want %q, %q", c.name, got, out.String(), c.call, c.out)
		}
		// H2: his own word travels with the owner's token, a run's with the edge's.
		class := "operator"
		if c.edge {
			class = "edge"
		}
		if c.call != "" && (len(stub.auth) != 1 || !stub.auth["Bearer ult_"+class+"_test"]) {
			t.Errorf("%s: the brain saw %d bearer value(s); want only the %s token's", c.name, len(stub.auth), class)
		}
	}
	// Without the owner's token no word of his leaves the machine, whatever file is named.
	for name, args := range map[string][]string{
		"no operator file": {"review", "DEMO-1", "--sha", a, "--verdict", "approve"},
		"nor for his no":   {"review", "DEMO-1", "--sha", a, "--verdict", "changes"},
		"a named file":     {"review", "DEMO-1", "--sha", a, "--verdict", "approve", "--token-file", "EDGE"},
	} {
		home, _ := proofHome(t)
		if name == "a named file" {
			writeTokens(t, home)
			args[len(args)-1] = config.TokenPath(home, domain.ClassEdge)
		}
		stub := &proofStub{}
		t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
		err := itemCmd(home, t.TempDir(), "item", args, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "item review --verdict "+args[5]) || name != "a named file" && !strings.Contains(err.Error(), "--by RUN") || len(stub.calls) != 0 {
			t.Errorf("%s: %v, %d call(s); want a refusal that names the approval and no call", name, err, len(stub.calls))
		}
	}
}

// withRepos adds a gate block whose repos are these to home's config.
func withRepos(t *testing.T, home string, repos map[string]any) {
	t.Helper()
	b, err := os.ReadFile(config.ConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	gate, _ := json.Marshal(map[string]any{"checks": map[string]any{}, "repos": repos})
	cfg := strings.TrimSuffix(string(b), "}") + `,"gate":` + string(gate) + "}"
	if err := os.WriteFile(config.ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ULT-A1 a4, M2: `ultron item land` reads the approved head from the brain,
// proves that the main branch config.json names for the item's project
// holds it, and only then posts the landing and where main was read. No
// flag and no folder it runs in picks another repository or branch.
func TestItemLandCmd(t *testing.T) {
	const get = "GET /v1/items/DEMO-1/verdict"
	merge := func(t *testing.T, dir, head string) string {
		gitIn(t, dir, "merge", "-q", "--ff-only", "item")
		return head
	}
	// under merges the item with a commit nobody gated and returns that one.
	under := func(t *testing.T, dir, _ string) string {
		gitIn(t, dir, "checkout", "-q", "item")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "not gated")
		gitIn(t, dir, "checkout", "-q", "main")
		gitIn(t, dir, "merge", "-q", "--no-ff", "-m", "merge item", "item")
		return gitIn(t, dir, "rev-parse", "item")
	}
	b40 := strings.Repeat("b", 40)
	for _, c := range []struct {
		name string
		// do prepares the repository and returns the landed sha to expect.
		do      func(t *testing.T, dir, head string) string
		head    api.GateHead
		remote  bool // main is read from a clone made before do
		claimed bool // the brain names no approved head, --claimed does
		later   bool // an unmerged head was gated after the approved one
		project string
		args    []string // LATER stands for what do returned
		reason  string   // posted, with the owner's token
		refuse  bool
		noGet   bool
		noPost  bool
		outHas  string
		errHas  string
	}{
		{name: "a fast-forward", do: merge, outHas: "local main holds"},
		{name: "a merge commit", do: func(t *testing.T, dir, _ string) string {
			gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "other work")
			gitIn(t, dir, "merge", "-q", "--no-ff", "-m", "merge item", "item")
			return gitIn(t, dir, "rev-parse", "HEAD")
		}, outHas: "item moved to done"},
		{name: "merged at the remote", remote: true, do: func(t *testing.T, dir, head string) string {
			gitIn(t, dir, "push", "-q", dir+".git", "item:main")
			return head
		}, outHas: "remote main holds"},
		{name: "an unmerged head", noPost: true, errHas: "not landed: main"},
		// Review M1: the landing names the approved head, not the gated one.
		{name: "a head gated after the approved one was merged", do: merge, later: true, outHas: "item moved to done"},
		{name: "a local main moved onto the head, the remote's not", remote: true, do: merge, noPost: true, errHas: "not landed: main"},
		{name: "a branch the caller names", do: merge, args: []string{"--main", "item"}, noGet: true, noPost: true, errHas: "flag provided but not defined: -main"},
		{name: "a work tree the caller names", do: merge, args: []string{"--worktree", "."}, noGet: true, noPost: true, errHas: "flag provided but not defined: -worktree"},
		{name: "a nested repository whose main holds the head", do: func(t *testing.T, dir, head string) string {
			nested := filepath.Join(dir, "nested")
			gitIn(t, dir, "clone", "-q", "-b", "item", dir, nested)
			gitIn(t, nested, "checkout", "-q", "-B", "main", head)
			t.Chdir(nested)
			return ""
		}, noPost: true, errHas: "not landed: main"},
		{name: "something was said after its claim", do: merge, claimed: true, outHas: "item moved to done"},
		{name: "claimed, and main never moved", claimed: true, noPost: true, errHas: "not landed: main"},
		// Review n2: the approval is asked about before git is.
		{name: "an unmerged head nobody approved", head: api.GateHead{State: "review", SHA: strings.Repeat("b", 40), Outcome: "green"}, noPost: true, errHas: "DEMO-1 has no approved head: bbbbbbbbbbbb is green, the item in review"},
		{name: "a head that waits on a check", head: api.GateHead{State: "running", SHA: strings.Repeat("b", 40)}, noPost: true, errHas: "bbbbbbbbbbbb is waiting on a check, the item in running"},
		{name: "an approved item that is blocked", head: api.GateHead{State: "blocked", SHA: strings.Repeat("b", 40), Outcome: "green", ApprovedSHA: strings.Repeat("b", 40)}, noPost: true, errHas: "DEMO-1 is in blocked, a landing needs it in landing"},
		{name: "a project config.json has no repository for", project: "other-app", do: merge, noPost: true, errHas: "gate.repos has no entry for project other-app"},
		{name: "an item with no gated head", head: api.GateHead{State: "running"}, noPost: true, errHas: "DEMO-1 has no gated head"},
		{name: "an item already done", head: api.GateHead{State: "done", LandedSHA: strings.Repeat("d", 40)}, noPost: true, outHas: "already done, landed at dddddddddddd"},
		{name: "the brain refuses", do: merge, refuse: true, errHas: "409"},
		{name: "a merge of a later commit", do: under, noPost: true, errHas: "merged a later commit of the branch"},
		{name: "the owner closes at the later commit", do: under, args: []string{"--at", "LATER", "--reason", "it was merged late"}, reason: "it was merged late", outHas: "item moved to done"},
		{name: "a later commit main does not hold", do: func(t *testing.T, dir, _ string) string {
			at := under(t, dir, "")
			gitIn(t, dir, "reset", "-q", "--hard", "main~1")
			return at
		}, args: []string{"--at", "LATER", "--reason", "x"}, reason: "x", noPost: true, errHas: "not landed: local main"},
		{name: "a later commit, no reason", do: under, args: []string{"--at", "LATER"}, noGet: true, noPost: true, errHas: "--at and --reason go together"},
		{name: "a reason, no later commit", do: under, args: []string{"--reason", "x"}, noGet: true, noPost: true, errHas: "--at and --reason go together"},
		{name: "a short later commit", do: under, args: []string{"--at", "bbbbbbb", "--reason", "x"}, noGet: true, noPost: true, errHas: "--at: want the 40 hex digits"},
		{name: "a later commit with a named token", do: under, args: []string{"--at", b40, "--reason", "x", "--token-file", "EDGE"}, noGet: true, noPost: true, errHas: "item land --at: --token-file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, code := proofHome(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			dir := filepath.Join(code, "demo-app")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "init", "-q", "-b", "main")
			gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
			gitIn(t, dir, "checkout", "-q", "-b", "item")
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("item\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "add", "a.txt")
			gitIn(t, dir, "commit", "-q", "-m", "the item")
			head := gitIn(t, dir, "rev-parse", "HEAD")
			gitIn(t, dir, "checkout", "-q", "main")
			repo, proof := map[string]any{"path": dir}, "local"
			if c.remote {
				gitIn(t, dir, "clone", "-q", "--bare", dir, dir+".git")
				repo["remote"], proof = dir+".git", "remote"
			}
			withRepos(t, home, map[string]any{"demo-app": repo})
			landed := ""
			if c.do != nil {
				landed = c.do(t, dir, head)
			}
			for i, a := range c.args {
				if a == "LATER" {
					c.args[i] = landed
				}
			}
			class := "edge"
			if c.reason != "" {
				writeTokens(t, home)
				class = "operator"
			}
			stub := &proofStub{head: c.head, refuse: c.refuse}
			if c.head == (api.GateHead{}) {
				stub.head = api.GateHead{State: "landing", SHA: head, Outcome: "green", Verdict: "approve", By: "run-7", ApprovedSHA: head}
			}
			if c.later {
				stub.head = api.GateHead{State: "landing", SHA: strings.Repeat("b", 40), Outcome: "red", ApprovedSHA: head}
			}
			if c.claimed {
				stub.head.ApprovedSHA, stub.head.Late, c.args = "", "too late", []string{"--claimed", head}
			}
			stub.head.Project = or(c.project, "demo-app")
			t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
			var out bytes.Buffer
			err := itemProofCmd(context.Background(), home, "land", append([]string{"DEMO-1"}, c.args...), &out)
			if (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
				t.Errorf("%v; want an error holding %q", err, c.errHas)
			}
			want := get
			if c.noGet {
				want = ""
			}
			if !c.noPost {
				want += `; POST /v1/items/DEMO-1/landed {"head_sha":"` + head + `","landed_sha":"` + landed + `","proof":"` + proof + `"`
				if c.reason != "" {
					want += `,"reason":"` + c.reason + `"`
				}
				want += "}"
			}
			if got := strings.Join(stub.calls, "; "); got != want {
				t.Errorf("calls %q; want %q", got, want)
			}
			if !strings.Contains(out.String(), c.outHas) || (c.outHas == "") != (out.Len() == 0) {
				t.Errorf("printed %q, want it to hold %q", out.String(), c.outHas)
			}
			if !c.noGet && (len(stub.auth) != 1 || !stub.auth["Bearer ult_"+class+"_test"]) {
				t.Errorf("the brain saw %d bearer value(s); want only the %s token's", len(stub.auth), class)
			}
		})
	}
}

// His own no travels with the owner's token and his words, and the answer
// says late when a landing was claimed before it.
func TestItemReviewHisNo(t *testing.T) {
	a := strings.Repeat("a", 40)
	said := "review DEMO-1 @aaaaaaaaaaaa: changes, item stays in landing (your own word, which ends every approval from before it)\n"
	for name, c := range map[string]struct{ late, out string }{
		"in time": {"", said},
		"late":    {"too late for aaaaaaaaaaaa: main may hold it", said + "review DEMO-1: late: too late for aaaaaaaaaaaa: main may hold it\n"},
	} {
		home, _ := proofHome(t)
		writeTokens(t, home)
		stub := &proofStub{head: api.GateHead{Late: c.late}}
		t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
		var out bytes.Buffer
		err := itemCmd(home, t.TempDir(), "item", []string{"review", "DEMO-1", "--sha", a, "--verdict", "changes", "--why", "the footer is gone"}, &out)
		want := `POST /v1/items/DEMO-1/verdict {"sha":"` + a + `","verdict":"changes","why":"the footer is gone"}; GET /v1/items/DEMO-1/verdict`
		if got := strings.Join(stub.calls, "; "); err != nil || got != want || out.String() != c.out {
			t.Errorf("%s: %v, calls %q, printed %q; want %q, %q", name, err, got, out.String(), want, c.out)
		}
		if len(stub.auth) != 1 || !stub.auth["Bearer ult_operator_test"] {
			t.Errorf("%s: the brain saw %v; want only the operator token's", name, len(stub.auth))
		}
	}
	for name, args := range map[string][]string{
		"words for an approval": {"review", "DEMO-1", "--sha", a, "--verdict", "approve", "--why", "fine"},
		"a named file":          {"review", "DEMO-1", "--sha", a, "--verdict", "changes", "--why", "no", "--token-file", "EDGE"},
	} {
		home, _ := proofHome(t)
		writeTokens(t, home)
		stub := &proofStub{}
		t.Setenv("ULTRON_BRAIN_URL", stub.serve(t).URL)
		if err := itemCmd(home, t.TempDir(), "item", args, io.Discard); err == nil || len(stub.calls) != 0 {
			t.Errorf("%s: %v, %d call(s); want a refusal and no call", name, err, len(stub.calls))
		}
	}
}

// TestASetAfterTheClaimSaysSo: only a set of what a reviewer reads asks.
func TestASetAfterTheClaimSaysSo(t *testing.T) {
	for arg, want := range map[string]string{"--accept": "set DEMO-1: late: too late for aaaaaaaaaaaa\n", "--title": ""} {
		home, _ := proofHome(t)
		writeTokens(t, home)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(api.GateHead{Late: "too late for aaaaaaaaaaaa"})
				return
			}
			_ = json.NewEncoder(w).Encode(api.Item{ID: "DEMO-1", State: "landing"})
		}))
		t.Setenv("ULTRON_BRAIN_URL", srv.URL)
		var out bytes.Buffer
		err := itemCmd(home, t.TempDir(), "item", []string{"set", "DEMO-1", arg, "new"}, &out)
		srv.Close()
		if err != nil || out.String() != "DEMO-1 landing\n"+want {
			t.Errorf("%s: %v, printed %q", arg, err, out.String())
		}
	}
}

// TestTheBrainsNoIsItsSentence: the lane takes a 409 with the rule's code as
// the brain's word, whole, and no other answer.
func TestTheBrainsNoIsItsSentence(t *testing.T) {
	const why = "alice asked for changes (line 7)"
	for code, want := range map[string]bool{"approval_ended": true, "item_conflict": false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"`+code+`","message":"`+why+`"}}`)
		}))
		c := &brainclient.Client{BaseURL: srv.URL, Token: "t"}
		b := laneBrain{edge: c, agent: c}
		for name, err := range map[string]error{
			"approve": b.Approve(context.Background(), "DEMO-1", strings.Repeat("a", 40), "review-1", 3),
			"claim":   b.Landing(context.Background(), "DEMO-1", strings.Repeat("a", 40)),
		} {
			no := (*lane.EndedError)(nil)
			if err == nil || errors.As(err, &no) != want || want && no.Why != why {
				t.Errorf("%s, %s: %v", code, name, err)
			}
		}
		srv.Close()
	}
}
