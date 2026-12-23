package e2e

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// TestLaneLive: the real binary sends, waits while the site is still the old
// one, checks the new one, and lets the next send go. A check that is red
// twice holds the executor's next send, and not his own.
func TestLaneLive(t *testing.T) {
	var (
		mu           sync.Mutex
		says, before string // what /version.json answers, and the first times instead
		stale        int
		health       = http.StatusOK
		checks       int
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/version.json":
			c := says
			if stale > 0 {
				c, stale = before, stale-1
			}
			fmt.Fprintf(w, `{"build":{"commit":%q}}`, c)
		case "/healthz":
			checks++
			w.WriteHeader(health)
			fmt.Fprint(w, `{"status":"ok"}`)
		}
	}))
	defer srv.Close()
	site := func(commit string, code int) {
		mu.Lock()
		defer mu.Unlock()
		before, says, health = says, commit, code
	}
	ran := func() int { mu.Lock(); defer mu.Unlock(); return checks }
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	w := newPublishWorld(t, "-tags", "e2esite", "-ldflags", "-X main.e2eSite="+srv.Listener.Addr().String()+","+ca)
	once := []string{"lane", "run", "--once", "--project", "demo-app"}
	site(w.git(w.repo, "rev-parse", "main"), http.StatusOK)
	w.lane(`, "publish": "https://github.com/alice/demo-app", "live": {"url": "https://example.com/",
		"commit": {"path": "/version.json", "field": "build.commit"}, "requests": [{"path": "/healthz", "status": 200, "fields": {"status": "ok"}}]}`)
	w.run(true, "live: nothing is awaited", "lane", "status")

	first := w.land("DEMO-1")
	site(first, http.StatusOK)
	mu.Lock()
	stale = 4
	mu.Unlock()
	w.run(true, first[:12]+" is live, its check is green", once...)
	w.has(first)
	if n := ran(); n != 1 {
		t.Errorf("%d checks, want 1", n)
	}
	if s := w.read(w.journal); !strings.Contains(s, `"tip":"`+first+`"`) || !strings.Contains(s, `"other":"`+before+`"`) || !strings.Contains(s, `"answered":7`) {
		t.Errorf("the old one was not seen for four looks:\n%s", s)
	}
	w.run(true, "live: "+first[:12]+" is live", "lane", "status", "demo-app")
	w.board(t, map[string]string{"DEMO-1": "pass " + first}, "")

	second := w.land("DEMO-2")
	site(second, http.StatusInternalServerError)
	w.run(true, second[:12]+" is there, and its check was red twice (exit 1, log/live-"+second[:12]+".log)", once...)
	w.has(second)
	third := w.land("DEMO-3")
	w.run(true, "DEMO-3 landed and is not published: "+second[:12]+" is there, and its check was red twice", once...)
	w.has(second)
	w.run(true, "Sends are held: ultron lane live demo-app looks again, ultron lane publish demo-app sends anyway", "lane", "status")
	w.run(false, "red twice", "lane", "live", "demo-app")
	w.board(t, map[string]string{"DEMO-1": "pass " + first, "DEMO-2": "fail " + second, "DEMO-3": ""}, "commit "+second[:12]+" is on the site, and its check failed twice")
	w.run(false, "lane demo-app: live: "+second[:12]+" is there", "doctor", "--lanes")

	site(third, http.StatusOK)
	w.run(true, "DEMO-3 is published", "lane", "publish", "demo-app")
	w.has(third)
	w.run(true, third[:12]+" is live, its check is green", "lane", "live", "demo-app")
	fourth := w.land("DEMO-4")
	site(fourth, http.StatusOK)
	w.run(true, "DEMO-4 is published", once...)
	w.has(fourth)
	w.run(true, "live: "+fourth[:12]+" is live, its check is green", "lane", "status")
	if n := ran(); n != 7 { // green; red twice, and again by hand; green, green
		t.Errorf("%d checks, want 7", n)
	}
	w.board(t, map[string]string{"DEMO-1": "pass " + first, "DEMO-2": "pass " + third, "DEMO-3": "pass " + third, "DEMO-4": "pass " + fourth}, "")
}

// board runs `ultron agent` until each item reads its verdict and the open
// items of the signal are open ("" is none).
func (w publishWorld) board(t *testing.T, verdicts map[string]string, open string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var log bytes.Buffer
	agent := exec.CommandContext(ctx, filepath.Join(w.dir, "bin/ultron"), "agent", "--transcripts", "", "--signal", "demo-app")
	agent.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w.dir, "ULTRON_HOME=" + w.home, "ULTRON_BRAIN_URL=" + w.b.url}
	agent.Stderr, agent.Cancel, agent.WaitDelay = &log, func() error { return agent.Process.Signal(syscall.SIGTERM) }, 5*time.Second
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	c := brainclient.Client{BaseURL: w.b.url, Token: w.b.tokens[domain.ClassAgent]}
	read := func() string {
		var wrong []string
		for id, want := range verdicts {
			it, err := c.Item(ctx, id)
			got := ""
			if it.Live != nil {
				got = it.Live.Result + " " + it.Live.SHA
			}
			if err != nil || got != want {
				wrong = append(wrong, fmt.Sprintf("%s reads %q, %v; want %q", id, got, err, want))
			}
		}
		its, _, err := c.Items(ctx, brainclient.ItemsQuery{Project: "demo-app", State: "proposed"})
		var titles []string
		for _, it := range its {
			if it.Source != nil && strings.HasPrefix(it.Source.ExternalID, domain.SignalLive+":") {
				titles = append(titles, strings.TrimPrefix(it.Title, "the last send of demo-app: "))
			}
		}
		if got := strings.Join(titles, "; "); err != nil || got != open {
			wrong = append(wrong, fmt.Sprintf("the board has %q, %v; want %q", got, err, open))
		}
		return strings.Join(wrong, "\n")
	}
	wrong := read()
	for ; wrong != "" && ctx.Err() == nil; wrong = read() {
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	_ = agent.Wait()
	if wrong != "" {
		t.Fatalf("%s\nthe agent said:\n%s", wrong, log.String())
	}
}
