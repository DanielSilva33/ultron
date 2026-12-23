package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGateConfig(t *testing.T) {
	const home = "/Users/alice/uhome"
	b, err := os.ReadFile("../../../deploy/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	u, err := decodeUser(b)
	if err != nil {
		t.Fatal(err)
	}
	g, err := u.GateConfig(home)
	if err != nil {
		t.Fatalf("the example's gate block: %v", err)
	}
	c := g.Checks["demo-app"]["check"]
	if g.Wait != 45*time.Minute || c.Limit != time.Hour || c.Argv[0] != "/bin/sh" || c.Env["GOFLAGS"] != "-p=3" {
		t.Errorf("example: wait %s, check %+v", g.Wait, c)
	}
	// H2: the digest a gate row keeps moves with the command, its env and its limit.
	d := c.Digest()
	env, argv, limit := c, c, c
	env.Env = map[string]string{"GOFLAGS": "-p=4"}
	argv.Argv = append([]string{"/usr/bin/true"}, c.Argv[1:]...)
	limit.Timeout = "1s"
	if len(d) != 64 || d != g.Checks["demo-app"]["check"].Digest() || d == env.Digest() || d == argv.Digest() || d == limit.Digest() {
		t.Errorf("digest %q: want 64 hex digits, stable, and other for another env (%s), argv (%s) and timeout (%s)", d, env.Digest(), argv.Digest(), limit.Digest())
	}
	const ok = `{"checks":{"demo-app":{"check":{"argv":["/bin/true"]}}}}`
	u.Gate = json.RawMessage(ok)
	if g, err = u.GateConfig(home); err != nil || g.Lock != home+"/gate.lock" ||
		g.Wait != DefaultGateLockWait || g.Checks["demo-app"]["check"].Limit != DefaultGateTimeout {
		t.Errorf("defaults: %+v, %v", g, err)
	}
	for _, c := range []struct{ old, new, want string }{
		{`{"checks"`, `{"lock":"gate.lock","checks"`, "gate.lock: "},
		{`{"checks"`, `{"lock_wait":"7h","checks"`, "gate.lock_wait: "},
		{`{"checks"`, `{"shell":"sh -c","checks"`, "unknown field"},
		{`"demo-app"`, `"Demo App"`, "not a project slug"},
		{`"check":`, `"Check!":`, "not a check name"},
		{`["/bin/true"]`, `[]`, ".argv: "},
		{`["/bin/true"]`, `["scripts/check.sh"]`, ".argv: "},
		{`["/bin/true"]`, `"/bin/true --flag"`, "cannot unmarshal string"},
		{`["/bin/true"]`, `["/bin/true"],"env":{"ULTRON_HOME":"/Users/alice/live"}`, `"ULTRON_HOME" cannot be set`},
		{`["/bin/true"]`, `["/bin/true"],"env":{"A=B":"1"}`, "cannot be set"},
		{`["/bin/true"]`, `["/bin/true"],"timeout":"soon"`, ".timeout: "},
		{`["/bin/true"]`, `["/bin/true"],"timeout":"0s"`, ".timeout: "},
	} {
		if strings.Count(ok, c.old) != 1 {
			t.Fatalf("anchor %q", c.old)
		}
		u.Gate = json.RawMessage(strings.Replace(ok, c.old, c.new, 1))
		if _, err := u.GateConfig(home); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error holding %q", c.new, err, c.want)
		}
	}
	u.Gate = nil
	if _, err := u.GateConfig(home); err == nil || !strings.Contains(err.Error(), "no gate block") {
		t.Errorf("no block: %v", err)
	}
}

// ULT-A1 H1: the folder gates make their checkouts in is an absolute path,
// by default under the user's cache folder, never under the config home.
func TestGateWorkFolder(t *testing.T) {
	t.Setenv("HOME", "/Users/alice")
	t.Setenv("XDG_CACHE_HOME", "")
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ block, want, errHas string }{
		{`{"checks":{}}`, filepath.Join(cache, "ultron", "gate"), ""},
		{`{"work":"/Users/alice/gates","checks":{}}`, "/Users/alice/gates", ""},
		{`{"work":"gates","checks":{}}`, "", `gate.work: "gates" is not an absolute path`},
	} {
		g, err := User{Gate: json.RawMessage(c.block)}.GateConfig("/Users/alice/uhome")
		if (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("%s: %v, want an error holding %q", c.block, err, c.errHas)
		}
		if err == nil && g.Work != c.want {
			t.Errorf("%s: work = %q, want %q", c.block, g.Work, c.want)
		}
	}
}

// ULT-A1 M2: the repository a landing is proved in is the operator's words,
// checked when the file is read.
func TestGateRepos(t *testing.T) {
	for _, c := range []struct {
		repo   string
		want   GateRepo
		errHas string
	}{
		{`{"path":"/Users/alice/code/demo-app"}`, GateRepo{Path: "/Users/alice/code/demo-app", Main: "main"}, ""},
		{`{"path":"/r","main":"release/1.x","remote":"git@example.com:alice/demo-app.git"}`, GateRepo{Path: "/r", Main: "release/1.x", Remote: "git@example.com:alice/demo-app.git"}, ""},
		{`{"path":"/r","remote":"https://example.com/alice/demo-app.git"}`, GateRepo{Path: "/r", Main: "main", Remote: "https://example.com/alice/demo-app.git"}, ""},
		{`{"path":"/r","remote":"/srv/demo-app.git"}`, GateRepo{Path: "/r", Main: "main", Remote: "/srv/demo-app.git"}, ""},
		{`{"path":"code/demo-app"}`, GateRepo{}, "gate.repos.demo-app.path"},
		{`{"main":"main"}`, GateRepo{}, "gate.repos.demo-app.path"},
		{`{"path":"/r","main":"-x"}`, GateRepo{}, "gate.repos.demo-app.main"},
		{`{"path":"/r","main":"a..b"}`, GateRepo{}, "gate.repos.demo-app.main"},
		{`{"path":"/r","main":"a:b"}`, GateRepo{}, "gate.repos.demo-app.main"},
		{`{"path":"/r","remote":"ext::sh -c true"}`, GateRepo{}, "gate.repos.demo-app.remote"},
		{`{"path":"/r","remote":"--upload-pack=x"}`, GateRepo{}, "gate.repos.demo-app.remote"},
		{`{"path":"/r","remote":"http://example.com/demo-app.git"}`, GateRepo{}, "gate.repos.demo-app.remote"},
		{`{"path":"/r","remote":"https://alice:pw@example.com/demo-app.git"}`, GateRepo{}, "a password does not belong in config.json"},
		{`{"path":"/r","branch":"main"}`, GateRepo{}, "unknown field"},
	} {
		g, err := User{Gate: json.RawMessage(`{"checks":{},"repos":{"demo-app":` + c.repo + `}}`)}.GateConfig("/Users/alice/uhome")
		if (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("%s: %v, want an error holding %q", c.repo, err, c.errHas)
			continue
		}
		if err != nil {
			continue
		}
		if r, err := g.Repo("demo-app"); err != nil || r != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.repo, r, err, c.want)
		}
		if _, err := g.Repo("other-app"); err == nil || !strings.Contains(err.Error(), "no entry for project other-app") {
			t.Errorf("a project without a repository: %v", err)
		}
	}
}
