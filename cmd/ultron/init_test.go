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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func tempHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "ultron")
	t.Setenv("ULTRON_HOME", home)
	t.Setenv("HOME", t.TempDir())
	noDocker(t, func(context.Context, ...string) (string, error) { return "", nil })
	real := portTaken
	t.Cleanup(func() { portTaken = real })
	portTaken = func(int) bool { return false }
	return home
}

// A first init asks two things, Enter takes the offer, and it says what it
// wrote and what comes next.
func TestInitAsksTwoThings(t *testing.T) {
	t.Setenv("ULTRON_BRAIN_URL", "") // the brain is this machine's
	home := tempHome(t)
	if err := os.Mkdir(filepath.Join(os.Getenv("HOME"), "Projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runInit(nil, strings.NewReader("\n\n"), true, &out); err != nil {
		t.Fatal(err)
	}
	u, err := config.LoadUser(home)
	if err != nil || len(u.Roots) != 1 || u.Roots[0] != filepath.Join(os.Getenv("HOME"), "Projects") || u.Host.Name != shortHostname() ||
		u.Host.Kind != defaultHostKind() || u.DefaultTier != domain.TierTelemetry {
		t.Errorf("config %+v %v", u, err)
	}
	for _, want := range []string{"Which folder holds your project folders? One, or more with commas [~/Projects]: ", "A name for this Mac [" + shortHostname() + "]: ",
		"config: " + config.ConfigPath(home) + " written: projects in ", "6 written, 0 were there and stay\nnext: go run ./cmd/ultron install\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if n := strings.Count(out.String(), "]: "); n != 2 {
		t.Errorf("%d questions", n)
	}
	out.Reset()
	if err := runInit(nil, strings.NewReader(""), true, &out); err != nil || !strings.Contains(out.String(), "exists, kept") || !strings.Contains(out.String(), "0 written, 6 were there and stay") {
		t.Errorf("the second init: %v\n%s", err, out.String())
	}
}

// Each command writes every root, so one per repository would undo the last.
func TestInitGivesOneCommandForAllRepositories(t *testing.T) {
	dir := t.TempDir()
	at := func(p string) string { return filepath.Join(dir, p) }
	for _, p := range []string{"code/app/.git", "code/site/.git", "work/api/.git", "notes"} {
		if err := os.MkdirAll(at(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	warnOfRepositories([]string{at("code/app"), at("notes"), at("code/site"), at("work/api")}, &out)
	fix := "init --force --root " + at("code") + " --root " + at("notes") + " --root " + at("work") + "\n"
	if n := strings.Count(out.String(), "init --force"); n != 1 || !strings.HasSuffix(out.String(), fix) {
		t.Errorf("%d commands, want one that ends with %q:\n%s", n, fix, out.String())
	}
	if n := strings.Count(out.String(), "is itself a repository"); n != 3 {
		t.Errorf("%d warnings, want 3:\n%s", n, out.String())
	}
}

// A projects folder that is a repository itself (a folder or, in a linked work
// tree, a file named .git) is taken, with a warning that says what comes of it.
func TestInitWarnsOfARootThatIsARepository(t *testing.T) {
	const warning = "is itself a repository"
	for _, c := range []struct {
		name string
		git  func(dir string) error
		want bool
	}{
		{"a clone", func(d string) error { return os.Mkdir(filepath.Join(d, ".git"), 0o755) }, true},
		{"a linked work tree", func(d string) error { return os.WriteFile(filepath.Join(d, ".git"), []byte("gitdir: x\n"), 0o600) }, true},
		{"a folder of repositories", func(d string) error { return os.MkdirAll(filepath.Join(d, "app", ".git"), 0o755) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := tempHome(t)
			root := filepath.Join(t.TempDir(), "demo-app")
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := c.git(root); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"--root", root}, nil} { // the first init, and one that keeps the file
				var out bytes.Buffer
				if err := runInit(args, strings.NewReader(""), false, &out); err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(out.String(), "warning: "+root+" "+warning); got != c.want {
					t.Errorf("args %q: warned %t, want %t\n%s", args, got, c.want, out.String())
				}
				if fix := "init --force --root " + filepath.Dir(root) + "\n"; strings.Contains(out.String(), fix) != c.want {
					t.Errorf("args %q: the way out %q, want it %t\n%s", args, fix, c.want, out.String())
				}
			}
			if u, err := config.LoadUser(home); err != nil || !slices.Equal(u.Roots, []string{root}) {
				t.Errorf("roots %v %v", u.Roots, err)
			}
		})
	}
}

// A projects folder that is not there is offered, and a Return makes it.
func TestInitOffersToMakeTheProjectsFolder(t *testing.T) {
	for typed, want := range map[string]bool{"\n\n\n": true, "\n\nY\n": true, "\n\nno\n": false, "\n\n": false} {
		t.Setenv("ULTRON_BRAIN_URL", "")
		home := tempHome(t)
		var out bytes.Buffer
		err := runInit(nil, strings.NewReader(typed), true, &out)
		code := filepath.Join(os.Getenv("HOME"), "code")
		if !strings.Contains(out.String(), code+" does not exist yet. Make it? yes or no [yes]: ") {
			t.Errorf("%q: not asked\n%s", typed, out.String())
		}
		if config.Exists(code) != want {
			t.Errorf("%q: the folder is there: %v", typed, !want)
		}
		if ended := typed == "\n\n"; ended != (err != nil) || ended == config.Exists(config.ConfigPath(home)) { // Ctrl-D at the question writes nothing
			t.Errorf("%q: %v", typed, err)
		}
		if warned := strings.Contains(out.String(), "does not exist yet\n"); warned != (typed == "\n\nno\n") {
			t.Errorf("%q: warned %v\n%s", typed, warned, out.String())
		}
	}
	// With no terminal nobody is asked, and nothing is made.
	tempHome(t)
	root := filepath.Join(t.TempDir(), "code")
	var out bytes.Buffer
	if err := runInit([]string{"--root", root}, strings.NewReader(""), false, &out); err != nil || config.Exists(root) || !strings.Contains(out.String(), "warning: root "+root) {
		t.Errorf("%v\n%s", err, out.String())
	}
}

// What is in a projects folder's place and is none stops init, with the way on.
func TestInitRefusesWhatIsNoFolder(t *testing.T) {
	for name, c := range map[string]struct {
		put         func(code string) error
		typed, want string
	}{
		"a link to nowhere": {func(code string) error { return os.Symlink("/Volumes/away/code", code) }, "", "/code is a link to /Volumes/away/code, which is not there: "},
		"a file":            {func(code string) error { return os.WriteFile(code, nil, 0o600) }, "", "/code is not a folder: "},
		"below a file":      {func(code string) error { return os.WriteFile(filepath.Dir(code)+"/notes", nil, 0o600) }, "~/notes/code", "/notes/code is not a folder: "},
		"no right to write": {func(code string) error { return os.Mkdir(filepath.Dir(code)+"/shut", 0o500) }, "~/shut/code", "/shut/code cannot be made ("},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ULTRON_BRAIN_URL", "")
			home := tempHome(t)
			if err := c.put(filepath.Join(os.Getenv("HOME"), "code")); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := runInit(nil, strings.NewReader(or(c.typed, "~/code")+"\n\n\n"), true, &out)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), " init` again and name another folder") {
				t.Errorf("%v\n%s", err, out.String())
			}
			if config.Exists(config.ConfigPath(home)) {
				t.Error("the config is written")
			}
		})
	}
	// Nor is a file a root for one who gives it as a flag.
	home, file := tempHome(t), filepath.Join(t.TempDir(), "code")
	putFile(t, file, "", 0o600)
	if err := runInit([]string{"--root", file}, strings.NewReader(""), false, io.Discard); err == nil || !strings.Contains(err.Error(), "is not a folder") || config.Exists(config.ConfigPath(home)) {
		t.Errorf("--root of a file: %v", err)
	}
}

// What is missing stops a first init before it writes or asks. Later, with
// the brain on those ports, it is only told.
func TestInitChecksFirst(t *testing.T) {
	t.Setenv("ULTRON_BRAIN_URL", "") // the brain is this machine's
	for name, c := range map[string]struct {
		set  func()
		want string
	}{
		"docker not running": {func() {
			docker = func(context.Context, ...string) (string, error) {
				return "", errors.New("exit status 1\nCannot connect")
			}
		}, "\n  - Docker is not running: start it (`open -a Docker`) and wait until it is up. It said: Cannot connect"},
		"port taken": {func() { portTaken = func(p int) bool { return p == 5440 } },
			"\n  - port 5440 is taken by another program: stop it (`lsof -nP -iTCP:5440 -sTCP:LISTEN` names it), or choose another one with --postgres-port"},
		"no git": {func() { lookPath = func(string) (string, error) { return "", exec.ErrNotFound } }, "\n  - git is not installed"},
	} {
		t.Run(name, func(t *testing.T) {
			home, look := tempHome(t), lookPath
			t.Cleanup(func() { lookPath = look })
			c.set()
			var out bytes.Buffer
			err := runInit(nil, strings.NewReader("\n\n"), true, &out)
			if err == nil || !strings.HasPrefix(err.Error(), "nothing was written, this comes first:") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v\nwant %s", err, c.want)
			}
			if config.Exists(home) || out.Len() > 0 {
				t.Errorf("it wrote the home, or asked: %q", out.String())
			}
		})
	}
	home := tempHome(t)
	args := []string{"--root", "/x", "--host", "mac-1"}
	if err := runInit(args, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	portTaken = func(int) bool { return true }
	docker = func(context.Context, ...string) (string, error) { return "", errors.New("off") }
	var out bytes.Buffer
	if err := runInit(args, strings.NewReader(""), false, &out); err != nil || !strings.Contains(out.String(), "note: Docker is not running") || strings.Contains(out.String(), "is taken") {
		t.Errorf("a second init in %s: %v\n%s", home, err, out.String())
	}
}

func TestInitWithoutClaudeCodeGoesOn(t *testing.T) {
	home, look := tempHome(t), lookPath
	t.Cleanup(func() { lookPath = look })
	lookPath = func(name string) (string, error) {
		if name == "claude" {
			return "", exec.ErrNotFound
		}
		return name, nil
	}
	var out bytes.Buffer
	if err := runInit([]string{"--root", "/x"}, strings.NewReader(""), false, &out); err != nil || !config.Exists(config.ConfigPath(home)) ||
		!strings.Contains(out.String(), "note: Claude Code is not on this Mac: Ultron records its sessions, so get it from https://claude.com/claude-code.") {
		t.Errorf("%v\n%s", err, out.String())
	}
}

// Its own names and ports are the ones looked at, and --force keeps them.
func TestInitOfASecondHome(t *testing.T) {
	t.Setenv("ULTRON_BRAIN_URL", "") // the brain is this machine's
	home := filepath.Join(filepath.Dir(tempHome(t)), "My Ultron")
	t.Setenv("ULTRON_HOME", home)
	portTaken = func(p int) bool { return p == 7730 || p == 5440 }
	run := func(more ...string) error {
		return runInit(append([]string{"--root", "/x", "--host", "mac-1"}, more...), strings.NewReader(""), false, &bytes.Buffer{})
	}
	if err := run("--project", "trial"); err == nil || !strings.Contains(err.Error(), "is the first Ultron's") || config.Exists(home) {
		t.Errorf("half a second home: %v", err)
	}
	if err := run("--project", "trial", "--subnet", "10.221.0.16/28", "--port", "7830", "--postgres-port", "5540"); err != nil {
		t.Fatal(err)
	}
	if err := run("--force"); err != nil {
		t.Fatal(err)
	}
	if p, err := config.LoadPlace(home); err != nil || p.Project != "trial" || p.Port != 7830 || p.Volume != "trial-pgdata" {
		t.Errorf("%+v %v", p, err)
	}
}

func TestInitFromFlagsIsIdempotent(t *testing.T) {
	home := tempHome(t)
	root := filepath.Join(t.TempDir(), "www")
	var out bytes.Buffer
	args := []string{"--root", root, "--root", "~/code", "--host", "mac-1", "--host-kind", "mac", "--default-tier", "standard", "--alias", "old-demo-app=demo-app"}
	if err := runInit(args, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	u, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root, filepath.Join(os.Getenv("HOME"), "code")}
	if strings.Join(u.Roots, "|") != strings.Join(want, "|") || u.Host != (config.Host{Name: "mac-1", Kind: "mac"}) ||
		u.DefaultTier != domain.TierStandard || u.Aliases["old-demo-app"] != "demo-app" {
		t.Errorf("config %+v", u)
	}
	if !config.HookCacheFresh(home) {
		t.Error("hook cache not written")
	}
	for _, p := range []string{config.TokenPath(home, domain.ClassEdge), config.TokenPath(home, domain.ClassOperator), config.PGPasswordPath(home), config.AppPasswordPath(home), config.TokenHashesPath(home)} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", p, err)
		}
	}
	tok, _ := os.ReadFile(config.TokenPath(home, domain.ClassEdge))

	// A rerun keeps the config and the tokens.
	out.Reset()
	if err := runInit([]string{"--root", "/elsewhere", "--default-tier", "off"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if u2, _ := config.LoadUser(home); u2.DefaultTier != domain.TierStandard || !strings.Contains(out.String(), "kept") {
		t.Errorf("rerun overwrote: %+v\n%s", u2, out.String())
	}
	if tok2, _ := os.ReadFile(config.TokenPath(home, domain.ClassEdge)); !bytes.Equal(tok, tok2) {
		t.Error("rerun replaced the edge token")
	}
	// --force replaces it.
	if err := runInit([]string{"--force", "--root", "/elsewhere", "--host", "mac-1", "--default-tier", "off"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if u3, _ := config.LoadUser(home); u3.DefaultTier != domain.TierOff || u3.Roots[0] != "/elsewhere" {
		t.Errorf("--force: %+v", u3)
	}
}

func TestInitInteractive(t *testing.T) {
	home := tempHome(t)
	root := filepath.Join(t.TempDir(), "www")
	var out bytes.Buffer
	if err := runInit(nil, strings.NewReader(root+"\nmac-1\nno\n"), true, &out); err != nil {
		t.Fatal(err)
	}
	u, err := config.LoadUser(home)
	if err != nil || u.Roots[0] != root || u.Host.Name != "mac-1" || u.Host.Kind != defaultHostKind() || u.DefaultTier != domain.TierTelemetry {
		t.Errorf("config %+v %v", u, err)
	}
	if !strings.Contains(out.String(), "Which folder holds your project folders") {
		t.Errorf("no prompt: %s", out.String())
	}
}

func TestInitRejectsBadInput(t *testing.T) {
	tempHome(t)
	cases := map[string][]string{
		"no root":     nil,
		"relative":    {"--root", "code"},
		"bad tier":    {"--root", "/x", "--default-tier", "max"},
		"bad kind":    {"--root", "/x", "--host-kind", "phone"},
		"bad alias":   {"--root", "/x", "--alias", "nope"},
		"alias slash": {"--root", "/x", "--alias", "a/b=c"},
	}
	for name, args := range cases {
		if err := runInit(args, strings.NewReader(""), false, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProjectTierWritesConfigAndCache(t *testing.T) {
	home := tempHome(t)
	var out bytes.Buffer
	if err := projectTier(home, "demo-app", domain.TierOff, &out); err == nil || !strings.Contains(err.Error(), "ultron init") {
		t.Errorf("no config: %v", err)
	}
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if err := projectTier(home, "demo-app", domain.TierOff, &out); err != nil {
		t.Fatal(err)
	}
	if h, err := config.LoadHook(home); err != nil || h.Policy.Tier("demo-app") != domain.TierOff || !config.HookCacheFresh(home) {
		t.Errorf("hook view %+v %v", h, err)
	}
	for _, bad := range [][2]string{{"demo-app", "max"}, {"a/b", "off"}, {"", "off"}} {
		if err := projectTier(home, bad[0], domain.Tier(bad[1]), &out); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// ls merges the brain's registry with config.json: TIER is what the hook
// applies, SEEN what the brain last projected.
func TestProjectLsMergesBrainAndConfig(t *testing.T) {
	home := tempHome(t)
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := projectTier(home, "secret-lab", domain.TierOff, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	tok, _ := config.ReadSecret(config.TokenPath(home, domain.ClassAgent))
	lockOperator(t, home)
	seen := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.ProjectsPath || r.Header.Get("Authorization") != "Bearer "+tok || r.Header.Get("X-Ultron-Client") == "" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(api.ProjectList{Projects: []api.Project{{Slug: "ult-probe", Tier: "telemetry", FirstSeen: seen, LastSeen: seen}}})
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := projectLs(home, []string{"--brain", srv.URL}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "secret-lab") || !strings.Contains(lines[1], "off") ||
		!strings.HasPrefix(lines[2], "ult-probe") || !strings.Contains(lines[2], "telemetry") {
		t.Errorf("ls:\n%s", out.String())
	}
	srv.Close()
	out.Reset()
	if err := projectLs(home, []string{"--brain", srv.URL}, &out); err == nil || !strings.Contains(out.String(), "secret-lab") {
		t.Errorf("brain down: err=%v\n%s", err, out.String())
	}
}

// ULTRON-7: a project that only has items comes with nulls and in lower case. It
// shows "-" for what is unknown, and one row when config.json spells it with capitals.
func TestProjectLsShowsItemsOnlyProjects(t *testing.T) {
	home := tempHome(t)
	if err := runInit([]string{"--root", "/x", "--host", "mac-1"}, strings.NewReader(""), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := projectTier(home, "Demo-Lab", domain.TierFull, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"projects":[{"slug":"demo-lab","tier":null,"first_seen":null,"last_seen":null},{"slug":"demo-solo","tier":null,"first_seen":null,"last_seen":null}]}`))
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := projectLs(home, []string{"--brain", srv.URL}, &out); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
		got = append(got, strings.Join(strings.Fields(l), " "))
	}
	if want := []string{"Demo-Lab full - - -", "demo-solo telemetry - - -"}; !slices.Equal(got, want) {
		t.Errorf("ls: %q, want %q", got, want)
	}
}

// --force rebuilds the config but never silently drops an off override, an
// alias or an off default; an unreadable config needs --drop-overrides.
func TestInitForceKeepsOverrides(t *testing.T) {
	home := tempHome(t)
	root := filepath.Join(t.TempDir(), "www")
	u := config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: domain.TierOff,
		Tiers: map[string]domain.Tier{"secret-lab": domain.TierOff}, Aliases: map[string]string{"old-demo": "demo"}}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runInit([]string{"--force", "--root", root, "--host", "mac-2", "--alias", "older=demo"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	got, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host.Name != "mac-2" || got.Tiers["secret-lab"] != domain.TierOff || got.DefaultTier != domain.TierOff ||
		got.Aliases["old-demo"] != "demo" || got.Aliases["older"] != "demo" {
		t.Errorf("--force dropped overrides: %+v", got)
	}
	if h, err := config.LoadHook(home); err != nil || h.Policy.Tier("secret-lab") != domain.TierOff {
		t.Errorf("hook policy after --force: %+v %v", h.Policy, err)
	}

	if err := os.WriteFile(config.ConfigPath(home), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runInit([]string{"--force", "--root", root}, strings.NewReader(""), false, &out); err == nil || !strings.Contains(err.Error(), "--drop-overrides") {
		t.Errorf("unreadable config replaced without --drop-overrides: %v", err)
	}
	if err := runInit([]string{"--force", "--drop-overrides", "--root", root}, strings.NewReader(""), false, &out); err != nil {
		t.Errorf("--drop-overrides: %v", err)
	}
}

// An existing ULTRON_HOME that others can enter is tightened to 0700.
func TestInitTightensHome(t *testing.T) {
	home := tempHome(t)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runInit([]string{"--root", t.TempDir()}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(home); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("home mode: %v %v", st.Mode().Perm(), err)
	}
}

func fullConfig(t *testing.T, home string) config.User {
	t.Helper()
	text := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"homelab"},"default_tier":"off",
"tiers":{"secret-lab":"off"},"aliases":{"old-demo":"demo"},"never_publish":["acme"],"index":{"deny":["private"]},"backup":{"keep_days":3},
"brain":{"project":"trial","subnet":"10.221.0.16/28","port":7830,"postgres_port":5540,"vector_search":false,"harvest":"on"}}`
	putFile(t, config.ConfigPath(home), text, 0o600)
	u, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// --force sets what was asked for. A block that went would stop a job, and no
// later command would say so.
func TestInitForceKeepsEveryBlock(t *testing.T) {
	home := tempHome(t)
	was := fullConfig(t, home)
	var out bytes.Buffer
	if err := runInit([]string{"--force", "--port", "7930"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	got, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	p, err := got.Place()
	if err != nil || p.Port != 7930 || p.Project != "trial" || p.PostgresPort != 5540 || p.VectorSearch == nil || p.Harvest != "on" {
		t.Errorf("the brain block: %+v %v", p, err)
	}
	was.Brain, got.Brain = nil, nil
	a, _ := json.Marshal(was)
	b, _ := json.Marshal(got)
	if string(a) != string(b) {
		t.Errorf("--force --port changed more than the port\nwas %s\nis  %s", a, b)
	}
	if err := runInit([]string{"--force", "--drop-overrides"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if got, err = config.LoadUser(home); err != nil || len(got.Tiers)+len(got.Aliases) != 0 || len(got.Index) == 0 || len(got.NeverPublish) == 0 || len(got.Brain) == 0 {
		t.Errorf("--drop-overrides drops the overrides alone: %+v %v", got, err)
	}
}

func TestInitSaysWhichFlagsItDidNotUse(t *testing.T) {
	home := tempHome(t)
	fullConfig(t, home)
	var out bytes.Buffer
	if err := runInit([]string{"--host", "mac-1", "--port", "7930"}, strings.NewReader(""), false, &out); err != nil {
		t.Fatal(err)
	}
	if p := placeOf(home); p.Port != 7830 {
		t.Errorf("without --force the port is now %d", p.Port)
	}
	if !strings.Contains(out.String(), "NOT used: --port") || strings.Contains(out.String(), "--host") || !strings.Contains(out.String(), "init --force --port 7930") {
		t.Errorf("it does not say so:\n%s", out.String())
	}
	out.Reset()
	if err := runInit([]string{"--port", "7830"}, strings.NewReader(""), false, &out); err != nil || strings.Contains(out.String(), "NOT used") {
		t.Errorf("the same port again: %v\n%s", err, out.String())
	}
}

// An unread file is his only text of never_publish, index and backup: it is
// copied before the new one takes its place, and nothing false is said of it.
func TestInitDropKeepsTheOldFile(t *testing.T) {
	for name, spoil := range map[string]func(string) string{
		"a syntax error": func(s string) string { return s[:len(s)-3] },
		"an unknown key": func(s string) string { return strings.Replace(s, "{", `{"colour":"red",`, 1) },
	} {
		home := tempHome(t)
		root := filepath.Join(t.TempDir(), "www")
		fullConfig(t, home)
		b, err := os.ReadFile(config.ConfigPath(home))
		if err != nil {
			t.Fatal(err)
		}
		old := spoil(string(b))
		var texts []string
		for range 2 { // the second copy takes no place of the first
			putFile(t, config.ConfigPath(home), old, 0o600)
			var out bytes.Buffer
			if err := runInit([]string{"--force", "--drop-overrides", "--root", root}, strings.NewReader(""), false, &out); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			texts = append(texts, out.String())
		}
		copies, _ := filepath.Glob(filepath.Join(home, "config.old", "*.json"))
		if len(copies) != 2 {
			t.Fatalf("%s: copies %q", name, copies)
		}
		for _, c := range copies {
			b, _ := os.ReadFile(c)
			st, err := os.Stat(c)
			if err != nil || string(b) != old || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: the copy is not the old file: %v", name, err)
			}
			if all := strings.Join(texts, ""); strings.Count(all, c) != 1 || strings.Count(all, "it may hold a password, and nothing deletes it: delete it") != 2 || strings.Contains(all, "nothing of the old file") {
				t.Errorf("%s: it says\n%s", name, all)
			}
		}
		if _, err := config.LoadUser(home); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := os.RemoveAll(filepath.Join(home, "config.old")); err != nil {
			t.Fatal(err)
		}
		putFile(t, config.ConfigPath(home), old, 0o600)
		putFile(t, filepath.Join(home, "config.old"), "in the way", 0o600)
		if err := runInit([]string{"--force", "--drop-overrides", "--root", root}, strings.NewReader(""), false, io.Discard); err == nil {
			t.Errorf("%s: it went on without a copy", name)
		}
		if b, _ := os.ReadFile(config.ConfigPath(home)); string(b) != old {
			t.Errorf("%s: no copy, and the old file is gone", name)
		}
	}
}
