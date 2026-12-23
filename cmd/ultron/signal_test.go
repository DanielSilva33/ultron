package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func signalStub(t *testing.T, status int) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		seen = append(seen, strings.TrimSpace(bearerOf(r)+" "+r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(body.String())))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"count":1,"item_id":"DEMO-2","filed":true,"held":""}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

const goodConfig = `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry"}`

// A failing check is reported once, as its flag's name, with the agent
// token; what doctor returns is the check's own error either way.
func TestDoctorSignal(t *testing.T) {
	const want = `Bearer ult_agent_test POST /v1/signals {"project":"demo-app","kind":"doctor","fingerprint":"config"}`
	for _, c := range []struct {
		name, cfg string
		args      []string
		status    int
		seen      string
		fails     bool
	}{
		{"a failing check", `{"version":1`, []string{"--config", "--signal", "Demo-App"}, 200, want, true},
		{"a brain that refuses", `{"version":1`, []string{"--config", "--signal", "demo-app"}, 500, want, true},
		{"a passing check", goodConfig, []string{"--config", "--signal", "demo-app"}, 200, "", false},
		{"no --signal", `{"version":1`, []string{"--config"}, 200, "", true},
	} {
		home := t.TempDir()
		writeTokens(t, home)
		if err := os.WriteFile(config.ConfigPath(home), []byte(c.cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		srv, seen := signalStub(t, c.status)
		t.Setenv("ULTRON_HOME", home)
		t.Setenv("ULTRON_BRAIN_URL", srv.URL)
		plain := checkConfig(&bytes.Buffer{})
		err := doctor(c.args)
		if (err != nil) != c.fails || (err != nil && err.Error() != plain.Error()) {
			t.Errorf("%s: doctor returned %v, want the check's own result %v", c.name, err, plain)
		}
		if got := strings.Join(*seen, "; "); got != c.seen {
			t.Errorf("%s: brain saw %q, want %q", c.name, got, c.seen)
		}
	}
}

// A check that is no signal sends nothing, whatever its flag's value.
func TestDoctorSignalTakesOnlyTheListedChecks(t *testing.T) {
	srv, seen := signalStub(t, 200)
	home := t.TempDir()
	writeTokens(t, home)
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("ULTRON_BRAIN_URL", srv.URL)
	fl := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fl.String("parity", "", "")
	if err := fl.Parse([]string{"--parity", "config"}); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	signalDoctor(fl, "demo-app", errors.New("differs"), &out, &errw)
	if len(*seen) != 0 || !strings.Contains(errw.String(), "signal: not reported: --signal goes with one of --healthz") {
		t.Errorf("brain saw %q, stderr %q", *seen, errw.String())
	}
}

// The item check exits 1 on a drift and names ids only; the failure counts
// as a signal of the check.
func TestDoctorItems(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
		status           int
	}{
		{"ok", `{"state":"ok","items":3,"events":9}`, "", 200},
		{"drift", `{"state":"drift","items":3,"events":9,"drifted":22,"ids":["DEMO-1","DEMO-2"]}`, "items: 22 of 3 differ from the journal: DEMO-1, DEMO-2 and 20 more", 200},
		{"refused event", `{"state":"drift","items":3,"events":9,"drifted":1,"ids":["DEMO-1"],"stopped_at":7}`, "the rules refuse the event at seq 7 of DEMO-1", 200},
		{"no answer", `{"error":{"code":"internal","message":"x"}}`, "not compared with the journal", 500},
	} {
		var seen []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.Method+" "+r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == api.ItemsVerifyPath {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
				return
			}
			fmt.Fprint(w, `{"count":1,"held":"protected"}`)
		}))
		defer srv.Close()
		home := t.TempDir()
		writeTokens(t, home)
		t.Setenv("ULTRON_HOME", home)
		t.Setenv("ULTRON_BRAIN_URL", srv.URL)
		err := doctor([]string{"--items", "--signal", "demo-app"})
		wantSeen := "GET /v1/items/verify"
		if c.want == "" && err != nil || c.want != "" && !strings.Contains(fmt.Sprint(err), c.want) {
			t.Errorf("%s: %v; want %q", c.name, err, c.want)
		}
		if c.want != "" {
			wantSeen += "; POST " + api.SignalsPath
		}
		if got := strings.Join(seen, "; "); got != wantSeen {
			t.Errorf("%s: brain saw %q, want %q", c.name, got, wantSeen)
		}
	}
}
