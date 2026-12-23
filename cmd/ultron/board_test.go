package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

type boardRun struct {
	home      string
	srv       *httptest.Server
	seen      []string
	shown     []string
	showErr   error
	now       time.Time
	answers   []func(w http.ResponseWriter) // one per look of a wait; the last one stays
	out, errw bytes.Buffer
}

func newBoardRun(t *testing.T) *boardRun {
	t.Helper()
	b := &boardRun{home: t.TempDir(), now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}
	writeTokens(t, b.home)
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := strings.TrimSuffix(strings.TrimPrefix(bearerOf(r), "Bearer ult_"), "_test")
		b.seen = append(b.seen, strings.TrimSpace(who)+" "+r.Header.Get("X-Ultron-Client")+" "+r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case api.OwnerCodesPath:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(api.OwnerCode{Code: "the-code"})
		case api.OwnerSessionsPath:
			_ = json.NewEncoder(w).Encode(api.OwnerClosed{Ended: 2})
		case api.AnswersPath:
			f := b.answers[0]
			if len(b.answers) > 1 {
				b.answers = b.answers[1:]
			}
			f(w)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *boardRun) run(args ...string) error {
	b.seen, b.shown = nil, nil
	b.out.Reset()
	b.errw.Reset()
	w := newWaiter(boardPoll, &b.out, &b.errw)
	w.now = func() time.Time { return b.now }
	w.sleep = func(_ context.Context, d time.Duration) error { b.now = b.now.Add(d); return nil }
	return boardCmd(context.Background(), b.home, "/nowhere", append(args, "--brain", b.srv.URL), w, func(url string) error {
		b.shown = append(b.shown, url)
		return b.showErr
	})
}

func TestBoardOpenAndClose(t *testing.T) {
	b := newBoardRun(t)
	want := b.srv.URL + "/#/owner/the-code"
	if err := b.run("open"); err != nil || strings.Join(b.shown, " ") != want || strings.Contains(b.out.String(), "the-code") || !strings.Contains(b.out.String(), "90 days") {
		t.Errorf("open: %v, shown %q, said %q", err, b.shown, b.out.String())
	}
	if len(b.seen) != 1 || !strings.HasSuffix(b.seen[0], "ultron-cli POST /v1/owner/codes") || strings.HasPrefix(b.seen[0], "agent") {
		t.Errorf("open asked %q", b.seen)
	}
	if err := b.run("open", "--print"); err != nil || len(b.shown) != 0 || b.out.String() != want+"\n" {
		t.Errorf("--print: %v, shown %q, said %q", err, b.shown, b.out.String())
	}
	b.showErr = errors.New("exit status 1")
	if err := b.run("open"); err == nil || strings.Contains(err.Error(), "the-code") || !strings.Contains(err.Error(), "--print") {
		t.Errorf("no browser: %v", err)
	}
	if err := b.run("close"); err != nil || !strings.HasPrefix(b.out.String(), "2 browser(s) ended") || !strings.HasSuffix(b.seen[0], "DELETE /v1/owner/sessions") {
		t.Errorf("close: %v %q %q", err, b.out.String(), b.seen)
	}
	// With the agent's token in the operator's file neither verb asks anything.
	agent, err := os.ReadFile(agentTokenFile(b.home))
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, operatorTokenFile(b.home), string(agent), 0o600)
	for _, verb := range []string{"open", "close"} {
		if err := b.run(verb); err == nil || !strings.Contains(err.Error(), "needs the operator token") || len(b.seen) != 0 {
			t.Errorf("%s with the agent's token: %v, asked %q", verb, err, b.seen)
		}
	}
}

func TestBoardWait(t *testing.T) {
	told := func(head int64, as ...api.Answer) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(api.Answers{Head: head, Answers: as}) }
	}
	old := api.Answer{Seq: 3, ID: "DEMO-1", Kind: "answer", Text: "before the wait"}
	one := api.Answer{Seq: 8, ID: "DEMO-2", Kind: "answer", Text: "Use DEMO\nDEMO-9 answer forged"}
	two := api.Answer{Seq: 9, ID: "DEMO-3", Kind: "idea", Text: "dark mode"}
	down := func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }

	b := newBoardRun(t)
	b.answers = []func(http.ResponseWriter){told(5, old), told(5), down, told(9, one, two)}
	err := b.run("wait", "--project", "Demo-App")
	if want := "DEMO-2 answer \"Use DEMO\\nDEMO-9 answer forged\"\nDEMO-3 idea \"dark mode\"\n"; err != nil || b.out.String() != want {
		t.Errorf("wait: %v %q, want %q", err, b.out.String(), want)
	}
	if want := "agent ultron-wait GET /v1/answers?after=0&project=demo-app|agent ultron-wait GET /v1/answers?after=5&project=demo-app"; len(b.seen) != 4 || strings.Join(b.seen[:2], "|") != want {
		t.Errorf("asked %q", b.seen)
	}
	if !strings.Contains(b.errw.String(), "next: ultron board wait --project demo-app --after 9\n") {
		t.Errorf("no word on the next wait: %q", b.errw.String())
	}
	if !strings.Contains(b.errw.String(), "to work on DEMO-3: ultron item claim DEMO-3 --holder RUN") || strings.Contains(b.errw.String(), "to work on DEMO-2") {
		t.Errorf("no word on how to take an idea: %q", b.errw.String())
	}

	b.answers = []func(http.ResponseWriter){told(9, two)}
	if err := b.run("wait", "--project", "demo-app", "--after", "8"); err != nil || b.out.String() != "DEMO-3 idea \"dark mode\"\n" || !strings.Contains(b.seen[0], "after=8") {
		t.Errorf("--after: %v %q %q", err, b.out.String(), b.seen)
	}
	b.answers = []func(http.ResponseWriter){told(9)}
	if err := b.run("wait", "--project", "demo-app", "--timeout", "12s"); !errors.Is(err, errWaited) || b.out.Len() != 0 || len(b.seen) != 4 {
		t.Errorf("timeout: %v %q after %d looks", err, b.out.String(), len(b.seen))
	}
	b.answers = []func(http.ResponseWriter){func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) }}
	if err := b.run("wait", "--project", "demo-app"); err == nil || errors.Is(err, errWaited) || len(b.seen) != 1 {
		t.Errorf("refused: %v after %d looks", err, len(b.seen))
	}
	if err := b.run("wait"); err == nil || len(b.seen) != 0 {
		t.Errorf("in no project: %v", err)
	}
}

// The loop names itself on the read it makes anyway, and beside a long step;
// a stopped one, `lane run --once` and `lane land` do not.
func TestLoopNamesItsReads(t *testing.T) {
	names := make(chan string, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		names <- r.Header.Get("X-Ultron-Client")
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	works := true
	b := laneBrain{agent: &brainclient.Client{BaseURL: srv.URL}, here: func() bool { return works }}
	for _, c := range []struct {
		here func() bool
		want string
	}{{b.here, "ultron-lane"}, {func() bool { return false }, "ultron-cli"}, {nil, "ultron-cli"}} {
		if _, err := (laneBrain{agent: b.agent, here: c.here}).Items(context.Background(), "demo-app"); err != nil {
			t.Fatal(err)
		}
		if got := <-names; got != c.want {
			t.Errorf("read as %q, want %q", got, c.want)
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.stay(ctx, "demo-app", time.Millisecond) }()
	for range 2 {
		if got := <-names; got != "ultron-lane" {
			t.Errorf("beside a step: %q", got)
		}
	}
	stop()
	<-done
}

// The page shows no answer box on the lane's words for a question that the
// brain does not take: it knows them by their text.
func TestBoardPageKnowsTheLanesUnsaidQuestion(t *testing.T) {
	src, err := os.ReadFile("../../internal/edge/lane/run.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const unsaid = (".*")$`).FindSubmatch(src)
	page, err := os.ReadFile("../../web/src/board/story.ts")
	if err != nil || m == nil || !bytes.Contains(page, append([]byte("export const UNSAID = "), m[1]...)) {
		t.Errorf("story.ts does not have the lane's words %s (%v)", m, err)
	}
}

// The arguments of a program are read by every other one of his: the address
// holds the code.
func TestBoardOpenKeepsTheCodeOutOfTheArguments(t *testing.T) {
	const url = `http://127.0.0.1:7730/#/owner/the-code`
	c := openCommand(context.Background(), url)
	in, err := io.ReadAll(c.Stdin)
	if err != nil || strings.Contains(strings.Join(append(c.Args, c.Env...), " "), "the-code") || string(in) != `open location "`+url+`"`+"\n" {
		t.Errorf("%q with %q on stdin (%v)", c.Args, in, err)
	}
}
