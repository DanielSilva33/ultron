package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// engine is a Docker with one project of the home `label`.
type engine struct {
	off                        error
	alone                      bool // no other program's container
	label                      string
	up                         []string // running containers
	made, nets, images, volume []string
	stuck                      string // what `rm` refuses
	data                       string // the volume Postgres has, the first one when empty
	version                    string // what the image that was built says
	kept                       string // the memory folder the brain has, this home's when empty
	context                    string // "desktop-linux" when empty
}

func newEngine(label string) *engine {
	return &engine{label: label, up: []string{"ultron-brain", "ultron-pg"}, made: []string{"ultron-brain", "ultron-migrate", "ultron-pg"},
		nets: []string{"ultron_default", "ultron_embed"}, images: []string{"ultron-brain:dev", "ultron-brain:abc", "ultron-brain:previous"}, volume: []string{"ultron-pgdata"}}
}

func (e *engine) docker(_ context.Context, args ...string) (string, error) {
	line, last := strings.Join(args, " "), args[len(args)-1]
	drop := func(l *[]string, names ...string) (string, error) {
		for _, n := range names {
			if !slices.Contains(*l, n) || n == e.stuck {
				return "", errors.New("cannot remove " + n)
			}
			*l = slices.DeleteFunc(*l, func(s string) bool { return s == n })
		}
		return "", nil
	}
	switch {
	case e.off != nil:
		return "", e.off
	case args[0] == "version", strings.HasPrefix(line, "compose version"):
		return "27", nil
	case strings.HasPrefix(line, "context inspect"):
		return or(e.context, "desktop-linux") + " (unix:///run/docker.sock)", nil
	case args[0] == "info":
		return "docker-desktop, Docker Desktop", nil
	case strings.HasPrefix(line, "ps --all --filter"):
		var out strings.Builder
		for _, c := range e.made {
			state := "exited"
			if slices.Contains(e.up, c) {
				state = "running"
			}
			fmt.Fprintf(&out, "%s|%s\n", c, state)
		}
		return out.String(), nil
	case strings.HasPrefix(line, "ps --all"):
		out := "proxy|web|/tmp|127.0.0.1:5440->80/tcp\n" // another program's, on this home's port
		if e.alone {
			out = ""
		}
		for _, c := range e.made {
			out += c + "|ultron|" + e.label + "|\n"
		}
		return out, nil
	case strings.HasPrefix(line, "container inspect") && strings.Contains(line, "/var/lib/ultron/memory"):
		home, err := config.Home()
		return or(e.kept, filepath.Join(home, "memory")), err
	case strings.HasPrefix(line, "container inspect") && strings.Contains(line, "/var/lib/postgresql/data"):
		return or(e.data, "ultron-pgdata"), nil
	case strings.HasPrefix(line, "volume ls") && strings.Contains(line, "com.docker.compose.volume"):
		var out strings.Builder
		for _, v := range e.volume {
			fmt.Fprintf(&out, "%s|%s|ultron|ultron-pgdata\n", v, e.label)
		}
		return out.String(), nil
	case args[0] == "build":
		e.images = append(e.images, args[slices.Index(args, "--tag")+1])
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "VERSION="); ok {
				e.version = v
			}
			if v, ok := strings.CutPrefix(a, "BUILT="); ok {
				e.version += " dirty=false built=" + v
			}
		}
		return "", nil
	case args[0] == "run" && last == "version":
		return e.version, nil
	case args[0] == "tag":
		if !slices.Contains(e.images, last) {
			e.images = append(e.images, last)
		}
		return "", nil
	case args[0] == "compose" && last == "brain" && slices.Contains(args, "up"):
		home, err := config.Home()
		n := newEngine(home)
		e.label, e.up, e.made, e.nets, e.volume = n.label, n.up, n.made, n.nets, n.volume
		return "", err
	case strings.HasPrefix(line, "container inspect") && strings.Contains(line, "ULTRON_HARVEST"):
		return "", nil
	case strings.HasPrefix(line, "container inspect") && slices.Contains(e.up, last):
		return "running", nil
	case line == "volume ls --format {{.Name}}":
		return strings.Join(e.volume, "\n"), nil
	case strings.HasPrefix(line, "volume ls"):
		return strings.Join(e.volume, "|"+e.label+"\n") + "|" + e.label, nil
	case strings.HasPrefix(line, "network ls"):
		return strings.Join(e.nets, "\n"), nil
	case strings.HasPrefix(line, "image ls"):
		return strings.Join(e.images, "\n"), nil
	case args[0] == "stop":
		return drop(&e.up, last)
	case args[0] == "rm":
		if slices.Contains(e.up, last) {
			return "", errors.New("it runs")
		}
		return drop(&e.made, args[1:]...)
	case strings.HasPrefix(line, "network rm"):
		return drop(&e.nets, last)
	case strings.HasPrefix(line, "image rm"):
		return drop(&e.images, args[2:]...)
	case strings.HasPrefix(line, "volume rm"):
		return drop(&e.volume, last)
	}
	return "", errors.New("unexpected docker " + line)
}

func (e *engine) clean() bool { return len(e.made)+len(e.nets)+len(e.images)+len(e.up) == 0 }

// installed is a Mac with everything an install puts on it, a lane's service
// and a second Ultron's files beside it.
func installed(t *testing.T) (*mac, *jobs, *engine) {
	t.Helper()
	m, j, e := newMac(t), newJobs(t), newEngine("")
	noDocker(t, e.docker)
	l := m.layout()
	id := strings.Repeat("a", 40)
	putFile(t, l.Binary(id), "binary", 0o555)
	putFile(t, filepath.Join(l.Root, "brain", id, "compose.yaml"), "services:\n", 0o644)
	if err := errors.Join(os.Remove(l.Bin), os.Symlink("versions/"+id, filepath.Join(l.Root, "current")),
		os.Symlink(filepath.Join(l.Root, "current", "ultron"), l.Bin)); err != nil {
		t.Fatal(err)
	}
	putFile(t, m.settings(), "{\n  \"model\": \"opus\"\n}\n", 0o600)
	m.blocks(t)
	if _, err := m.wire(t, j, false); err != nil {
		t.Fatal(err)
	}
	putFile(t, m.plist("lane.demo-app"), "<plist/>", 0o644)
	j.loaded["dev.ultron.lane.demo-app"] = true
	for _, s := range []string{"ultron-agent.log", "ultron-lane-demo-app.log", "ultron-lane-demo-app.log.1", "ultron-demo-agent.log"} {
		putFile(t, filepath.Join(m.user, "Library", "Logs", s), "x", 0o600)
	}
	putFile(t, filepath.Join(m.user, "Library", "LaunchAgents", "dev.ultron-demo.agent.plist"), "<plist/>", 0o644)
	j.loaded["dev.ultron-demo.agent"] = true
	putFile(t, filepath.Join(m.home, "memory", "journal.jsonl"), "{}\n", 0o600)
	j.calls = nil
	return m, j, e
}

// tree is every path below the user's home with its mode and content.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch st, err := d.Info(); {
		case err != nil:
			return err
		case st.Mode()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			all[rel] = "link to " + to
		case d.IsDir():
			all[rel] = st.Mode().String()
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			all[rel] = st.Mode().String() + " " + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// differ lists the paths that are not the same in both trees.
func differ(a, b map[string]string) (paths []string) {
	for p := range a {
		if b[p] != a[p] {
			paths = append(paths, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths
}

func (m *mac) uninstall(t *testing.T, j *jobs, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := uninstallCmd(t.Context(), args, j.ctl, &out)
	return out.String(), err
}

// says fails unless out holds each of the words.
func says(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
}

func TestUninstall(t *testing.T) {
	m, j, e := installed(t)
	putFile(t, filepath.Join(m.layout().Root, "lane", "demo-app", "work"), "not landed", 0o600)
	before := tree(t, m.user)
	n := answer(t, false)
	out, err := m.uninstall(t, j, "--plan")
	if err != nil || *n != 0 {
		t.Fatalf("--plan: %v, %d questions", err, *n)
	}
	says(t, out, "12 entries go out of "+m.settings(), "settings.json.ultron-", "dev.ultron.agent", "dev.ultron.index", "dev.ultron.backup", "dev.ultron.lane.demo-app",
		"ultron-brain, ultron-migrate, ultron-pg", "ultron_default, ultron_embed", "ultron-brain:dev", m.layout().Bin, "volume ultron-pgdata",
		m.home, filepath.Join(m.home, "memory"), "uninstall --data ultron", filepath.Join(m.layout().Root, "lane"))
	says(t, out, "`docker builder prune -a`", "`go clean -cache`", "`go clean -modcache`", "GOTOOLCHAIN=auto go run ./cmd/ultron uninstall --data ultron")
	if _, err := m.uninstall(t, j); err == nil || *n != 1 {
		t.Fatalf("a no: %v, %d questions", err, *n)
	}
	if d := differ(before, tree(t, m.user)); len(d) > 0 || len(j.calls) > 0 || len(e.made) != 3 {
		t.Fatalf("a plan or a no changed %q, launchctl %q, docker %+v", d, j.calls, e)
	}
	answer(t, true)
	if out, err = m.uninstall(t, j); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := m.settingsText(t); got != "{\n  \"model\": \"opus\"\n}\n" {
		t.Errorf("settings.json is now %q", got)
	}
	if !e.clean() || !slices.Equal(e.volume, []string{"ultron-pgdata"}) || len(j.loaded) != 1 {
		t.Errorf("docker %+v, launchd %v", e, j.loaded)
	}
	after := tree(t, m.user)
	for p := range after {
		if (strings.Contains(p, "dev.ultron.") || strings.Contains(p, "Logs/ultron-") && !strings.Contains(p, "ultron-demo-") || strings.HasPrefix(p, ".local/")) &&
			!strings.HasPrefix(p, ".local/share/ultron/lane") && !slices.Contains([]string{".local/share", ".local/share/ultron", ".local/bin"}, p) {
			t.Errorf("%s is left", p)
		}
	}
	for p, was := range before { // the home, the second Ultron, the lane's work
		if now := after[p]; now != was && (strings.HasPrefix(p, ".config/") || strings.Contains(p, "ultron-demo") || strings.Contains(p, "ultron/lane")) {
			t.Errorf("%s changed from %q to %q", p, was, now)
		}
	}
	if out, err = m.uninstall(t, j, "--yes"); err != nil || !strings.Contains(out, "nothing of an install is here") {
		t.Fatalf("a second run: %v\n%s", err, out)
	}
	if strings.Contains(out, "go clean") {
		t.Errorf("nothing goes, and it speaks of caches:\n%s", out)
	}
	if d := differ(after, tree(t, m.user)); len(d) > 0 {
		t.Fatalf("a second run changed %q", d)
	}
}

// Every session would run a missing file: the command stays while the
// settings call it.
func TestUninstallKeepsACommandThatIsCalled(t *testing.T) {
	for name, c := range map[string]struct{ settings, says string }{
		"an entry he changed": {`{"hooks": {"Stop": [{"hooks": [{"command": "ultron hook || true"}]}]}}`, "Stop: ultron hook || true"},
		"comments":            {"{ // mine\n}", "comment"},
	} {
		t.Run(name, func(t *testing.T) {
			m, j, e := installed(t)
			putFile(t, m.settings(), c.settings, 0o600)
			out, err := m.uninstall(t, j, "--yes")
			if err == nil {
				t.Fatalf("no error\n%s", out)
			}
			says(t, err.Error(), c.says, m.layout().Bin+" stays")
			if !config.Exists(m.layout().Bin) || m.settingsText(t) != c.settings {
				t.Error("the command is gone, or the settings changed")
			}
			if !e.clean() || j.loaded["dev.ultron.agent"] {
				t.Error("the rest did not go")
			}
		})
	}
}

func TestUninstallWithoutDocker(t *testing.T) {
	m, j, e := installed(t)
	e.off = errors.New("Cannot connect to the Docker daemon")
	out, err := m.uninstall(t, j, "--yes")
	if err == nil {
		t.Fatalf("Docker is down and nothing is said\n%s", out)
	}
	says(t, err.Error(), "Docker", "docker rm -f ultron-brain", "docker image rm")
	if config.Exists(m.layout().Bin) || len(j.loaded) != 1 || !config.Exists(config.PGPasswordPath(m.home)) {
		t.Errorf("the command is there, or the password that opens the volume is gone; launchd %v", j.loaded)
	}
	e.off = exec.ErrNotFound
	if out, err := m.uninstall(t, j, "--yes"); err != nil || !strings.Contains(out, "no Docker on this Mac") {
		t.Fatalf("no Docker at all: %v\n%s", err, out)
	}
}

// The home has the only password that opens the volume: a Docker that does not
// show the volume is no sign that it is gone.
func TestUninstallDataWantsTheVolumeSeen(t *testing.T) {
	m, j, e := installed(t)
	before := tree(t, m.user)
	refused := func(name string, want string, args ...string) {
		t.Helper()
		out, err := m.uninstall(t, j, append([]string{"--yes", "--data", "ultron"}, args...)...)
		if err == nil || !strings.HasPrefix(err.Error(), "nothing was touched: ") {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		says(t, err.Error(), want)
		if d := differ(before, tree(t, m.user)); len(d) > 0 || len(j.calls) > 0 || len(e.made) != 3 {
			t.Fatalf("%s: it changed %q, launchctl %q, docker %+v", name, d, j.calls, e)
		}
	}
	e.off = exec.ErrNotFound
	refused("no docker command", "--volume-gone ultron-pgdata")
	e.off = nil
	refused("the volume is there, his words are wrong", "ultron-pgdata is there", "--volume-gone", "ultron-pgdata")
	e.off = exec.ErrNotFound
	refused("another name", "--volume-gone ultron-pgdata", "--volume-gone", "ultron")
	e.off = errors.New("Cannot connect to the Docker daemon")
	refused("Docker is down", "start Docker")
	refused("Docker is down, his words too", "start Docker", "--volume-gone", "ultron-pgdata")
	e.off, e.volume = nil, nil // another Docker context
	refused("a Docker without the volume", "--volume-gone ultron-pgdata")
	e.off = exec.ErrNotFound
	if out, err := m.uninstall(t, j, "--yes", "--data", "ultron", "--volume-gone", "ultron-pgdata"); err != nil || config.Exists(m.home) {
		t.Fatalf("he says it is gone: %v\n%s", err, out)
	}
	if _, err := m.uninstall(t, j, "--yes", "--volume-gone", "ultron-pgdata"); err == nil || !strings.Contains(err.Error(), "goes with --data") {
		t.Fatalf("--volume-gone alone: %v", err)
	}
}

// A Docker that does not name its engine, as podman has no contexts, could be
// another one: --data deletes nothing there, and the rest still goes.
func TestUninstallDataWhereNoEngineIsNamed(t *testing.T) {
	for _, mute := range []string{"context", "info"} {
		m, j, e := installed(t)
		noDocker(t, func(ctx context.Context, args ...string) (string, error) {
			if args[0] == mute {
				return "", errors.New("unknown command")
			}
			return e.docker(ctx, args...)
		})
		before := tree(t, m.user)
		out, err := m.uninstall(t, j, "--yes", "--data", "ultron")
		if err == nil || !strings.Contains(err.Error(), "nothing was touched: Docker does not say which ") {
			t.Fatalf("%s: %v\n%s", mute, err, out)
		}
		if d := differ(before, tree(t, m.user)); len(d) > 0 || len(j.calls) > 0 || len(e.volume) != 1 || len(e.up) != 2 {
			t.Fatalf("%s: it changed %q, launchctl %q, docker %+v", mute, d, j.calls, e)
		}
		if out, err := m.uninstall(t, j, "--yes"); err != nil || !e.clean() || len(e.volume) != 1 {
			t.Fatalf("%s, without --data: %v\n%s", mute, err, out)
		}
	}
}

// A copy of the volume in another Docker looks like the real one: the plan says
// where it is, and a Docker that is changed after it deletes nothing.
func TestUninstallDataNamesTheDocker(t *testing.T) {
	m, j, e := installed(t)
	e.context, e.up, e.made, e.nets, e.images = "remote", nil, nil, nil, nil
	out, err := m.uninstall(t, j, "--plan", "--data", "ultron")
	if err != nil {
		t.Fatal(err)
	}
	says(t, out, "context remote (unix:///run/docker.sock), engine docker-desktop, Docker Desktop", "no container uses it here", "docker context ls")
	real := confirm
	t.Cleanup(func() { confirm = real })
	confirm = func(context.Context, io.Writer, string) (bool, error) { e.context = "other"; return true, nil }
	_, err = m.uninstall(t, j, "--data", "ultron")
	if err == nil || !strings.Contains(err.Error(), "another one now") || len(e.volume) != 1 || !config.Exists(config.PGPasswordPath(m.home)) {
		t.Fatalf("the context changed at the question: %v, volumes %q", err, e.volume)
	}
	m, j, _ = installed(t)
	if out, err := m.uninstall(t, j, "--plan", "--data", "ultron"); err != nil || strings.Contains(out, "no container uses it") || !strings.Contains(out, "context desktop-linux") {
		t.Fatalf("with its containers: %v\n%s", err, out)
	}
}

// An uninstall that did not end took the hooks out itself: an install after it
// puts them back.
func TestInstallAfterAnUninstallThatStopped(t *testing.T) {
	m, j, e := installed(t)
	e.stuck = "ultron-pg"
	ctx, stop := context.WithCancel(t.Context())
	noDocker(t, func(c context.Context, args ...string) (string, error) {
		if args[0] == "stop" {
			stop()
		}
		return e.docker(c, args...)
	})
	if err := uninstallCmd(ctx, []string{"--yes"}, j.ctl, io.Discard); err == nil || !m.layout().BinIsOurs() {
		t.Fatalf("it is no stopped uninstall: %v", err)
	}
	if plan, err := m.wire(t, j, false); err != nil || !strings.Contains(plan, "hooks: 12 entries go into") || !j.loaded["dev.ultron.backup"] {
		t.Fatalf("%v\n%s", err, plan)
	}
}

// Docker Desktop went and its command stayed: nothing will ever answer.
func TestUninstallDataWithOnlyTheDockerCommand(t *testing.T) {
	m, j, e := installed(t)
	e.off = errors.New("Cannot connect to the Docker daemon")
	_, err := m.uninstall(t, j, "--yes", "--data", "ultron")
	if err == nil {
		t.Fatal("no error")
	}
	says(t, err.Error(), "start Docker", "command -v docker", "--volume-gone ultron-pgdata")
}

// The Ctrl-C comes when all but the data is gone: the last look sees it.
func TestUninstallStoppedBeforeTheData(t *testing.T) {
	m, j, e := installed(t)
	e.off = exec.ErrNotFound // no docker command is left to see the Ctrl-C
	ctx, stop := context.WithCancel(t.Context())
	bin := m.layout().Bin
	err := uninstallCmd(&goneContext{Context: ctx, stop: stop, path: bin}, []string{"--yes", "--data", "ultron", "--volume-gone", "ultron-pgdata"}, j.ctl, io.Discard)
	if config.Exists(bin) {
		t.Fatal("it stopped before the command went, so it proves nothing")
	}
	if err == nil || !strings.Contains(err.Error(), "stopped") || !config.Exists(config.PGPasswordPath(m.home)) {
		t.Fatalf("the data went after the Ctrl-C: %v", err)
	}
}

// goneContext ends once path is gone.
type goneContext struct {
	context.Context
	stop context.CancelFunc
	path string
}

func (c *goneContext) Err() error {
	if _, err := os.Lstat(c.path); err != nil {
		c.stop()
	}
	return c.Context.Err()
}

// A Ctrl-C ends the docker commands: what comes after them must not go on.
func TestUninstallStopped(t *testing.T) {
	for name, at := range map[string]string{"in the containers": "stop", "in the volume": "volume rm"} {
		t.Run(name, func(t *testing.T) {
			m, j, e := installed(t)
			ctx, stop := context.WithCancel(t.Context())
			noDocker(t, func(c context.Context, args ...string) (string, error) {
				if strings.HasPrefix(strings.Join(args, " "), at) {
					stop()
				}
				if err := c.Err(); err != nil {
					return "", err
				}
				return e.docker(c, args...)
			})
			var out bytes.Buffer
			err := uninstallCmd(ctx, []string{"--yes", "--data", "ultron"}, j.ctl, &out)
			if err == nil {
				t.Fatalf("no error\n%s", out.String())
			}
			if !config.Exists(config.PGPasswordPath(m.home)) || !slices.Contains(e.volume, "ultron-pgdata") {
				t.Fatalf("the data went on going: %v", err)
			}
			if at == "stop" {
				says(t, err.Error(), "stopped", "uninstall")
				if !config.Exists(m.layout().Bin) {
					t.Error("the command went after the Ctrl-C")
				}
			}
		})
	}
	// Before the first part: his hooks and jobs stay too.
	m, j, _ := installed(t)
	before := tree(t, m.user)
	ctx, stop := context.WithCancel(t.Context())
	real := confirm
	t.Cleanup(func() { confirm = real })
	confirm = func(context.Context, io.Writer, string) (bool, error) { stop(); return true, nil }
	if err := uninstallCmd(ctx, nil, j.ctl, io.Discard); err == nil {
		t.Fatal("no error")
	}
	if d := differ(before, tree(t, m.user)); len(j.calls) > 0 || len(d) > 0 && !slices.Equal(d, []string{".local/share/ultron/install.lock"}) {
		t.Fatalf("it changed %q, launchctl %q", d, j.calls)
	}
}

// What --data takes, what it leaves, and whose work goes with it.
func TestUninstallPlanNamesHisOwn(t *testing.T) {
	m, j, _ := installed(t)
	dumps := filepath.Join(m.user, "dumps")
	putFile(t, filepath.Join(dumps, "ultron.dump"), "everything", 0o600)
	u, err := config.LoadUser(m.home)
	if err != nil {
		t.Fatal(err)
	}
	u.Backup = []byte(fmt.Sprintf(`{"repository":"/Volumes/backup/r","dump_dir":%q,"sets":[{"name":"home","paths":["/x"]}]}`, dumps))
	if err := config.SaveUser(m.home, u); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(m.home, "models", "his.bin"), "x", 0o600)
	b, _ := os.ReadFile(m.plist("agent"))
	putFile(t, m.plist("agent"), strings.Replace(string(b), "<integer>5</integer>", "<integer>12</integer>", 1), 0o644)
	out, err := m.uninstall(t, j, "--plan", "--data", "ultron")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	says(t, out, dumps+": the full dumps of the database", "in "+m.home+": config.json, ", "memory, models",
		"somebody changed "+m.plist("agent")+": it goes too, with no copy", "dev.ultron.lane.demo-app runs: a session at work in it is ended")
	if strings.Contains(out, "changed "+m.plist("index")) || strings.Contains(out, "backfill") {
		t.Errorf("it names what is not so\n%s", out)
	}
	if out, err = m.uninstall(t, j, "--yes", "--data", "ultron"); err != nil || !config.Exists(filepath.Join(dumps, "ultron.dump")) {
		t.Fatalf("%v\n%s", err, out)
	}
	// Inside the home the dumps go, and are no news.
	m, j, _ = installed(t)
	if out, err := m.uninstall(t, j, "--plan", "--data", "ultron"); err != nil || strings.Contains(out, "full dumps") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUninstallNamesWhatStays(t *testing.T) {
	m, j, e := installed(t)
	e.stuck = "ultron-brain:abc"
	j.lasts = 1 << 20 // the jobs never end
	out, err := m.uninstall(t, j, "--yes")
	if err == nil {
		t.Fatalf("no error\n%s", out)
	}
	says(t, err.Error(), "dev.ultron.agent still runs", "ultron-brain:abc")
	if !config.Exists(m.plist("agent")) || config.Exists(m.layout().Bin) || !slices.Equal(e.images, []string{"ultron-brain:abc"}) || len(e.made) > 0 {
		t.Errorf("%+v", e)
	}
}

// The plan names the status line that will call a command that is gone, and no
// other status line.
func TestUninstallNamesTheStatusLine(t *testing.T) {
	m, j, _ := installed(t)
	path := m.settings()
	const line = `the "statusLine" entry of `
	set := func(command string) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var all map[string]any
		if err := json.Unmarshal(b, &all); err != nil {
			t.Fatal(err)
		}
		all["statusLine"] = map[string]string{"type": "command", "command": command}
		if b, err = json.Marshal(all); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, other := range []string{"~/bin/mine", `"$HOME/.local/bin/ultron-demo" statusline`} {
		set(other)
		if out, err := m.uninstall(t, j, "--plan"); err != nil || strings.Contains(out, line) {
			t.Errorf("the status line %s is not this install's: %v\n%s", other, err, out)
		}
	}
	set(`"$HOME/.local/bin/ultron" statusline`)
	out, err := m.uninstall(t, j, "--plan")
	if err != nil {
		t.Fatal(err)
	}
	says(t, out, line+path+": delete it by hand")
}

func TestUninstallKnowsItsStatusLine(t *testing.T) {
	for cmd, want := range map[string][2]bool{ // of ultron, of ultron-demo
		`"$HOME/.local/bin/ultron" statusline`:                    {true, false},
		`ultron statusline`:                                       {true, false},
		`sh -c '"$HOME/.local/bin/ultron" statusline'`:            {true, false},
		`x=$("$HOME/.local/bin/ultron" statusline); echo "$x"`:    {true, false},
		`"$HOME/.local/bin/ultron" statusline; date`:              {true, false},
		`ultron statusline-old`:                                   {},
		`~/bin/keep | ultron statusline`:                          {true, false},
		`/Users/alice/ultron/.local/bin/ultron statusline`:        {true, false},
		`"/Users/alice/ultron/.local/bin/ultron-demo" statusline`: {false, true},
		`ultron-demo statusline`:                                  {false, true},
		`'/Users/alice/ultron demo/bin/ultron-demo' statusline`:   {false, true},
		`/Users/alice/ultron/bin/mine statusline`:                 {},
		`/Users/alice/ultron statusline-of-mine`:                  {},
		`my-ultron statusline`:                                    {},
	} {
		for i, bin := range []string{"/Users/alice/.local/bin/ultron", "/Users/alice/.local/bin/ultron-demo"} {
			if got := callsStatusLine(cmd, bin); got != want[i] {
				t.Errorf("%s calls %s: %v, want %v", cmd, bin, got, want[i])
			}
		}
	}
}

// Another home's containers and jobs are not this one's to take.
func TestUninstallOfAnotherHome(t *testing.T) {
	m, j, e := installed(t)
	e.label = filepath.Join(m.user, "elsewhere")
	if out, err := m.uninstall(t, j, "--yes"); err == nil || !strings.Contains(err.Error(), "belongs to the Ultron home "+e.label) || len(e.made) != 3 || len(e.images) != 3 {
		t.Fatalf("%v, %+v\n%s", err, e, out)
	}
	m, j, _ = installed(t)
	before := tree(t, m.user)
	t.Setenv("ULTRON_HOME", filepath.Join(m.user, "typo"))
	if err := os.Mkdir(filepath.Join(m.user, "typo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.uninstall(t, j, "--yes", "--data", "ultron"); err == nil || !strings.Contains(err.Error(), "not the default home") {
		t.Fatalf("a home without a config took the first one's: %v", err)
	}
	if d := differ(before, tree(t, m.user)); !slices.Equal(d, []string{"typo"}) || len(j.calls) > 0 {
		t.Fatalf("it changed %q, launchctl %q", d, j.calls)
	}
}

func TestUninstallData(t *testing.T) {
	m, j, e := installed(t)
	before := tree(t, m.user)
	for _, name := range []string{"", "ultron-pgdata", "Ultron"} {
		if _, err := m.uninstall(t, j, "--yes", "--data", name); err == nil || !strings.Contains(err.Error(), "type its name after --data: ultron") {
			t.Fatalf("--data %q: %v", name, err)
		}
	}
	if d := differ(before, tree(t, m.user)); len(d) > 0 || len(e.volume) != 1 {
		t.Fatalf("a wrong name changed %q", d)
	}
	putFile(t, filepath.Join(m.home, "my notes.md"), "his", 0o600)
	out, err := m.uninstall(t, j, "--yes", "--data", "ultron")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	says(t, out, filepath.Join(m.home, "my notes.md"), "for good")
	left, _ := os.ReadDir(m.home)
	if len(e.volume) != 0 || len(left) != 1 {
		t.Fatalf("volumes %q, left in the home %v", e.volume, left)
	}
	_ = os.Remove(filepath.Join(m.home, "my notes.md"))
	if out, err = m.uninstall(t, j, "--yes", "--data", "ultron"); err != nil || config.Exists(m.home) {
		t.Fatalf("again: %v\n%s", err, out)
	}
	if _, err = m.uninstall(t, j, "--yes", "--data", "ultron"); err != nil {
		t.Fatalf("a third time: %v", err)
	}
}

// Without tokens, versions and jobs there is still a way out; with tokens it
// is an operator's verb.
func TestUninstallHalfAnInstall(t *testing.T) {
	m, j, e := newMac(t), newJobs(t), newEngine("")
	noDocker(t, e.docker)
	e.up = nil
	if err := os.WriteFile(operatorTokenFile(m.home), []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.uninstall(t, j, "--yes"); err == nil || len(e.made) != 3 {
		t.Fatalf("a wrong token: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(m.home, "tokens")); err != nil {
		t.Fatal(err)
	}
	out, err := m.uninstall(t, j, "--yes")
	if err != nil || !e.clean() {
		t.Fatalf("%v, %+v\n%s", err, e, out)
	}
	putFile(t, m.settings(), "{ // mine\n}", 0o600) // something cannot go, and still no folder is made
	if _, err := m.uninstall(t, j, "--yes"); err == nil {
		t.Error("comments and no error")
	}
	says(t, out, m.layout().Bin+" is not the link an install makes") // newMac's
	if !config.Exists(m.layout().Bin) || config.Exists(m.layout().Root) {
		t.Error("his file is gone, or a versions folder was made")
	}
}
