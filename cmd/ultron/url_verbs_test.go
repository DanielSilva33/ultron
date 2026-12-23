package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// No verb sends its token to an http address off this host. A proxy stands
// for the network: Go asks it for any host but this one. Each verb first
// proves, against a brain on this host, that it does send.
func TestURLOfNoVerbTakesATokenInClearText(t *testing.T) {
	bin, home := buildUltron(t), t.TempDir()
	writeTokens(t, home)
	putFile(t, filepath.Join(home, "tokens", "edge"), "ult_edge_test", 0o600)
	putFile(t, config.ConfigPath(home), `{"version":1,"roots":["`+home+`"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"}`, 0o600)
	spool := filepath.Join(home, "2026-12-22.jsonl")
	putFile(t, spool, "{}\n", 0o600)
	putFile(t, filepath.Join(config.SpoolDir(home), "2026-12-22.jsonl"), "{}\n", 0o600)
	var asked, leaked atomic.Int32
	count := func(n *atomic.Int32) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bearerOf(r) != "" {
				n.Add(1)
			}
			w.WriteHeader(http.StatusTeapot)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	brain, network := count(&asked), count(&leaked)
	run := func(url string, args []string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if args[0] == "agent" { // it goes on; two seconds hold its first round
			ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"ULTRON_HOME=" + home, "HOME=" + home, "PATH=" + os.Getenv("PATH"), "ULTRON_BRAIN_URL=" + url, "HTTP_PROXY=" + network}
		out, err := cmd.CombinedOutput()
		if err == nil && args[0] != "project" { // it lists what config.json says, with a warning
			t.Errorf("%v at %s: exit 0\n%s", args, url, out)
		}
		return string(out)
	}
	for _, line := range []string{
		"agent --host mac-1 --transcripts=",
		"ingest " + spool,
		"runs",
		"card run-1 --no-snapshot",
		"project ls",
		"waste --item DEMO-1 --transcripts " + home,
		"memory status",
		"memory inbox",
		"memory propose --kind fact --title words --body words --scope project:demo-app",
		"memory flag mem_01JZZZZZZZZZZZZZZZZZZZZZZZ stale --project demo-app",
		"turns purge --project demo-app",
		"search words --project demo-app",
		"get mem_01JZZZZZZZZZZZZZZZZZZZZZZZ --project demo-app",
		"searches --project demo-app",
		"report weekly --project demo-app",
		"item ls --project demo-app",
		"item show DEMO-1",
		"board --project demo-app",
		"lane approve DEMO-1",
		"doctor --memory",
		"doctor --items",
		"doctor --probe --project demo-app",
		"doctor --starts",
		"doctor --meter-fit",
	} {
		args := strings.Fields(line)
		asked.Store(0)
		leaked.Store(0)
		if out := run(brain, args); asked.Load() == 0 {
			t.Errorf("%s: a brain on this host was not asked, so this row proves nothing\n%s", line, out)
		}
		out := run("http://192.0.2.7", args)
		if n := leaked.Load(); n != 0 {
			t.Errorf("%s: the token left this host %d time(s) in clear text", line, n)
		}
		if !strings.Contains(out, brainclient.ErrCleartextURL.Error()) {
			t.Errorf("%s: the refusal does not say why:\n%s", line, out)
		}
	}
}
