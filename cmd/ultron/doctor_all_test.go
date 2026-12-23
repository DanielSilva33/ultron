package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// mac is a scratch user, his home with a space in it, whose Ultron works.
type mac struct {
	user, home string
	port       int
	brain      *httptest.Server
	projects   string
	status     int
	dockerErr  error
	container  string // the state of the brain's container
	harvest    string // and its switch, "" for none
	embedder   string // and of the embedder's, "" for none
	unloaded   bool
	noClaude   bool
}

func (m *mac) doctor(t *testing.T) (string, error) {
	t.Helper()
	if !m.unloaded { // launchd has the job from the file an install wrote
		s, err := planServices(m.home, m.user, m.layout(), func(...string) error { return nil }, asked{})
		if err == nil && s[0].write {
			putFile(t, s[0].plist, string(s[0].want), 0o644)
		}
	}
	var out bytes.Buffer
	err := doctorAll(t.Context(), func(args ...string) error {
		if args[0] != "print" {
			t.Errorf("the doctor ran launchctl %q", args)
		}
		if m.unloaded {
			return exitCode(113)
		}
		return nil
	}, &out)
	return out.String(), err
}

func putFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func newMac(t *testing.T) *mac {
	t.Helper()
	m := &mac{user: filepath.Join(t.TempDir(), "Alice Doe"), projects: `[{"slug":"demo-app","last_seen":"2026-12-23T10:00:00Z"}]`, status: 200, container: "running"}
	m.home = filepath.Join(m.user, ".config", "ultron")
	t.Setenv("HOME", m.user)
	t.Setenv("ULTRON_HOME", m.home)
	t.Setenv("ULTRON_BRAIN_URL", "")
	var l net.Listener
	for m.port = 21000; l == nil; m.port++ { // brain.port ends before the ports ":0" gives
		l, _ = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", m.port))
	}
	m.port--
	m.brain = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte(`{"version":"abc"}`))
			return
		}
		w.WriteHeader(m.status)
		_, _ = w.Write([]byte(`{"projects":` + m.projects + `}`))
	}))
	_ = m.brain.Listener.Close()
	m.brain.Listener = l
	m.brain.Start()
	t.Cleanup(m.brain.Close)
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		if m.dockerErr != nil {
			return "", m.dockerErr
		}
		if strings.Join(args, " ") == "ps --all --format {{.Names}}|{{.State}}" {
			if m.embedder == "" {
				return "my-ultron-embedder|running", nil
			}
			return "my-ultron-embedder|running\nultron-embedder|" + m.embedder, nil
		}
		if args[0] == "container" {
			if m.container == "" {
				return "", errors.New("no such container")
			}
			if strings.Contains(args[3], "ULTRON_HARVEST") {
				return m.harvest, nil
			}
			return m.container, nil
		}
		return "", nil
	})
	realLook, realPort := lookPath, portTaken
	t.Cleanup(func() { lookPath, portTaken = realLook, realPort })
	lookPath = func(name string) (string, error) {
		if name == "claude" && m.noClaude || name == "ultron" {
			return "", exec.ErrNotFound
		}
		return "/usr/bin/" + name, nil
	}
	portTaken = func(int) bool { return false }

	root := filepath.Join(m.user, "code")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveUser(m.home, config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierTelemetry, Brain: []byte(fmt.Sprintf(`{"port":%d,"vector_search":false}`, m.port))}); err != nil {
		t.Fatal(err)
	}
	if err := token([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(m.user, ".local", "bin", "ultron"), "", 0o755)
	var hooks []string
	for _, e := range install.HookEvents {
		hooks = append(hooks, fmt.Sprintf(`%q: [{"hooks": [{"type": "command", "command": "\"$HOME/.local/bin/ultron\" hook"}]}]`, e))
	}
	putFile(t, m.settings(), `{"hooks": {`+strings.Join(hooks, ",")+`}}`, 0o600)
	return m
}

func (m *mac) settings() string { return filepath.Join(m.user, ".claude", "settings.json") }

func TestDoctorAllGreen(t *testing.T) {
	m := newMac(t)
	out, err := m.doctor(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "RED") || strings.Count("\n"+out, "\nok ") != 8 || !strings.Contains(out, "ok    search    by words, a choice (brain.vector_search)\n") ||
		!strings.Contains(out, "projects seen: 1") || !strings.HasSuffix(out, fmt.Sprintf("The board: http://127.0.0.1:%d (sign in with the token in %s/tokens/agent)\n", m.port, m.home)) {
		t.Errorf("got\n%s", out)
	}
}

// The config says what is asked for, docker what there is.
func TestDoctorLooksAtTheEmbedder(t *testing.T) {
	const again = "'%s/.local/bin/ultron' install --brain --from <the ultron repository> --yes"
	for name, c := range map[string]struct {
		key         string
		model       bool
		state       string
		green, mend string
		what        string
	}{
		"on and running":               {"true", true, "running", "by meaning and by words: the embedder runs", "", ""},
		"the model, no key":            {"", true, "running", "by meaning and by words: the embedder runs", "", ""},
		"on and stopped":               {"true", true, "exited", "", "'%s/.local/bin/ultron' brain up", "the embedder does not run (exited): search answers by words"},
		"the model, no key, stopped":   {"", true, "exited", "", "brain up", "the embedder does not run (exited)"},
		"on and dying":                 {"true", true, "restarting", "", "docker logs --tail 20 ultron-embedder", "the embedder starts and ends again"},
		"on, the brain made without":   {"true", true, "", "", again, "the brain was started without the embedder"},
		"on, no model":                 {"true", false, "exited", "", "or set brain.vector_search to false", "/models/granite-f16.gguf is missing"},
		"no key and no model":          {"", false, "", "", "\"vector_search\": false", "brain.vector_search is not set"},
		"off, and the embedder is up":  {"false", true, "running", "", again, "brain.vector_search is false and the embedder still runs"},
		"off, with the model, stopped": {"false", true, "exited", "by words, a choice", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			m.embedder = c.state
			u, err := config.LoadUser(m.home)
			if err != nil {
				t.Fatal(err)
			}
			u.Brain = []byte(fmt.Sprintf(`{"port":%d}`, m.port))
			if c.key != "" {
				u.Brain = []byte(fmt.Sprintf(`{"port":%d,"vector_search":%s}`, m.port, c.key))
			}
			if err := config.SaveUser(m.home, u); err != nil {
				t.Fatal(err)
			}
			if c.model {
				putFile(t, config.EmbedModelPath(m.home), "", 0o600)
			}
			out, err := m.doctor(t)
			line := vectorLine(placeOf(m.home), m.home)
			if c.green != "" {
				if err != nil || !strings.Contains(out, "ok    search    "+c.green) || strings.Contains(line, "warning") {
					t.Fatalf("%v\n%s\n%s", err, out, line)
				}
				return
			}
			if err == nil || strings.Count(out, "RED ") != 1 || !strings.Contains(out, "RED   search    ") || !strings.Contains(out, c.what) ||
				!strings.Contains(out, strings.ReplaceAll(c.mend, "%s", m.user)) || !strings.Contains(out, "ok    sessions") {
				t.Errorf("%v\n%s", err, out)
			}
			// --config reads files: it warns of what they lack, and of no container.
			if files := !c.model; files != strings.HasSuffix(line, "(warning)") || files && !strings.Contains(line, c.what) {
				t.Errorf("--config says %s", line)
			}
		})
	}
}

func TestDoctorAllWithNoSessionYet(t *testing.T) {
	m := newMac(t)
	m.projects = "[]"
	if out, err := m.doctor(t); err != nil || !strings.Contains(out, "wait  sessions  none yet: open Claude Code in a folder under "+m.user+"/code\n") {
		t.Errorf("a day without a session: %v\n%s", err, out)
	}
}

// Each fault: its sentence, its mend, and no red for what only follows.
func TestDoctorAllReds(t *testing.T) {
	const bin = "'%s/.local/bin/ultron'"
	for name, c := range map[string]struct {
		set        func(*testing.T, *mac)
		what, mend string // %s is the user's folder
		reds       int
	}{
		"no config": {func(_ *testing.T, m *mac) { _ = os.Remove(config.ConfigPath(m.home)) },
			"RED   config    there is no ", bin + " init", 1},
		"a fresh clone": {func(_ *testing.T, m *mac) { _ = os.RemoveAll(m.home) },
			"-     tokens    not looked at: config comes first", bin + " init", 1},
		"Claude Code never started": {func(_ *testing.T, m *mac) { _ = os.RemoveAll(filepath.Dir(m.settings())) },
			"RED   hook      no %s/.claude yet", "start Claude Code once, then run the install again: ", 1},
		"no projects": {func(_ *testing.T, m *mac) { _ = os.Remove(filepath.Join(m.user, "code")) },
			"RED   config    no projects folder is there: ", "mkdir -p '%s/code', or correct `roots`", 1},
		"a file for projects": {func(t *testing.T, m *mac) {
			_ = os.Remove(filepath.Join(m.user, "code"))
			putFile(t, filepath.Join(m.user, "code"), "", 0o600)
		}, "RED   config    no projects folder is there: ", "correct `roots`", 1},
		"no token": {func(_ *testing.T, m *mac) { _ = os.Remove(config.TokenPath(m.home, domain.ClassEdge)) },
			"/tokens/edge is missing", bin + " token init", 1},
		"open password": {func(_ *testing.T, m *mac) { _ = os.Chmod(config.PGPasswordPath(m.home), 0o644) },
			"RED   tokens    others may read ", "chmod 600 '%s/", 1},
		"docker stopped": {func(_ *testing.T, m *mac) { m.dockerErr = errors.New("exit status 1\nCannot connect") },
			"RED   docker    Docker is not running\n", "-> start it (`open -a Docker`) and wait until it is up. It said: Cannot connect", 1},
		"no brain": {func(_ *testing.T, m *mac) { m.brain.Close(); m.container = "" },
			"RED   brain     it was never started here", bin + " brain up", 1},
		"stopped brain": {func(_ *testing.T, m *mac) { m.brain.Close(); m.container = "exited" },
			"RED   brain     it is stopped", bin + " brain up\n", 1},
		"sick brain": {func(_ *testing.T, m *mac) { m.brain.Close() },
			"does not answer", "docker logs --tail 20 ultron-brain", 1},
		"port taken": {func(_ *testing.T, m *mac) {
			m.brain.Close()
			m.container = ""
			portTaken = func(int) bool { return true }
		}, "is taken by another program", "names it), or set brain.port in %s", 1},
		"old tokens": {func(_ *testing.T, m *mac) { m.status = 401 },
			"it does not know this home's tokens", "docker restart ultron-brain", 1},
		"no Claude Code": {func(_ *testing.T, m *mac) { m.noClaude = true; _ = os.RemoveAll(filepath.Dir(m.settings())) },
			"RED   hook      Claude Code is not on this Mac, there is nothing to record", "install it from https://claude.com/claude-code", 1},
		"no hook": {func(_ *testing.T, m *mac) { _ = os.Remove(m.settings()) },
			"RED   hook      Claude Code does not call ultron\n", " install   (in the folder", 1},
		"half a hook": {func(t *testing.T, m *mac) {
			putFile(t, m.settings(), `{"hooks":{"Stop":[{"hooks":[{"command":"ultron hook"}]}]}}`, 0o600)
		}, "does not call ultron on SessionStart, ", " install   (in the folder", 1},
		"another home's hook": {func(t *testing.T, m *mac) {
			b, _ := os.ReadFile(m.settings())
			putFile(t, m.settings(), strings.ReplaceAll(string(b), "bin/ultron", "bin/ultron-trial"), 0o600)
		}, "Claude Code does not call ultron\n", " install   (in the folder", 1},
		"no agent": {func(_ *testing.T, m *mac) { m.unloaded = true },
			"dev.ultron.agent is not installed", " install   (in the folder", 1},
		"lost events": {func(t *testing.T, m *mac) {
			m.projects = "[]"
			putFile(t, filepath.Join(config.SpoolDir(m.home), "2026-12-23.jsonl"), "{}\n", 0o600)
		}, "none reached the brain", "ultron-agent.log", 1},
		"docker and hook": {func(_ *testing.T, m *mac) { m.dockerErr = errors.New("x"); _ = os.Remove(m.settings()) },
			"-     brain     not looked at: docker comes first", " install   (in the folder", 2},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			c.set(t, m)
			out, err := m.doctor(t)
			mend := strings.ReplaceAll(c.mend, "%s", m.user)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("doctor: %d red;", c.reds)) || strings.Count(out, "RED ") != c.reds {
				t.Errorf("%v, want %d red", err, c.reds)
			}
			if !strings.Contains(out, strings.ReplaceAll(c.what, "%s", m.user)) || !strings.Contains(out, mend) || strings.Contains(out, "The board:") {
				t.Errorf("want %q and %q in\n%s", c.what, mend, out)
			}
		})
	}
}

func TestDoctorAllOfABrainElsewhere(t *testing.T) {
	m := newMac(t)
	m.dockerErr = errors.New("no docker here")
	other := httptest.NewServer(m.brain.Config.Handler)
	defer other.Close()
	t.Setenv("ULTRON_BRAIN_URL", other.URL)
	if out, err := m.doctor(t); err != nil || !strings.Contains(out, "not needed, the brain is at "+other.URL) || !strings.Contains(out, "search    not looked at: the embedder is beside the brain") {
		t.Errorf("%v\n%s", err, out)
	}
	// Its passwords, its hashes and the owner's token are on that machine.
	for _, p := range []string{config.PGPasswordPath(m.home), config.AppPasswordPath(m.home), config.ROPasswordPath(m.home), config.TokenHashesPath(m.home), operatorTokenFile(m.home)} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := m.doctor(t); err != nil || !strings.Contains(out, "ok    tokens    2 files in ") {
		t.Errorf("%v\n%s", err, out)
	}
	_ = os.Remove(config.TokenPath(m.home, domain.ClassAgent))
	if out, err := m.doctor(t); err == nil || !strings.Contains(out, "/tokens/agent is missing") {
		t.Errorf("%v\n%s", err, out)
	}
}

// The container runs, on the port it was started on.
func TestDoctorSeesAMovedPort(t *testing.T) {
	m := newMac(t)
	m.brain.Close()
	putFile(t, filepath.Join(m.layout().Root, "brain", "legacy-0123456789ab", "compose.yaml"), `- "127.0.0.1:7730:7730"`, 0o644)
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		switch line := strings.Join(args, " "); {
		case strings.Contains(line, "{{.Image}}"):
			return "sha256:0123456789ab", nil
		case args[0] == "image":
			return "{}", nil
		case args[0] == "container":
			return "running", nil
		}
		return "", nil
	})
	if out, _ := m.doctor(t); !strings.Contains(out, "started on another port than brain.port") || !strings.Contains(out, "ultron' brain up\n") {
		t.Error(out)
	}
}

// After an install the doctor is red for a missing hook that something
// depends on, however many are there, and warns of one that only adds detail.
func TestDoctorOfAHookLeftOut(t *testing.T) {
	detail := []string{"PreCompact", "PostCompact", "PermissionDenied"}
	m, _, _ := installed(t)
	noDocker(t, func(_ context.Context, args ...string) (string, error) {
		if args[0] == "container" && strings.Contains(args[3], "ULTRON_HARVEST") {
			return "off", nil
		}
		if args[0] == "container" {
			return "running", nil
		}
		return "27", nil
	})
	whole, _ := os.ReadFile(m.settings())
	without := func(events ...string) (string, error) {
		text := string(whole)
		for i, e := range events {
			if strings.Count(text, `"`+e+`"`) != 1 {
				t.Fatalf("%s is not there once", e)
			}
			text = strings.Replace(text, `"`+e+`"`, fmt.Sprintf(`"HisOwn%d"`, i), 1)
		}
		putFile(t, m.settings(), text, 0o600)
		return m.doctor(t)
	}
	for _, e := range install.HookEvents {
		loss, known := edge.HookLoss[e]
		if !known || (loss == "") != slices.Contains(detail, e) {
			t.Errorf("%s: loss %q, in the table %v", e, loss, known)
		}
		if loss == "" {
			continue
		}
		out, err := without(e)
		if err == nil || !strings.Contains(err.Error(), "doctor: 1 red;") {
			t.Errorf("without %s: %v", e, err)
		}
		says(t, out, "RED   hook      Claude Code does not call ultron on "+e+": "+loss+"\n", "install --all-hooks")
	}
	out, err := without(detail...)
	if err != nil || strings.Contains(out, "RED") {
		t.Errorf("a warning is no red: %v\n%s", err, out)
	}
	says(t, out, "warn  hook      Claude Code does not call ultron on PreCompact, PostCompact, PermissionDenied: ", "install --all-hooks", "ok    sessions  projects seen: 1", "The board: ")
	out, err = without(install.HookEvents[1:]...)
	if err == nil || strings.Contains(out, "warn") {
		t.Errorf("11 are missing: %v\n%s", err, out)
	}
	says(t, out, "RED   hook ", edge.HookLoss["PreToolUse"], "-     sessions  not looked at: hook comes first")
}
