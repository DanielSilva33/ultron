package fence

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden profile")

func aliceSpec() Spec {
	return Spec{
		Role:    RoleGate,
		Home:    "/Users/alice",
		Deny:    []string{"/Users/alice/.config/ultron"},
		Repo:    "/Users/alice/www/demo-app",
		Dir:     "/Users/alice/Library/Caches/ultron/gate/demo-app/check-1",
		Run:     "/Users/alice/.local/share/ultron/lane/demo-app/run/gate-1",
		Cache:   "/Users/alice/.local/share/ultron/lane/demo-app/cache",
		Tools:   []string{"/Users/alice/.nvm/versions/node/v24.0.0"},
		Path:    []string{"/Users/alice/.nvm/versions/node/v24.0.0/bin"},
		Read:    []string{"/Users/alice/www/shared-lib"},
		Ports:   Ports{First: 4310, Count: 2},
		Proxy:   49152,
		Browser: "/Users/alice/.local/share/ultron/browsers/chromium_headless_shell-1234",
		Author:  Author{Name: "Alice", Email: "alice@example.com"},
	}
}

// The whole profile of one start, rule by rule and in order: the last rules
// win, so a reordering is a change of the wall.
func TestProfileGolden(t *testing.T) {
	got, err := aliceSpec().Profile()
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/gate.sb"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("profile differs from %s (go test -update rewrites it):\n%s", golden, got)
	}
}

// Deny by default covers every mach service, the Keychain's among them: no
// role's profile opens one, or any network beyond the loopback ports.
func TestProfileOpensNoService(t *testing.T) {
	for role := range grants {
		s := aliceSpec()
		s.Role = role
		p, err := s.Profile()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(p, "(version 1)\n(deny default)\n") {
			t.Errorf("%s: the profile does not start by denying", role)
		}
		// The browser's two rules, and only for a role that writes: one port
		// name of its own, one power-management client.
		for _, rule := range []string{
			"(allow mach-register mach-lookup (global-name-regex #\"" + browserPort + "\"))\n",
			"(allow iokit-open-user-client (iokit-user-client-class \"RootDomainUserClient\"))\n",
		} {
			if got := strings.Count(p, rule); got != map[bool]int{true: 1}[grants[role].write] {
				t.Errorf("%s: %d of %s", role, got, rule)
			}
			p = strings.ReplaceAll(p, rule, "")
		}
		for _, open := range []string{"mach-lookup", "mach-register", "(allow default)", "(allow network*", `"*:`, "iokit", "ipc-posix", "unix-socket"} {
			if strings.Contains(p, open) {
				t.Errorf("%s: the profile holds %q", role, open)
			}
		}
		if got := strings.Contains(p, "\n; browser\n"); got != (role == RoleGate || role == RoleWriter || role == RoleLive) {
			t.Errorf("%s: browser rules present = %v", role, got)
		}
	}
}

func TestValidateRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Spec)
		want string
	}{
		{"role", func(s *Spec) { s.Role = "root" }, `"root" is not a role`},
		{"relative", func(s *Spec) { s.Dir = "clone" }, `dir: "clone" is not a clean absolute path`},
		{"dot dot", func(s *Spec) { s.Cache = "/Users/alice/x/../.ssh" }, `cache: "/Users/alice/x/../.ssh" is not a clean absolute path`},
		{"root", func(s *Spec) { s.Read = []string{"/"} }, `read: "/" is not a clean absolute path below /`},
		{"quote", func(s *Spec) { s.Dir = `/Users/alice/a")(allow default)("` }, "holds a character a profile cannot carry"},
		{"newline", func(s *Spec) { s.Tools = []string{"/opt/tool\n(allow default)"} }, "holds a character a profile cannot carry"},
		{"no deny", func(s *Spec) { s.Deny = nil }, "no Ultron home to close"},
		{"dir in project", func(s *Spec) { s.Dir = s.Repo + "/.worktrees/x" }, "is inside the project folder /Users/alice/www/demo-app, which stays read-only"},
		{"dir is project", func(s *Spec) { s.Dir = s.Repo }, "is inside the project folder"},
		{"cache holds project", func(s *Spec) { s.Cache = "/Users/alice/www" }, "holds the project folder"},
		{"dir is home", func(s *Spec) { s.Dir = s.Home }, "dir /Users/alice holds the home folder"},
		{"read holds home", func(s *Spec) { s.Read = []string{"/Users"} }, "read /Users holds the home folder"},
		{"tools is home", func(s *Spec) { s.Tools = []string{"/Users/alice"} }, "tools /Users/alice holds the home folder"},
		{"dir in Ultron home", func(s *Spec) { s.Dir = "/Users/alice/.config/ultron/spool" }, "overlaps /Users/alice/.config/ultron, which is always closed"},
		{"read holds Ultron home", func(s *Spec) { s.Read = []string{"/Users/alice/.config"} }, "read /Users/alice/.config overlaps /Users/alice/.config/ultron"},
		{"read ssh", func(s *Spec) { s.Read = []string{"/Users/alice/.ssh"} }, "overlaps /Users/alice/.ssh, which is always closed"},
		{"tools in keychains", func(s *Spec) { s.Tools = []string{"/Users/alice/Library/Keychains/x"} }, "overlaps /Users/alice/Library/Keychains"},
		{"run in Claude home", func(s *Spec) { s.Run = "/Users/alice/.claude/run" }, "overlaps the Claude home"},
		{"read Claude state", func(s *Spec) { s.Read = []string{"/Users/alice/.claude.json"} }, "overlaps the Claude home"},
		{"dir in tools", func(s *Spec) { s.Dir = s.Tools[0] + "/lib/x" }, "overlaps tools /Users/alice/.nvm/versions/node/v24.0.0, which stays read-only"},
		{"dir holds read", func(s *Spec) { s.Read = []string{s.Dir + "/lib"} }, "/lib, which stays read-only"},
		{"cache in read", func(s *Spec) { s.Read = []string{"/Users/alice/.local/share/ultron"} }, "overlaps read /Users/alice/.local/share/ultron, which stays read-only"},
		{"read gh", func(s *Spec) { s.Read = []string{"/Users/alice/.config/gh"} }, "read /Users/alice/.config/gh overlaps /Users/alice/.config/gh, which is always closed"},
		{"read aws", func(s *Spec) { s.Read = []string{"/Users/alice/.aws/config"} }, "overlaps /Users/alice/.aws, which is always closed"},
		{"read netrc", func(s *Spec) { s.Read = []string{"/Users/alice/.netrc"} }, "overlaps /Users/alice/.netrc, which is always closed"},
		{"tools in application support", func(s *Spec) { s.Tools = append(s.Tools, "/Users/alice/Library/Application Support/x") }, "overlaps /Users/alice/Library/Application Support, which is always closed"},
		{"read every project", func(s *Spec) { s.Read = []string{"/Users/alice/www"} }, "read /Users/alice/www holds the folder of every project, /Users/alice/www"},
		{"tools hold the project's neighbours", func(s *Spec) { s.Repo, s.Tools = "/Users/alice/code/demo-app", []string{"/Users/alice/code"} }, "holds the folder of every project, /Users/alice/code"},
		{"read www, the project is elsewhere", func(s *Spec) { s.Repo, s.Read = "/Users/alice/code/demo-app", []string{"/Users/alice/www"} }, "holds the folder of every project, /Users/alice/www"},
		{"repo is ssh", func(s *Spec) { s.Repo = "/Users/alice/.ssh" }, "repo /Users/alice/.ssh overlaps /Users/alice/.ssh, which is always closed"},
		{"repo in Ultron home", func(s *Spec) { s.Repo = s.Deny[0] + "/x" }, "/x overlaps "},
		{"repo is home", func(s *Spec) { s.Repo = "/Users/alice" }, "repo /Users/alice holds the home folder"},
		{"repo in Claude home", func(s *Spec) { s.Repo = "/Users/alice/.claude/projects" }, "repo /Users/alice/.claude/projects overlaps the Claude home"},
		{"repo is every project", func(s *Spec) { s.Repo = "/Users/alice/www" }, "repo /Users/alice/www holds the folder of every project"},
		{"path outside tools", func(s *Spec) { s.Path = []string{"/opt/homebrew/bin"} }, "path /opt/homebrew/bin is in no tools folder"},
		{"low port", func(s *Spec) { s.Ports.First = 80 }, "ports: want 1 to 100 ports from 1024 up"},
		{"too many ports", func(s *Spec) { s.Ports.Count = 101 }, "ports: want 1 to 100 ports"},
		{"port overflow", func(s *Spec) { s.Ports = Ports{First: 65530, Count: 10} }, "ports: want 1 to 100 ports"},
		{"the brain's port", func(s *Spec) { s.Ports = Ports{First: 7700, Count: 31} }, "ports: 7700-7730 holds 7730, a port of Ultron's own"},
		{"the database's port", func(s *Spec) { s.Ports = Ports{First: 5440, Count: 1} }, "holds 5440, a port of Ultron's own"},
		{"this home's brain", func(s *Spec) { s.Own = []int{7830, 5540}; s.Ports = Ports{First: 7800, Count: 31} }, "ports: 7800-7830 holds 7830, a port of Ultron's own"},
		{"this home's database", func(s *Spec) { s.Own = []int{7830, 5540}; s.Ports = Ports{First: 5540, Count: 1} }, "holds 5540, a port of Ultron's own"},
		{"the test database's port", func(s *Spec) { s.Ports = Ports{First: 5441, Count: 5} }, "holds 5441, a port of Ultron's own"},
		{"a port the system hands out", func(s *Spec) { s.Ports = Ports{First: 49150, Count: 3} }, "ports: 49150-49152 reaches the range the system hands out, from 49152"},
		{"no proxy", func(s *Spec) { s.Proxy = 0 }, "proxy port 0"},
	} {
		s := aliceSpec()
		c.edit(&s)
		if _, err := s.Profile(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	for _, p := range []Ports{{7631, 99}, {7731, 100}, {5442, 10}, {49052, 100}} {
		s := aliceSpec()
		s.Ports = p
		if err := s.Validate(); err != nil {
			t.Errorf("ports %s: %v", p, err)
		}
	}
	if err := aliceSpec().Validate(); err != nil {
		t.Errorf("the good spec: %v", err)
	}
}

// The environment holds the listed names and no other, and the login only
// for a role that runs a session.
func TestEnvIsAllowlistOnly(t *testing.T) {
	t.Setenv("FENCE_AMBIENT", "canary-ambient")
	for role, g := range grants {
		s := aliceSpec()
		s.Role = role
		var names []string
		for _, kv := range s.Env("canary-login") {
			k, v, _ := strings.Cut(kv, "=")
			names = append(names, k)
			if !slices.Contains(EnvNames, k) {
				t.Errorf("%s: %s is not on the list", role, k)
			}
			if k == "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB" && v != "1" { // any other value leaves the login in what claude starts
				t.Errorf("%s: %s = %q", role, k, v)
			}
			if strings.Contains(v, "canary-ambient") {
				t.Errorf("%s: %s carries the caller's variable", role, k)
			}
			if (k == "CLAUDE_CODE_OAUTH_TOKEN") != strings.Contains(v, "canary-login") {
				t.Errorf("%s: %s = %q", role, k, v)
			}
		}
		if got := slices.Contains(names, "CLAUDE_CODE_OAUTH_TOKEN"); got != g.login {
			t.Errorf("%s: login in the environment = %v, want %v", role, got, g.login)
		}
		want := len(EnvNames)
		if !g.login {
			want--
		}
		if g.web {
			want -= 4 // GIT_AUTHOR_*, GIT_COMMITTER_*
		}
		if s := strings.Join(s.Env("canary-login"), "\n"); (strings.Contains(s, "alice@example.com") || strings.Contains(s, "=Alice")) == g.web {
			t.Errorf("%s, with the open web %v: the author is in the environment, or is missing", role, g.web)
		}
		if role != RoleLive {
			want -= 2 // SMOKE_URL, SMOKE_WALK
		}
		// The relay's address is of this machine: a smoke that chooses by it takes the full walk.
		if light := slices.Contains(s.Env(""), "SMOKE_WALK=light"); light != (role == RoleLive) {
			t.Errorf("%s: SMOKE_WALK=light is set = %v", role, light)
		}
		if len(names) != want {
			t.Errorf("%s: %d variables, want %d", role, len(names), want)
		}
		if slices.ContainsFunc(s.Env(""), func(kv string) bool { return strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") }) {
			t.Errorf("%s: an empty login is set", role)
		}
	}
	s := aliceSpec()
	want := "PATH=/Users/alice/.nvm/versions/node/v24.0.0/bin:" + SystemPath
	if env := s.Env(""); env[0] != want || !slices.Contains(env, "HOME="+s.Run+"/home") || !slices.Contains(env, "HTTPS_PROXY=http://127.0.0.1:49152") || !slices.Contains(env, "ULTRON_PORTS=4310-4311") {
		t.Errorf("env = %q", env)
	}
}

func TestRoles(t *testing.T) {
	if _, err := ParseRole("lane"); err == nil || !strings.Contains(err.Error(), "is not a role") {
		t.Errorf("err = %v", err)
	}
	for role, want := range map[Role]string{RoleWriter: "api.anthropic.com false", RoleGate: " false",
		RoleReviewer: "api.anthropic.com false", RoleResearch: "api.anthropic.com true", RolePlanner: "api.anthropic.com false", RoleLive: " false"} {
		r, err := ParseRole(string(role))
		if err != nil {
			t.Fatal(err)
		}
		hosts, web := r.Egress()
		if got := strings.Join(hosts, " ") + map[bool]string{true: " true", false: " false"}[web]; got != want {
			t.Errorf("%s: egress = %q, want %q", role, got, want)
		}
	}
}
