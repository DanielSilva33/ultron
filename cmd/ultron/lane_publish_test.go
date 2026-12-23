package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// TestLaneLandLeavesTheExecutorItsConflict: by hand the verdict is posted
// here, in the loop by the executor, whose journal has it first.
func TestLaneLandLeavesTheExecutorItsConflict(t *testing.T) {
	home, repo, _ := publishHome(t, "")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	add := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "a.txt")
		git("commit", "-q", "-m", "Add a.txt")
		return git("rev-parse", "HEAD")
	}
	tip := git("rev-parse", "HEAD")
	head := add("one\n")
	git("reset", "-q", "--hard", tip)
	add("two\n")
	for _, class := range []domain.Class{domain.ClassEdge, domain.ClassAgent} {
		if err := config.WriteSecret(config.TokenPath(home, class), []byte("planted\n")); err != nil {
			t.Fatal(err)
		}
	}
	until, posts := time.Now().Add(time.Hour), 0
	brain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch {
		case q.Method != http.MethodGet:
			posts++
			_, _ = w.Write([]byte("{}"))
		case strings.HasSuffix(q.URL.Path, "/verdict"):
			_ = json.NewEncoder(w).Encode(api.GateHead{Project: "demo-app", State: string(domain.ItemReview), SHA: head, Outcome: "green"})
		default:
			_ = json.NewEncoder(w).Encode(api.ItemDetail{Item: api.Item{ID: "DEMO-1", LaneUntil: &until}})
		}
	}))
	defer brain.Close()
	var out bytes.Buffer
	for want, land := range []func() error{
		func() error { return executorLand(home, brain.URL, &out)(t.Context(), "DEMO-1", head, "reviewer", 0) },
		func() error { return laneLand(t.Context(), home, brain.URL, "DEMO-1", head, "reviewer", nil, &out) },
	} {
		err := land()
		if stop := (*lane.StopError)(nil); !errors.As(err, &stop) || !stop.Conflict || posts != want {
			t.Errorf("%v after %d verdicts, want a conflict after %d", err, posts, want)
		}
	}
}

// publishHome is an Ultron home whose lane works on a real repository. more
// goes into its entry of lane.json.
func publishHome(t *testing.T, more string) (home, repo, dir string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo, dir = filepath.Join(base, "home"), filepath.Join(base, "code", "demo-app"), filepath.Join(base, "lane", "demo-app")
	for _, d := range []string{home, repo, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTokens(t, home)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "Alice"}, {"config", "user.email", "alice@example.com"},
		{"commit", "-q", "--allow-empty", "-m", "Start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg, err := json.Marshal(map[string]any{"version": 1, "roots": []string{filepath.Dir(repo)}, "host": map[string]string{"name": "mac-1", "kind": "mac"},
		"never_publish": []string{"example-org", "other-org"},
		"default_tier":  "telemetry", "gate": map[string]any{"checks": map[string]any{}, "repos": map[string]any{"demo-app": map[string]string{"path": repo}}}})
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{config.ConfigPath(home): string(cfg),
		config.LanePath(home): fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": %q%s}}}`, filepath.Dir(dir), repo, more)} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, repo, dir
}

const demoAddress = `, "publish": "https://github.com/alice/demo-app"`

// TestOnlyAPublishedProjectHidesThisMac: the executor's heads are judged as
// public ones where lane.json has an address, and nowhere else.
func TestOnlyAPublishedProjectHidesThisMac(t *testing.T) {
	for more, want := range map[string]bool{"": false, demoAddress: true} {
		home, _, _ := publishHome(t, more)
		l, err := config.LoadLane(config.LanePath(home))
		if err != nil {
			t.Fatal(err)
		}
		if _, repo, err := laneRepo(t.Context(), home, l, "demo-app"); err != nil || (repo.Public != nil) != want {
			t.Errorf("with %q: %+v, %v", more, repo.Public, err)
		}
	}
}

// TestOnlyItsProjectHasACoauthor: the executor gets the one
// of lane.json, and a bad one stops it.
func TestOnlyItsProjectHasACoauthor(t *testing.T) {
	for more, want := range map[string]string{"": "", `, "coauthor": "Helper Bot <bot@example.com>"`: "Helper Bot <bot@example.com>"} {
		home, _, _ := publishHome(t, more)
		l, err := config.LoadLane(config.LanePath(home))
		if err != nil {
			t.Fatal(err)
		}
		if _, repo, err := laneRepo(t.Context(), home, l, "demo-app"); err != nil || repo.Coauthor != want {
			t.Errorf("with %q: %q, %v", more, repo.Coauthor, err)
		}
	}
	home, _, _ := publishHome(t, `, "coauthor": "Helper Bot"`)
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := laneRepo(t.Context(), home, l, "demo-app"); err == nil || !strings.Contains(err.Error(), "projects.demo-app.coauthor") {
		t.Errorf("a bad one: %v", err)
	}
}

// TestLaneStartsLooksAtTheRepository: a repository that no executor would
// open does not end the one that runs.
func TestLaneStartsLooksAtTheRepository(t *testing.T) {
	home, repo, _ := publishHome(t, "")
	if err := laneStarts(home, "demo-app"); err != errNoHold7d {
		t.Errorf("a good repository: %v", err)
	}
	for more, want := range map[string]string{`, "research": ["content"], "models": {"research": "haiku"}`: errNoHold7d.Error(),
		`, "research": ["../content"]`: ".research: ", `, "models": {"research": "--x"}`: ".models: "} {
		home, _, _ := publishHome(t, more)
		if err := laneStarts(home, "demo-app"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", more, err, want)
		}
	}
	cmd := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://github.com/alice/demo-app")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := laneStarts(home, "demo-app"); err == nil || !strings.Contains(err.Error(), "has a remote") {
		t.Errorf("a repository with a remote: %v", err)
	}
}

// TestABadAddressStopsNoStop: the four that would publish refuse it, a stop, a
// resume and the hard halt do not read it.
func TestABadAddressStopsNoStop(t *testing.T) {
	home, _, dir := publishHome(t, `, "publish": "https://github.com/example-org/demo-app"`)
	const why = "is the company's organisation"
	var out bytes.Buffer
	for _, args := range [][]string{{"stop", "demo-app"}, {"resume", "demo-app"}} {
		if err := laneFiles(home, args, time.Now(), noLaunchd, nil, &out); err != nil {
			t.Errorf("lane %s: %v", args[0], err)
		}
	}
	session := exec.Command("/bin/sleep", "60")
	session.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := session.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	go func() { gone <- session.Wait() }()
	defer func() { _ = syscall.Kill(-session.Process.Pid, syscall.SIGKILL) }()
	pid := session.Process.Pid
	if err := (lane.Journal{Path: filepath.Join(dir, "journal.jsonl")}).Append(lane.Entry{At: time.Now(), Kind: lane.EntryStart, Item: "DEMO-1", Session: "s", PID: pid, Born: lane.Born(pid)}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := haltCmd(home, []string{"--hard"}, time.Now(), &out); err != nil || !strings.Contains(out.String(), "killed its session") {
		t.Errorf("halt --hard: %v %s", err, out.String())
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the session lives")
	}

	out.Reset()
	if err := laneFiles(home, []string{"status"}, time.Now(), noLaunchd, nil, &out); err != nil || !strings.Contains(out.String(), why) {
		t.Errorf("status: %v %s", err, out.String())
	}
	if err := lanePublish(t.Context(), home, []string{"demo-app"}, &out); err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("publish: %v", err)
	}
	if err := laneRun(t.Context(), home, []string{"--project", "demo-app", "--once"}, &out); err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("run: %v", err)
	}
	brain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != http.MethodGet {
			t.Errorf("the landing went on to %s %s", q.Method, q.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(api.GateHead{Project: "demo-app"})
	}))
	defer brain.Close()
	for _, class := range []domain.Class{domain.ClassEdge, domain.ClassAgent} {
		if err := config.WriteSecret(config.TokenPath(home, class), []byte("planted\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := laneLand(t.Context(), home, brain.URL, "DEMO-1", "", "", nil, &out); err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("land: %v", err)
	}
}

// TestARunningExecutorReadsWhoIsRefused: what it may send to is judged by the
// files as they are at each send.
func TestARunningExecutorReadsWhoIsRefused(t *testing.T) {
	home, _, _ := publishHome(t, demoAddress)
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		t.Fatal(err)
	}
	p, err := publisher(home, l, "demo-app", lane.Repo{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, old, new, want string }{
		{config.ConfigPath(home), `"other-org"`, `"other-org","Alice"`, "is the company's organisation"},
		{config.ConfigPath(home), `"never_publish"`, `"never_published"`, "never_publish cannot be read"},
		{config.LanePath(home), "alice/demo-app", "bob/demo-app", "another address"},
		{config.LanePath(home), "https://github.com/alice/demo-app", "", "another address"},
		{config.LanePath(home), `{"root"`, `{"rot"`, "unknown field"},
	} {
		if err := p.Allowed(); err != nil {
			t.Fatalf("the files as they were: %v", err)
		}
		was, err := os.ReadFile(c.path)
		if err != nil || strings.Count(string(was), c.old) != 1 {
			t.Fatalf("%s holds %q %d times, %v", filepath.Base(c.path), c.old, strings.Count(string(was), c.old), err)
		}
		for _, text := range []string{strings.Replace(string(was), c.old, c.new, 1), string(was)} {
			if err := os.WriteFile(c.path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := p.Allowed(); text != string(was) && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%s to %s: %v, want %q", c.old, c.new, err, c.want)
			}
		}
	}
}

// TestLaneLandTakesOnlyTheLanesHeadWherePublished: this verb opens its own
// repository, so it must know itself that what lands is published.
func TestLaneLandTakesOnlyTheLanesHeadWherePublished(t *testing.T) {
	const why = "is not the head the lane wrote for DEMO-1"
	for more, want := range map[string]bool{"": false, demoAddress: true} {
		home, repo, _ := publishHome(t, more)
		git := func(args ...string) string {
			t.Helper()
			out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		tip := git("rev-parse", "HEAD")
		byHand := git("commit-tree", "-p", tip, "-m", "By hand", tip+"^{tree}")
		until := time.Now().Add(time.Hour)
		// This brain takes no verdict: without an address the landing gets as
		// far as posting one, and no further.
		brain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			switch {
			case q.Method != http.MethodGet:
				w.WriteHeader(http.StatusConflict)
			case strings.HasSuffix(q.URL.Path, "/verdict"):
				_ = json.NewEncoder(w).Encode(api.GateHead{Project: "demo-app", State: string(domain.ItemReview), SHA: byHand, Outcome: "green", Pos: 1})
			default:
				_ = json.NewEncoder(w).Encode(api.ItemDetail{Item: api.Item{ID: "DEMO-1", LaneUntil: &until}})
			}
		}))
		for _, class := range []domain.Class{domain.ClassEdge, domain.ClassAgent} {
			if err := config.WriteSecret(config.TokenPath(home, class), []byte("planted\n")); err != nil {
				t.Fatal(err)
			}
		}
		var out bytes.Buffer
		err := laneLand(t.Context(), home, brain.URL, "DEMO-1", byHand, "reviewer", nil, &out)
		brain.Close()
		if err == nil || strings.Contains(err.Error(), why) != want {
			t.Errorf("with %q: %v", more, err)
		}
		if !want && !strings.Contains(err.Error(), "409") {
			t.Errorf("with no address it ended before its verdict: %v", err)
		}
		if now := git("rev-parse", "refs/heads/main"); now != tip {
			t.Errorf("with %q: main moved to %s", more, now)
		}
	}
}
