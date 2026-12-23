package e2e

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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// ULT-C1 Accept, end to end (real binary, real routes, real Postgres): an
// epic and an item are created, the operator approves, an agent claims and
// asks, and both rows are on /v1/board. An agent token approves nothing,
// and a block is not a way around the ready conditions.
func TestItemFromProposalToTheBoard(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	opTok, _ := auth.Generate(domain.ClassOperator)
	agTok, _ := auth.Generate(domain.ClassAgent)
	hashes := map[domain.Class]string{domain.ClassOperator: auth.Hash(opTok), domain.ClassAgent: auth.Hash(agTok)}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	svc := itemsvc.Service{Store: postgres.Item{Pool: app}, Read: postgres.Item{Pool: db.Pool(t, "ultron_ro")}}
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn,
		DB: postgres.Pinger{Pool: app}, AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL}, Items: svc, Owner: &auth.Owner{Store: postgres.Owner{Pool: app}}})

	bin := filepath.Join(t.TempDir(), "ultron")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	home := filepath.Join(t.TempDir(), "ultron")
	for c, tok := range map[domain.Class]string{domain.ClassAgent: agTok, domain.ClassOperator: opTok} {
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + srv.URL}
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), string(out)
	}
	ok := func(want string, args ...string) {
		t.Helper()
		if code, out := run(args...); code != 0 || !strings.HasPrefix(out, want) {
			t.Fatalf("%q: exit %d, %q; want %q", args, code, out, want)
		}
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if code, out := run(args...); code == 0 || !strings.Contains(out, want) {
			t.Fatalf("%q: exit %d, %q; want a refusal with %q", args, code, out, want)
		}
	}
	// What the board view fetches, byte for byte.
	board := func() (raw []byte, its map[string]api.Item) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+api.BoardPath+"?project=demo-app", nil)
		req.Header.Set("Authorization", "Bearer "+agTok)
		req.Header.Set("X-Ultron-Client", "e2e")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ = io.ReadAll(res.Body)
		var list []api.Item
		if err := json.Unmarshal(raw, &list); err != nil || res.StatusCode != 200 {
			t.Fatalf("board: %d, %v\n%s", res.StatusCode, err, raw)
		}
		its = map[string]api.Item{}
		for _, it := range list {
			its[it.ID] = it
		}
		return raw, its
	}

	ok("DEMO-T1 backlog  0/0 done", "item", "add", "Track one: the board", "--project", "demo-app", "--id", "DEMO-T1", "--kind", "epic", "--priority", "1",
		"--goal", "The board as data.")
	ok("DEMO-T1a proposed", "item", "propose", "The work item as a row", "--project", "demo-app", "--id", "DEMO-T1a", "--parent", "DEMO-T1", "--priority", "1",
		"--goal", "State of work lives in rows, moved by verbs with a journal.", "--context", "internal/service/item, cmd/ultron/item.go",
		"--accept", "Two claims, one wins.", "--out-of-scope", "web/", "--touch", "internal/service/item/", "--source", "plan:row 1",
		"--source-url", "https://example.com/plan", "--spec-ref", "plan.md#row-1", "--dedup-key", "plan row 1")
	ok("DEMO-T1a proposed", "item", "propose", "The same row again", "--project", "demo-app", "--dedup-key", "plan row 1")

	// The agent token approves nothing: the route refuses it, and so does
	// the CLI's gate when it sits in the operator's file.
	agent := &brainclient.Client{BaseURL: srv.URL, Token: agTok}
	var se *brainclient.StatusError
	if _, err := agent.MoveItem(ctx, "DEMO-T1a", "approve", api.ItemRequest{}); !errors.As(err, &se) || se.Status != 403 || !strings.Contains(err.Error(), "approve is not the agent's to do") {
		t.Fatalf("approve with the agent token: %v", err)
	}
	opFile := config.TokenPath(home, domain.ClassOperator)
	if err := os.WriteFile(opFile, []byte(agTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("item approve needs the operator token", "item", "approve", "DEMO-T1a")
	if err := os.WriteFile(opFile, []byte(opTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("claim does not apply to an item in proposed", "item", "claim", "DEMO-T1a")

	ok("DEMO-T1a backlog", "item", "approve", "DEMO-T1a")
	// Blocked and unblocked with no class and no checks: still in backlog.
	ok("DEMO-T1a blocked  approval: hold", "item", "block", "DEMO-T1a", "--operator", "--kind", "approval", "--reason", "hold")
	ok("DEMO-T1a backlog", "item", "unblock", "DEMO-T1a")
	refused("claim does not apply to an item in backlog", "item", "claim", "DEMO-T1a")
	ok("DEMO-T1a ready", "item", "set", "DEMO-T1a", "--class", "small", "--check", "check")
	if code, out := run("item", "next", "--project", "demo-app"); code != 0 || !strings.Contains(out, "DEMO-T1a") {
		t.Fatalf("next: exit %d, %q", code, out)
	}
	ok("DEMO-T1a running", "item", "claim", "DEMO-T1a", "--holder", "run-1")
	refused("claim does not apply to an item in running", "item", "claim", "DEMO-T1a", "--gen", "0")

	raw, its := board()
	it, epic := its["DEMO-T1a"], its["DEMO-T1"]
	if len(its) != 2 || it.State != "running" || it.Column == nil || *it.Column != "running" || it.ClaimGen != 3 || it.Parent == nil || *it.Parent != "DEMO-T1" {
		t.Fatalf("the claimed item on the board: %s", raw)
	}
	if epic.Kind != "epic" || epic.Progress == nil || *epic.Progress != (api.ItemProgress{Done: 0, Total: 1}) || epic.Column == nil || *epic.Column != "backlog" {
		t.Fatalf("the epic on the board: %s", raw)
	}
	var cli []api.Item
	if code, out := run("item", "ls", "--project", "demo-app", "--json"); code != 0 || json.Unmarshal([]byte(out), &cli) != nil || len(cli) != 2 {
		t.Fatalf("ls --json: exit %d\n%s", code, out)
	}
	if code, out := run("board", "--project", "demo-app"); code != 0 || !strings.Contains(out, "running (1)\n  DEMO-T1a") || !strings.Contains(out, "0/1 done") {
		t.Fatalf("board: exit %d\n%s", code, out)
	}

	ok("DEMO-T1a blocked  needs_input: Which prefix?", "item", "ask", "DEMO-T1a", "Which prefix?")
	raw, its = board()
	if it = its["DEMO-T1a"]; it.Block == nil || it.Block.Kind != "needs_input" || len(it.Questions) != 1 || it.Questions[0].Text != "Which prefix?" {
		t.Fatalf("the question on the board: %s", raw)
	}
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, raw, "", "  ")
	t.Logf("GET %s?project=demo-app\n%s", api.BoardPath, pretty.String())
	ok("DEMO-T1a ready", "item", "unblock", "DEMO-T1a", "--answer", "DEMO")

	// A text at the brain's limit is read back whole; one more is refused by size.
	full := strings.Repeat("\u00e9", 4000)
	ok("DEMO-T1a ready", "item", "set", "DEMO-T1a", "--accept", full)
	refused("accept is over 4000 characters: it has 4001", "item", "set", "DEMO-T1a", "--accept", full+"x")
	refused("context is over 4000 characters: it has 4001", "item", "propose", "Too long", "--project", "demo-app", "--context", full+"x")
	refused("title is over 160 characters: it has 161", "item", "propose", full[:2*161], "--project", "demo-app")
	var got api.ItemDetail
	if code, out := run("item", "show", "DEMO-T1a", "--json"); code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Body.Accept != full {
		t.Fatalf("show --json: exit %d, %d bytes of accept, want %d", code, len(got.Body.Accept), len(full))
	}
	ownerAnswers(t, srv.URL, run)
	if err := svc.Verify(ctx); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}

// ownerAnswers: ULTRON-54 from the code to the session that waits. `board
// open` gives an address, the page trades it, answers with the token it got,
// and `board wait` ends with the answer.
func ownerAnswers(t *testing.T, brain string, run func(args ...string) (int, string)) {
	t.Helper()
	call := func(method, path, token, body string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(method, brain+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Ultron-Client", "web")
		r.Header.Set("Origin", brain)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, out := run("item", "add", "Owner answers", "--id", "DEMO-54", "--project", "demo-app"); code != 0 {
		t.Fatalf("add: %d %s", code, out)
	}
	if code, out := run("item", "block", "DEMO-54", "--operator", "--kind", "needs_input", "--reason", "Which prefix?"); code != 0 {
		t.Fatalf("block: %d %s", code, out)
	}
	code, out := run("board", "open", "--print")
	_, secret, ok := strings.Cut(strings.TrimSpace(out), "/#/owner/")
	if code != 0 || !ok {
		t.Fatalf("board open: %d %s", code, out)
	}
	status, body := call("POST", "/v1/owner/session", "", `{"code":"`+secret+`"}`)
	var his api.OwnerToken
	if err := json.Unmarshal([]byte(body), &his); err != nil || status != http.StatusOK {
		t.Fatalf("trade: %d %s", status, body)
	}
	if code, out := run("board", "wait", "--project", "demo-app", "--timeout", "10ms"); code != 3 || !strings.Contains(out, "next: ultron board wait") {
		t.Errorf("a wait with nothing: %d %s", code, out)
	}
	_, body = call("GET", "/v1/items/DEMO-54", his.Token, "")
	var it api.ItemDetail
	if err := json.Unmarshal([]byte(body), &it); err != nil || len(it.Questions) != 1 || it.Next.Who != "nobody" {
		t.Fatalf("the card: %v %s", err, body)
	}
	from := fmt.Sprint(it.Questions[0].Seq)
	if status, body = call("POST", "/v1/items/DEMO-54/answer", his.Token, `{"answer":"Use DEMO","question":`+from+`}`); status != http.StatusOK {
		t.Fatalf("answer: %d %s", status, body)
	}
	if code, out := run("board", "wait", "--project", "demo-app", "--after", from); code != 0 || !strings.Contains(out, "DEMO-54 answer \"Use DEMO\"\n") {
		t.Errorf("wait: %d %s", code, out)
	}
	if code, out := run("board", "close"); code != 0 || !strings.HasPrefix(out, "1 browser(s) ended") {
		t.Errorf("close: %d %s", code, out)
	}
	if status, body = call("GET", "/v1/items/DEMO-54", his.Token, ""); status != http.StatusUnauthorized {
		t.Errorf("his token after close: %d %s", status, body)
	}
}
