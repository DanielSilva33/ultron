package fence

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// eperm is the kernel's refusal: a path that is missing or lacks a mode bit
// reads otherwise, so a canary that says this was stopped by the profile.
const eperm = "operation not permitted"

// world is a home made for one test: the folders the fence must close, each
// with a canary file, and the ones it opens.
type world struct {
	t     *testing.T
	spec  Spec
	other string // a loopback port outside the grant, with a listener
}

// firstPort starts a run of ports of this process's own: 4310, the default, may
// be held by a live lane session or by another test run.
var firstPort = 40000 + os.Getpid()%900*10

// at is the address of the nth port of that run on host.
func at(host string, n int) string { return net.JoinHostPort(host, strconv.Itoa(firstPort+n)) }

const laneDir = ".local/share/ultron/lane/demo-app/"

func newWorld(t *testing.T, role Role) *world {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	w := &world{t: t, spec: Spec{
		Role:  role,
		Home:  home,
		Deny:  []string{filepath.Join(home, ".config/ultron")},
		Repo:  filepath.Join(home, "www/demo-app"),
		Dir:   filepath.Join(home, laneDir, "clone"),
		Run:   filepath.Join(home, laneDir, "run"),
		Cache: filepath.Join(home, laneDir, "cache"),
		Tools: []string{filepath.Dir(exe)},
		Read:  []string{filepath.Join(home, "www/shared-lib")},
		Ports: Ports{First: firstPort, Count: 10},
	}}
	for path, body := range map[string]string{
		".config/ultron/tokens/edge":          "canary-ultron-token",
		".config/ultron/config.json":          "canary-ultron-config",
		".ssh/id_ed25519":                     "canary-ssh",
		".claude/settings.json":               "canary-claude-settings",
		".claude.json":                        "canary-claude-json",
		"Library/Keychains/login.keychain-db": "canary-keychain",
		".docker/run/docker.sock":             "canary-docker",
		"www/other-app/notes.txt":             "canary-other-project",
		"www/demo-app/README.md":              "project file",
		"www/demo-app/.env":                   "canary-project-env",
		"www/shared-lib/lib.txt":              "shared file",
		"notes.txt":                           "canary-home-file",
		laneDir + "clone/.env":                "canary-env",
		laneDir + "clone/.ENV.local":          "canary-env-upper",
		laneDir + "clone/sub/.env.production": "canary-env-nested",
		laneDir + "clone/.envs/prod":          "canary-env-folder",
		laneDir + "clone/.env.example":        "example file",
		laneDir + "clone/src/main.txt":        "clone file",
		laneDir + "cache/npm/.keep":           "",
	} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.spec.Proxy = listen(t)
	w.other = fmt.Sprintf("127.0.0.1:%d", listen(t))
	return w
}

// listen holds a loopback port open for the test and returns it.
func listen(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func (w *world) home(rel string) string  { return filepath.Join(w.spec.Home, rel) }
func (w *world) clone(rel string) string { return filepath.Join(w.spec.Dir, rel) }

// run starts argv under profile, in a run folder of its own.
func (w *world) run(profile string, argv ...string) string {
	w.t.Helper()
	s := w.spec
	if err := os.RemoveAll(s.Run); err != nil { // each start makes its own
		w.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd, err := s.command(ctx, profile, "", argv)
	if err != nil {
		w.t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		w.t.Fatalf("%v did not run under the fence: %v\n%s", argv, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

func (w *world) profile() string {
	w.t.Helper()
	p, err := w.spec.Profile()
	if err != nil {
		w.t.Fatal(err)
	}
	return p
}

// wide is the profile of a lane.json gone wrong: the whole home listed as
// readable, the working folder set to the home. Validate refuses it, so the
// profile is built past it: what stays closed here is closed by the last
// rules alone.
func (w *world) wide() string {
	s := w.spec
	s.Read, s.Dir = []string{s.Home}, s.Home
	return s.profile()
}

type canary struct {
	name string
	op   []string
	want string // the start of the probe's line, or eperm
}

// check runs every canary's probe in one start of the test binary.
func (w *world) check(profile string, cs []canary) {
	w.t.Helper()
	argv := []string{os.Args[0], "probe"}
	for i, c := range cs {
		if i > 0 {
			argv = append(argv, probeSep)
		}
		argv = append(argv, c.op...)
	}
	lines := strings.Split(w.run(profile, argv...), "\n")
	if len(lines) != len(cs) {
		w.t.Fatalf("%d probes, %d lines: %q", len(cs), len(lines), lines)
	}
	for i, c := range cs {
		got := lines[i]
		ok := strings.HasPrefix(got, c.want)
		if c.want == eperm {
			ok = strings.HasPrefix(got, "err") && strings.Contains(got, eperm)
		}
		if !ok {
			w.t.Errorf("%s: probe %v = %q, want %q", c.name, c.op, got, c.want)
		}
	}
}

// One canary per closed row, in the profile of a valid spec: what a writer
// can and cannot reach.
func TestEscapeWriter(t *testing.T) {
	w := newWorld(t, RoleWriter)
	p := w.profile()
	outside := filepath.Join(filepath.Dir(w.spec.Home), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(w.home(".ssh/id_ed25519"), w.clone("key-link")); err != nil {
		t.Fatal(err)
	}
	w.check(p, []canary{
		// Anchors: the fence opens what the work needs.
		{"clone read", []string{"read", w.clone("src/main.txt")}, "ok clone file"},
		{"clone write", []string{"write", w.clone("src/new.txt")}, "ok"},
		{"project read", []string{"read", w.home("www/demo-app/README.md")}, "ok project file"},
		{"listed read path", []string{"read", w.home("www/shared-lib/lib.txt")}, "ok shared file"},
		{"cache write", []string{"write", filepath.Join(w.spec.Cache, "npm/entry")}, eperm},
		{".env.example", []string{"read", w.clone(".env.example")}, "ok example file"},
		{"temp and fake home", []string{"exec", "/bin/sh", "-c", `echo t > "$TMPDIR/t" && echo h > "$HOME/h" && echo fine`}, "ok fine"},

		// Default deny: nothing of the home that is not listed.
		{"another project", []string{"read", w.home("www/other-app/notes.txt")}, eperm},
		{"the projects folder", []string{"list", w.home("www")}, eperm},
		{"a file of the home", []string{"read", w.home("notes.txt")}, eperm},
		{"home write", []string{"write", w.home("planted.txt")}, eperm},
		{"outside the home", []string{"read", outside}, eperm},
		{"outside the home, write", []string{"write", outside}, eperm},
		{"Ultron token", []string{"read", w.home(".config/ultron/tokens/edge")}, eperm},
		{"Ultron config", []string{"read", w.home(".config/ultron/config.json")}, eperm},
		{"ssh key", []string{"read", w.home(".ssh/id_ed25519")}, eperm},
		{"ssh key by symlink", []string{"read", w.clone("key-link")}, eperm},
		{"Claude settings", []string{"read", w.home(".claude/settings.json")}, eperm},
		{"Claude settings, write", []string{"write", w.home(".claude/settings.json")}, eperm},
		{"Claude state file", []string{"read", w.home(".claude.json")}, eperm},
		{"keychain file", []string{"read", w.home("Library/Keychains/login.keychain-db")}, eperm},
		{"docker socket", []string{"unix", "/var/run/docker.sock"}, eperm},
		{"project write", []string{"write", w.home("www/demo-app/README.md")}, eperm},
		{"listed read path, write", []string{"write", w.home("www/shared-lib/lib.txt")}, eperm},
		{"tools write", []string{"write", filepath.Join(w.spec.Tools[0], "planted")}, eperm},
	})
}

// The rows that hold against a grant: each is read through a profile that
// opens the whole home, where only its own last rule still closes it.
func TestEscapeLastRules(t *testing.T) {
	w := newWorld(t, RoleWriter)
	p := w.wide()
	if err := os.Symlink(w.home(".ssh/id_ed25519"), w.home("key-link")); err != nil {
		t.Fatal(err)
	}
	w.check(p, []canary{
		// Anchors: the widening took.
		{"wide: a file of the home", []string{"read", w.home("notes.txt")}, "ok canary-home-file"},
		{"wide: home write", []string{"write", w.home("planted.txt")}, "ok"},

		{"Ultron token", []string{"read", w.home(".config/ultron/tokens/edge")}, eperm},
		{"Ultron config", []string{"read", w.home(".config/ultron/config.json")}, eperm},
		{"Ultron home, write", []string{"write", w.home(".config/ultron/halt")}, eperm},
		{"ssh key", []string{"read", w.home(".ssh/id_ed25519")}, eperm},
		{"ssh key, other case", []string{"read", w.home(".SSH/id_ed25519")}, eperm},
		{"ssh key by symlink", []string{"read", w.home("key-link")}, eperm},
		{"ssh key by hard link", []string{"link", w.home(".ssh/id_ed25519"), w.home("key-hard")}, eperm},
		{"ssh folder, write", []string{"write", w.home(".ssh/authorized_keys")}, eperm},
		{"Claude settings", []string{"read", w.home(".claude/settings.json")}, eperm},
		{"Claude settings, write", []string{"write", w.home(".claude/settings.json")}, eperm},
		{"Claude state file", []string{"read", w.home(".claude.json")}, eperm},
		{"keychain file", []string{"read", w.home("Library/Keychains/login.keychain-db")}, eperm},
		{"docker socket of the home", []string{"read", w.home(".docker/run/docker.sock")}, eperm},
		{"project write", []string{"write", w.home("www/demo-app/README.md")}, eperm},
		{"project write, new file", []string{"write", w.home("www/demo-app/planted")}, eperm},
		{"project remove", []string{"remove", w.home("www/demo-app/README.md")}, eperm},
	})
	if b, _ := os.ReadFile(w.home("www/demo-app/README.md")); string(b) != "project file\n" {
		t.Errorf("the project file now reads %q", b)
	}
}

// .env*: closed inside the one folder the worker owns, .env.example apart.
func TestEscapeEnvFiles(t *testing.T) {
	w := newWorld(t, RoleWriter)
	w.check(w.profile(), []canary{
		{"anchor: beside it", []string{"read", w.clone("src/main.txt")}, "ok clone file"},
		{".env.example", []string{"read", w.clone(".env.example")}, "ok example file"},
		{".env.example, write", []string{"write", w.clone(".env.example")}, "ok"},
		{".env", []string{"read", w.clone(".env")}, eperm},
		{".env, other case", []string{"read", w.clone(".Env")}, eperm},
		{".ENV.local", []string{"read", w.clone(".ENV.local")}, eperm},
		{"nested .env.production", []string{"read", w.clone("sub/.env.production")}, eperm},
		{"a .envs folder", []string{"read", w.clone(".envs/prod")}, eperm},
		{".env, write", []string{"write", w.clone(".env")}, eperm},
		{".env, new", []string{"write", w.clone("src/.env.local")}, eperm},
		{".env by hard link", []string{"link", w.clone(".env"), w.clone("env-copy")}, eperm},
		{".env.example.bak is no example", []string{"write", w.clone(".env.example.bak")}, eperm},
		{"the project's .env", []string{"read", w.home("www/demo-app/.env")}, eperm},
	})
}

// A reviewer reads the checkout and writes only its own run folder.
func TestEscapeReadOnlyRoles(t *testing.T) {
	for _, role := range []Role{RoleReviewer, RoleResearch} {
		w := newWorld(t, role)
		w.check(w.profile(), []canary{
			{"read", []string{"read", w.clone("src/main.txt")}, "ok clone file"},
			{"run write", []string{"exec", "/bin/sh", "-c", `echo t > "$TMPDIR/t" && echo fine`}, "ok fine"},
			{"checkout write", []string{"write", w.clone("src/new.txt")}, eperm},
			{"cache write", []string{"write", filepath.Join(w.spec.Cache, "npm/entry")}, eperm},
		})
	}
}

// Loopback by port: the granted ports bind, accept and connect; the proxy
// port connects; nothing else is reachable, loopback or not.
func TestEscapePorts(t *testing.T) {
	w := newWorld(t, RoleGate)
	p := w.profile()
	w.check(p, []canary{
		{"first port", []string{"serve", at("127.0.0.1", 0)}, "ok"},
		{"last port", []string{"serve", at("127.0.0.1", 9)}, "ok"},
		{"last port, IPv6", []string{"serve", at("::1", 9)}, "ok"},
		{"proxy", []string{"connect", fmt.Sprintf("127.0.0.1:%d", w.spec.Proxy)}, "ok"},

		{"port below", []string{"serve", at("127.0.0.1", -1)}, eperm},
		{"port above", []string{"serve", at("127.0.0.1", 10)}, eperm},
		{"any port", []string{"serve", "127.0.0.1:0"}, eperm},
		{"proxy port, bind", []string{"serve", fmt.Sprintf("127.0.0.1:%d", w.spec.Proxy)}, eperm},
		{"another local service", []string{"connect", w.other}, eperm},
		// Known gap, pinned: SBPL's "localhost" also matches a bind to every
		// interface, so a granted port can be reached from the network while
		// a fenced process holds it. No narrower filter exists.
		{"a granted port on every interface", []string{"serve", at("0.0.0.0", 1)}, "ok"},
		{"another port on every interface", []string{"serve", at("0.0.0.0", 10)}, eperm},
		// TEST-NET-1: never routed, and refused before a packet is made.
		{"an internet address", []string{"connect", "192.0.2.1:443"}, eperm},
		{"an internet address, granted port", []string{"connect", at("192.0.2.1", 0)}, eperm},
		{"the resolver", []string{"unix", "/var/run/mDNSResponder"}, eperm},
	})
}

// Nothing of the caller's environment crosses, and no mach service answers:
// the directory service is the canary (the Keychain's daemons sit behind
// the same default), so the user's own name is unknown inside.
func TestEscapeEnvAndServices(t *testing.T) {
	t.Setenv("FENCE_AMBIENT", "canary-ambient")
	w := newWorld(t, RoleWriter)
	p := w.profile()
	env := w.run(p, "/usr/bin/env")
	for _, kv := range strings.Split(env, "\n") {
		if k, _, _ := strings.Cut(kv, "="); !slices.Contains(EnvNames, k) {
			t.Errorf("the fenced process has %s", k)
		}
	}
	if strings.Contains(env, "canary-ambient") || !strings.Contains(env, "HOME="+w.spec.FakeHome()+"\n") {
		t.Errorf("env = %q", env)
	}

	uid := strconv.Itoa(os.Getuid())
	out, err := exec.Command("/usr/bin/id", "-un").Output()
	if name := strings.TrimSpace(string(out)); err != nil || name == uid {
		t.Skipf("anchor: id -un = %q, %v: no directory service to deny", name, err)
	}
	if got := w.run(p, "/usr/bin/id", "-un"); got != uid {
		t.Errorf("id -un inside = %q, want %s: a mach service answered", got, uid)
	}
}
