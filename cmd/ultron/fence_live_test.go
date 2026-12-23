package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/egress"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const siteAt, siteCA, smokeMost = "ULTRON_TEST_SITE", "ULTRON_TEST_SITE_CA", "ULTRON_TEST_SMOKE_MOST"

// liveChildSite gives a fence child the test's site in place of the internet.
func liveChildSite(s *egress.Site) {
	b, _ := os.ReadFile(os.Getenv(siteCA))
	s.Roots = x509.NewCertPool()
	s.Roots.AppendCertsFromPEM(b)
	if d, err := time.ParseDuration(os.Getenv(smokeMost)); err == nil {
		liveMost = d
	}
	s.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	s.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, os.Getenv(siteAt))
	}
}

// demoSite serves h as https://example.com/ to the children of this test.
func demoSite(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	fenceWrite(t, ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	t.Setenv(siteAt, srv.Listener.Addr().String())
	t.Setenv(siteCA, ca)
	return srv
}

const demoLive = `"publish": "https://github.com/alice/demo-app", "live": {"url": "https://example.com/", "commit": {"path": "/version.json", "field": "commit"}, "smoke": ["true"]},`

// site gives the project its live block and what a publish address needs in
// config.json, with more grants.
func (w *fenceWorld) site(more string) {
	w.t.Helper()
	w.grants = demoLive + more
	if err := os.WriteFile(config.ConfigPath(w.uhome), []byte(strings.TrimSuffix(goodConfig, "}")+`,"never_publish":["other-org"]}`), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func TestFenceLiveReachesTheSiteAlone(t *testing.T) {
	needFence(t)
	srv := demoSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<p>%s of %s", r.Method, r.Host)
	})
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	code, out, errs := w.run(w.args("run", "live", "/bin/sh", "-c", `echo made > made.txt && echo wrote
/usr/bin/curl -sS "$SMOKE_URL"; echo
/usr/bin/curl -sS -o /dev/null -w 'post %{http_code}\n' -d x "$SMOKE_URL"
/usr/bin/curl -skS -m 5 https://`+srv.Listener.Addr().String()+`/ 2>&1 || echo no direct way
/usr/bin/curl -sS -m 5 https://example.com/ 2>&1 || echo no tunnel
echo "login: ${CLAUDE_CODE_OAUTH_TOKEN:-none}"; mkdir .git 2>/dev/null || echo no .git`))
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	for _, want := range []string{"wrote\n", "GET of example.com", "post 405", "no direct way", "no tunnel", "login: none", "no .git"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	b, _ := os.ReadFile(filepath.Join(w.root, "demo-app", "egress.jsonl"))
	if s := string(b); !strings.Contains(s, `"host":"example.com"`) || !strings.Contains(s, `"status":200`) || !strings.Contains(s, "only GET and HEAD") {
		t.Errorf("the journal: %s", s)
	}
}

func TestFenceLiveBrowser(t *testing.T) {
	needFence(t)
	dir := os.Getenv("ULTRON_FENCE_BROWSERS")
	found, _ := filepath.Glob(filepath.Join(dir, "chromium_headless_shell-*/chrome-headless-shell-mac-arm64/chrome-headless-shell"))
	if dir == "" || len(found) == 0 {
		t.Skipf("SKIPPED, A BROWSER THROUGH THE RELAY IS UNPROVEN: no headless shell below ULTRON_FENCE_BROWSERS=%q", dir)
	}
	srv := demoSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<p id=x></p><script>x.textContent = 'rendered-' + (40 + 2)</script>")
	})
	w := newFenceWorld(t)
	w.site(fmt.Sprintf(`"browser": %q,`, filepath.Dir(found[0])))
	w.lane(0o600, "")
	const page = `%q --no-sandbox --disable-gpu --user-data-dir="$TMPDIR/p%d" --ignore-certificate-errors --dump-dom %s 2>/dev/null; echo`
	_, out, errs := w.run(w.args("run", "live", "/bin/sh", "-c",
		fmt.Sprintf(page, found[0], 1, `"$SMOKE_URL"`)+"\necho ---\n"+fmt.Sprintf(page, found[0], 2, "https://"+srv.Listener.Addr().String()+"/")))
	through, direct, _ := strings.Cut(out, "---")
	if !strings.Contains(through, "rendered-42") || strings.Contains(direct, "rendered-42") {
		b, _ := os.ReadFile(filepath.Join(w.root, "demo-app", "egress.jsonl"))
		t.Errorf("through the relay: %s\ndirect: %s\n%s%s", through, direct, errs, b)
	}
}

func TestFenceLiveExit(t *testing.T) {
	needFence(t)
	demoSite(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	run := func(role, script string) int {
		code, _, _ := w.run(w.args("run", role, "/bin/sh", "-c", script))
		return code
	}
	const ask = `/usr/bin/curl -sfS "$SMOKE_URL" 2>/dev/null; `
	if code := run("live", ask+"exit 3"); code != 3 {
		t.Errorf("the site's 500 and a red check: exit %d, want 3", code)
	}
	if code := run("live", ask+"exit 124"); code != 1 {
		t.Errorf("the check's own 124: exit %d, want 1", code)
	}
	for name, script := range map[string]string{
		"it never asked":   "exit 3",
		"it was not there": "/nowhere/node",
		"it died":          ask + "kill -9 $$",
	} {
		if code := run("live", script); code != fenceExitCut {
			t.Errorf("%s: exit %d, want %d", name, code, fenceExitCut)
		}
	}
	cmd, out, errs := w.start(w.args("run", "live", "/bin/sh", "-c", ask+"trap 'exit 0' TERM; echo ready; while :; do sleep 0.05; done"))
	if s, err := out.ReadString('\n'); s != "ready\n" {
		t.Fatalf("%q, %v, %s", s, err, errs)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if _ = cmd.Wait(); cmd.ProcessState.ExitCode() != fenceExitCut {
		t.Errorf("it was ended and says all is well: exit %d, want %d", cmd.ProcessState.ExitCode(), fenceExitCut)
	}
	if code := run("gate", "exit 124"); code != 124 {
		t.Errorf("a gate's 124: exit %d, want it as it is", code)
	}
	t.Setenv(siteAt, "127.0.0.1:1")
	if code := run("live", ask+"exit 3"); code != fenceExitCut {
		t.Errorf("no network and a red check: exit %d, want %d", code, fenceExitCut)
	}
	if code := run("live", ask+"exit 0"); code != 0 {
		t.Errorf("no network and a green check: exit %d", code)
	}
	w.grants = ""
	w.lane(0o600, "")
	if code, _, errs := w.run(w.args("run", "live", "true")); code != fenceExitError || !strings.Contains(errs, "has no live block") {
		t.Errorf("with no live block: exit %d, %s", code, errs)
	}
}

// TestFenceLiveGivesUpFirst: the site hangs, the check's own patience is
// shorter than the relay's, and a site that answered before is no excuse.
func TestFenceLiveGivesUpFirst(t *testing.T) {
	needFence(t)
	over := make(chan struct{})
	demoSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hangs" {
			select {
			case <-over:
			case <-r.Context().Done():
			}
		}
		fmt.Fprint(w, "ok")
	})
	defer close(over)
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	const ask = `/usr/bin/curl -sS "$SMOKE_URL"; /usr/bin/curl -sS -m 1 "${SMOKE_URL%/}/hangs"; /usr/bin/curl -sS "$SMOKE_URL"; exit 3`
	if code, out, errs := w.run(w.args("run", "live", "/bin/sh", "-c", ask)); code != fenceExitCut || out != "okok" {
		t.Errorf("exit %d, want %d: %s%s", code, fenceExitCut, out, errs)
	}
}

// TestFenceLiveHasItsOwnTime: a check that does not end says nothing,
// though the site answered it. The time of what comes before the check is not its own.
func TestFenceLiveHasItsOwnTime(t *testing.T) {
	needFence(t)
	demoSite(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	t.Setenv(smokeMost, "2s")
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	for script, asked := range map[string]bool{
		`/usr/bin/curl -sS "$SMOKE_URL"; exec /bin/sleep 60`:                       true,
		`/usr/bin/curl -sS "$SMOKE_URL"; trap 'exit 0' TERM; /bin/sleep 60 & wait`: true,
		`exec /bin/sleep 60`: false,
	} {
		code, _, errs := w.run(w.args("run", "live", "/bin/sh", "-c", script))
		if code != fenceExitCut || asked && !strings.Contains(errs, "the check was not over in 2s") {
			t.Errorf("%s: exit %d, want %d: %s", script, code, fenceExitCut, errs)
		}
	}
}

// TestFenceLiveNoBrowser: a check whose browser cannot start is no word about
// the site. Of one that asked the site first and then ends as a red one does,
// the fence cannot tell: such a check must say 2.
func TestFenceLiveNoBrowser(t *testing.T) {
	needFence(t)
	demoSite(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	const ask, browser = `/usr/bin/curl -sS "$SMOKE_URL"; `, `/no/such/browser 2>/dev/null || exit `
	for script, want := range map[string]int{browser + "1": fenceExitCut, browser + "2": fenceExitCut, ask + browser + "2": fenceExitCut, ask + browser + "1": 1} {
		if code, _, errs := w.run(w.args("run", "live", "/bin/sh", "-c", script)); code != want {
			t.Errorf("%s: exit %d, want %d: %s", script, code, want, errs)
		}
	}
}

// TestFenceLiveHostBlocks: the page before it was whole, and the check is red.
func TestFenceLiveHostBlocks(t *testing.T) {
	needFence(t)
	var asked atomic.Int64
	demoSite(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) > 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusForbidden)
		}
	})
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	code, _, errs := w.run(w.args("run", "live", "/bin/sh", "-c", `for i in 1 2 3 4; do /usr/bin/curl -sf "$SMOKE_URL"; done; exit 1`))
	if code != fenceExitCut || !strings.Contains(errs, "the host blocks this Mac's checks") || asked.Load() != 2 {
		t.Errorf("exit %d after %d requests: %s", code, asked.Load(), errs)
	}
}

func TestFenceLiveAsksTooOften(t *testing.T) {
	needFence(t)
	var asked atomic.Int64
	demoSite(t, func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	w := newFenceWorld(t)
	w.site("")
	w.lane(0o600, "")
	code, _, errs := w.run(w.args("run", "live", "/bin/sh", "-c", fmt.Sprintf(`/usr/bin/curl -s "${SMOKE_URL}?[1-%d]"`, egress.RelayMost+50)))
	if want := fmt.Sprintf("the smoke asks too much of the site: over %d requests", egress.RelayMost); code != 1 || !strings.Contains(errs, want) || asked.Load() != egress.RelayMost {
		t.Errorf("exit %d after %d requests, want 1 and %q: %.300s", code, asked.Load(), want, errs)
	}
	b, _ := os.ReadFile(filepath.Join(w.root, "demo-app", "egress.jsonl"))
	if n := strings.Count(string(b), "\n"); n != egress.RelayMost+1 || !strings.Contains(string(b), `"path":5}`) {
		t.Errorf("%d lines: %.300s", n, b)
	}
}

// TestFenceLiveNpmRefuses: whatever npm says of the files, the site was not
// asked.
func TestFenceLiveNpmRefuses(t *testing.T) {
	needFence(t)
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	w := newFenceWorld(t)
	bin := filepath.Dir(npm)
	w.site(fmt.Sprintf(`"tools": [%q], "path": [%q],`, filepath.Dir(bin), bin))
	w.lane(0o600, "")
	fenceWrite(t, filepath.Join(w.clone, "package.json"), `{"name":"demo","version":"1.0.0"}`) // and no lock file
	for role, want := range map[string]int{"live": fenceExitError, "gate": 1} {
		line := laneFence("", "demo-app")(role, w.clone, true, "true")
		if code, _, errs := w.run(slices.Insert(line[2:], 1, "--lane", w.laneFile())); code != want || !strings.Contains(errs, "npm error") {
			t.Errorf("%s: exit %d, want %d: %s", role, code, want, errs)
		}
	}
}

// TestFenceLiveAfterNpmCI is the command line the executor writes for a
// smoke: the packages come through the registry's proxy, and the relay then
// stands on the same port.
func TestFenceLiveAfterNpmCI(t *testing.T) {
	needFence(t)
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	demoSite(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "the site") })
	w := newFenceWorld(t)
	bin := filepath.Dir(npm)
	w.site(fmt.Sprintf(`"tools": [%q], "path": [%q],`, filepath.Dir(bin), bin))
	w.lane(0o600, "")
	fenceWrite(t, filepath.Join(w.clone, "package.json"), `{"name":"demo","version":"1.0.0"}`)
	fenceWrite(t, filepath.Join(w.clone, "package-lock.json"), `{"name":"demo","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"demo","version":"1.0.0"}}}`)
	line := laneFence("", "demo-app")("live", w.clone, true, "/bin/sh", "-c", `/usr/bin/curl -sS "$SMOKE_URL"; exit 6`)
	if code, out, errs := w.run(slices.Insert(line[2:], 1, "--lane", w.laneFile())); code != 6 || !strings.Contains(out, "the site") {
		t.Errorf("exit %d, want the command's own 6: %s%s", code, out, errs)
	}
}

// TestLiveEnd is the rule in one table: only an answered site has a red.
func TestLiveEnd(t *testing.T) {
	for name, c := range map[string]struct {
		end  liveEnd
		want int
	}{
		"green":                                     {liveEnd{answered: true}, 0},
		"green, a request was dropped":              {liveEnd{answered: true, cut: true}, 0},
		"red":                                       {liveEnd{code: 3, answered: true}, 3},
		"red with the fence's own 124":              {liveEnd{code: 124, answered: true}, 1},
		"red with the fence's own 125":              {liveEnd{code: 125, answered: true}, 1},
		"red, one request had none":                 {liveEnd{code: 3, answered: true, cut: true}, 124},
		"red, the site was never asked":             {liveEnd{code: 3}, 124},
		"it died":                                   {liveEnd{code: -1, answered: true, stopped: true}, 124},
		"it did not end":                            {liveEnd{answered: true, late: true}, 124},
		"it says that it judged nothing":            {liveEnd{code: 2, answered: true}, 124},
		"it asked too often, and is green":          {liveEnd{answered: true, flooded: true}, 1},
		"it tried again and again, with no network": {liveEnd{code: 1, flooded: true, cut: true}, 124},
		"it waits for the site":                     {liveEnd{code: 1, answered: true, late: true, cut: true}, 124},
		"no end, and it never asked":                {liveEnd{late: true}, 124},
		"red, and the host blocks it":               {liveEnd{code: 1, answered: true, blocked: true}, 124},
		"green, and the host blocks it":             {liveEnd{answered: true, blocked: true}, 124},
		"it was ended and says 0":                   {liveEnd{answered: true, stopped: true}, 124},
	} {
		if code, why := c.end.exit(); code != c.want || (why != "") != (code == fenceExitCut || c.end.flooded) {
			t.Errorf("%s: exit %d %q, want %d", name, code, why, c.want)
		}
	}
}
