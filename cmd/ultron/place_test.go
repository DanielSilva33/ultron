package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func brainBlock(t *testing.T, home, block string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.ConfigPath(home), []byte(`{"brain": `+block+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBrainURL(t *testing.T) {
	user := t.TempDir()
	first, second := filepath.Join(user, ".config", "ultron"), filepath.Join(user, "second")
	t.Setenv("HOME", user)
	t.Setenv("ULTRON_BRAIN_URL", "")
	t.Setenv("ULTRON_HOME", "")
	want := func(url string) {
		t.Helper()
		if got := brainURL(); got != url {
			t.Errorf("brainURL is %s, want %s", got, url)
		}
	}
	want("http://127.0.0.1:7730")
	brainBlock(t, first, `{"port": "x"}`)
	want("http://127.0.0.1:7730")
	t.Setenv("ULTRON_HOME", second)
	brainBlock(t, second, `{"port": 7830}`)
	want("http://127.0.0.1:7830")
	// Its token must not go to the first brain for a typo in its config.
	brainBlock(t, second, `{"prot": 7830}`)
	want("http://127.0.0.1:1")
	t.Setenv("ULTRON_BRAIN_URL", "http://127.0.0.1:9999")
	want("http://127.0.0.1:9999")
}

func TestNoLiteralBrainAddress(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(b); !strings.HasSuffix(f, "_test.go") && (strings.Contains(s, "//127.0.0.1:7730") || strings.Contains(s, "@127.0.0.1:5440")) {
			t.Errorf("%s names the first brain's address: use brainURL or placeOf", f)
		}
	}
}

// By choice, a day found by words alone is not kept as a degraded one.
func TestProbeWithoutVectorsByChoice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	brainBlock(t, home, `{"vector_search": false}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"day":"2026-12-21","found":0,"degraded":"no-vector","pieces":[]}`))
	}))
	defer srv.Close()
	var out strings.Builder
	if err := probeCheck(t.Context(), &brainclient.Client{BaseURL: srv.URL}, home, "demo-app", time.Now(), &out); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(probesPath(home)); err != nil || strings.Contains(string(b)+out.String(), "degraded") {
		t.Errorf("%s%s%v", out.String(), b, err)
	}
}

func TestVectorSearchOffIsAChoice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		t.Errorf("a check of files ran docker %q", args)
		return "", nil
	})
	// A model that is not there says nothing about what the person wants.
	if s := vectorLine(config.DefaultPlace, home); strings.Contains(s, "choice") || !strings.Contains(s, "not set") || !strings.Contains(s, "(warning)") || withoutVectors(home, "no-vector") {
		t.Errorf("a home that says nothing: %s", s)
	}
	brainBlock(t, home, `{"vector_search": false}`)
	if s := vectorLine(placeOf(home), home); !strings.Contains(s, "by words, a choice") || !withoutVectors(home, "no-vector") {
		t.Errorf("turned off: %s", s)
	}
	if withoutVectors(home, "no-vector,no-rerank") || withoutVectors(home, "no-rerank") {
		t.Error("another fault is read as the choice")
	}
	brainBlock(t, home, `{"vector_search": true}`)
	if s := vectorLine(placeOf(home), home); !strings.Contains(s, "missing") || withoutVectors(home, "no-vector") {
		t.Errorf("asked for, with no model: %s", s)
	}
	brainBlock(t, home, `{}`)
	if err := os.MkdirAll(filepath.Dir(config.EmbedModelPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.EmbedModelPath(home), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := vectorLine(placeOf(home), home); !strings.Contains(s, "by meaning and by words, brain.vector_search and its model are there") || withoutVectors(home, "no-vector") {
		t.Errorf("a home with the model: %s", s)
	}
}

// A second home's loop has its own label, command and log, and is told its
// home; without names of its own it would take the first one's label.
func TestLaneServiceOfASecondHome(t *testing.T) {
	w := newServiceWorld(t)
	second := filepath.Join(w.user, "second")
	if err := os.Rename(w.home, second); err != nil {
		t.Fatal(err)
	}
	w.home = second
	w.do(false, "needs a project of its own", "", "install", "demo-app")
	brainBlock(t, second, `{"project": "trial", "subnet": "10.221.0.16/28", "port": 7830, "postgres_port": 5540}`)
	w.do(false, "ultron-trial is not there to run", "", "install", "demo-app")
	w.write(filepath.Join(w.user, ".local/bin/ultron-trial"), "#!/bin/sh\n", 0o755)
	// A copied block: the label would be the other home's, whatever the verb.
	owner := filepath.Join(w.user, ".local/share/ultron-trial/owner")
	if err := os.MkdirAll(filepath.Dir(owner), 0o755); err != nil {
		t.Fatal(err)
	}
	w.write(owner, w.user+"\n", 0o644)
	w.launchd.calls = nil
	for _, verb := range []string{"install", "start", "stop", "restart", "remove"} {
		w.do(false, "belongs to the Ultron home "+w.user, "", verb, "demo-app")
	}
	if len(w.launchd.calls) != 0 {
		t.Fatalf("launchctl %q", w.launchd.calls)
	}
	// Its home is gone: what it left can be ended, and nothing new started.
	w.write(owner, filepath.Join(w.user, "gone")+"\n", 0o644)
	for _, verb := range []string{"install", "start", "restart"} {
		w.do(false, "is not there", "", verb, "demo-app")
	}
	for _, verb := range []string{"stop", "remove"} {
		if err := laneServiceCmd(second, []string{verb, "demo-app"}, w.launchd.ctl, nil, os.Stderr); err != nil && strings.Contains(err.Error(), "belongs to") {
			t.Errorf("%s: %v", verb, err)
		}
	}
	w.write(owner, second+"\n", 0o644)
	if err := laneServiceCmd(second, []string{"install", "demo-app"}, w.launchd.ctl, nil, os.Stderr); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(w.user, "Library/LaunchAgents/dev.ultron-trial.lane.demo-app.plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>dev.ultron-trial.lane.demo-app</string>", "/second</string>", "/.local/bin/ultron-trial</string>", "/ultron-trial-lane-demo-app.log</string>"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the plist has no %s", want)
		}
	}
}

// launchd starts the loop in the login home, whatever HOME the install had:
// its default home is then the login home's.
func TestLaneServiceOfAnotherLoginHome(t *testing.T) {
	was := loginHome
	t.Cleanup(func() { loginHome = was })
	user := "/Users/alice/other"
	t.Setenv("HOME", user)
	for _, home := range []string{filepath.Join(user, ".config", "ultron"), filepath.Join(user, "second")} {
		s := laneService{home: home, userHome: user, project: "demo-app"}
		for login, want := range map[string]int{"/Users/alice": 1, user: 0, "": 0} {
			loginHome = func() string { return login }
			b, err := s.filled("/bin/ultron")
			if n := strings.Count(string(b), "<key>HOME</key>\n\t\t<string>"+user+"</string>"); err != nil || n != want || strings.Contains(string(b), "__") {
				t.Errorf("%s, login home %q: names its HOME %d times, want %d, %v\n%s", home, login, n, want, err, b)
			}
			if n := strings.Count(string(b), "<key>EnvironmentVariables</key>"); n > 1 {
				t.Errorf("%s, login home %q: %d environments", home, login, n)
			}
			if out, err := exec.Command("/usr/bin/plutil", "-lint", writeTemp(t, b)).CombinedOutput(); runtime.GOOS == "darwin" && err != nil {
				t.Errorf("%v\n%s", err, out)
			}
		}
	}
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "job.plist")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The watch of an install gives this check ten seconds and goes back when it
// is late: a Docker that hangs must not cost a good binary.
func TestDoctorConfigAsksNoDocker(t *testing.T) {
	m := newMac(t)
	putFile(t, config.EmbedModelPath(m.home), "", 0o600)
	if err := config.SetVectorSearch(m.home, true); err != nil {
		t.Fatal(err)
	}
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		t.Errorf("doctor --config ran docker %q", args)
		return "", nil
	})
	var out strings.Builder
	if err := checkConfig(&out); err != nil || !strings.Contains(out.String(), "vector search: by meaning") {
		t.Errorf("%v\n%s", err, out.String())
	}
}
