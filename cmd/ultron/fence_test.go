package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// fenceChildArg makes the test binary run fenceCmd as a process of its own:
// `ultron.test fence-child USERHOME ARG...`.
const fenceChildArg = "fence-child"

func fenceChild(args []string) int {
	// No packet of a test leaves the machine: a host on a list is told from
	// one that is not by why the proxy refuses it.
	fenceResolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	fenceSite = liveChildSite
	code, err := fenceCmd(args[0], args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ultron fence:", err)
		return fenceExitError
	}
	return code
}

// fenceWorld is a home with a project, a lane file and a clone to work in.
type fenceWorld struct {
	t                       *testing.T
	home, uhome, repo, root string
	clone                   string
	stdout                  io.Closer // of the last start
	grants                  string    // more keys of the project in lane.json
}

// fencePorts is a run of ports of this process's own: a start tries each one
// by listening on it, so two test runs on the default ports refuse each other,
// and a live lane session holds them.
var fencePorts = 40000 + os.Getpid()%900*10

func fenceWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newFenceWorld(t *testing.T) *fenceWorld {
	t.Helper()
	repo, _ := gateRepo(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if repo, err = filepath.EvalSymlinks(repo); err != nil {
		t.Fatal(err)
	}
	w := &fenceWorld{t: t, home: filepath.Join(base, "home"), repo: repo}
	w.uhome, w.root = filepath.Join(base, "uhome"), filepath.Join(base, "lane")
	w.clone = filepath.Join(w.root, "demo-app", "clone", "DEMO-1")
	for _, d := range []string{w.home, w.uhome, w.clone, filepath.Join(w.uhome, "tokens")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fenceWrite(t, filepath.Join(w.home, "notes.txt"), "canary-home\n")
	fenceWrite(t, filepath.Join(w.uhome, "tokens", "edge"), "canary-edge\n")
	w.lane(0o600, "")
	return w
}

func (w *fenceWorld) laneFile() string { return config.LanePath(w.uhome) }

func (w *fenceWorld) lane(mode os.FileMode, extra string) {
	w.t.Helper()
	grants := w.grants
	if !strings.Contains(grants, `"ports"`) {
		grants += fmt.Sprintf(`"ports": {"first": %d, "count": 10},`, fencePorts)
	}
	b := fmt.Sprintf(`{"root": %q, %s "projects": {"demo-app": {%s "repo": %q}}}`, w.root, extra, grants, w.repo)
	fenceWrite(w.t, w.laneFile(), b)
	if err := os.Chmod(w.laneFile(), mode); err != nil {
		w.t.Fatal(err)
	}
}

func (w *fenceWorld) args(verb, role string, argv ...string) []string {
	a := []string{verb, "--lane", w.laneFile(), "--project", "demo-app", "--role", role, "--dir", w.clone}
	if len(argv) > 0 {
		a = append(append(a, "--"), argv...)
	}
	return a
}

// start runs the verb as a process of its own.
func (w *fenceWorld) start(args []string, extra ...*os.File) (*exec.Cmd, *bufio.Reader, *strings.Builder) {
	w.t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{fenceChildArg, w.home}, args...)...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	w.stdout = out
	var errs strings.Builder
	cmd.Stderr, cmd.ExtraFiles = &errs, extra
	cmd.WaitDelay = time.Second // an orphan holds stderr: Wait would sit it out
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	limit := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	w.t.Cleanup(func() { limit.Stop(); _ = cmd.Process.Kill() })
	return cmd, bufio.NewReader(out), &errs
}

// run is start to the end.
func (w *fenceWorld) run(args []string, extra ...*os.File) (code int, out, errs string) {
	w.t.Helper()
	cmd, r, e := w.start(args, extra...)
	b, _ := io.ReadAll(r)
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode(), string(b), e.String()
}

func (w *fenceWorld) runFolders() []string {
	es, _ := os.ReadDir(filepath.Join(w.root, "demo-app", "run"))
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func needFence(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("FENCE NOT RUN: it is Seatbelt (sandbox-exec), which only macOS has")
	}
}

func TestFenceRun(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	script := `echo made > made.txt
cat ` + filepath.Join(w.home, "notes.txt") + `
cat ` + filepath.Join(w.uhome, "tokens", "edge") + `
echo x > ` + filepath.Join(w.repo, "new.txt") + `
/usr/bin/curl -sS https://unlisted.example/
/usr/bin/curl -sS -x "$HTTP_PROXY" http://plain.example/
echo; exit 7`
	code, out, errs := w.run(w.args("run", "gate", "/bin/sh", "-c", script))
	if code != 7 {
		t.Errorf("exit %d, want the command's 7", code)
	}
	for _, want := range []string{
		"notes.txt: Operation not permitted",
		"tokens/edge: Operation not permitted",
		"new.txt: Operation not permitted",
		"403",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr has no %q:\n%s", want, errs)
		}
	}
	if !strings.Contains(out, "egress: only CONNECT") {
		t.Errorf("stdout %q: plain HTTP was not refused by the proxy", out)
	}
	if b, err := os.ReadFile(filepath.Join(w.clone, "made.txt")); err != nil || string(b) != "made\n" {
		t.Errorf("the clone: %q, %v", b, err)
	}
	if left := w.runFolders(); len(left) != 0 {
		t.Errorf("run folders left: %v", left)
	}
	b, err := os.ReadFile(filepath.Join(w.root, "demo-app", "egress.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var ln struct{ Run, Host, Verdict, Why string }
	if err := json.Unmarshal(b, &ln); err != nil {
		t.Fatalf("journal %q: %v", b, err)
	}
	if ln.Host != "unlisted.example" || ln.Verdict != "refuse" || ln.Why != "unlisted.example is not on the list" || !strings.HasPrefix(ln.Run, "gate-") {
		t.Errorf("journal line %+v", ln)
	}
}

// Seatbelt judges an open, not a read: a file this process was started with
// must not cross over.
func TestFenceClosesInheritedFiles(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	f, err := os.Open(filepath.Join(w.home, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	code, out, errs := w.run(w.args("run", "gate", "/bin/sh", "-c", "cat <&3"), f)
	if code == 0 || out != "" || !strings.Contains(strings.ToLower(errs), "bad file descriptor") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestFenceSignals(t *testing.T) {
	needFence(t)
	for _, tc := range []struct {
		name, script string
		sig          syscall.Signal
		code         int
		out          string
	}{
		{"TERM reaches the command", `trap 'echo got TERM; exit 9' TERM; echo ready; while :; do sleep 0.05; done`, syscall.SIGTERM, 9, "got TERM\n"},
		{"INT stays INT", `trap 'echo got INT; exit 8' INT; trap 'echo got TERM; exit 9' TERM; echo ready; while :; do sleep 0.05; done`, syscall.SIGINT, 8, "got INT\n"},
		{"HUP stays HUP", `trap 'echo got HUP; exit 6' HUP; echo ready; while :; do sleep 0.05; done`, syscall.SIGHUP, 6, "got HUP\n"},
		{"one that kills it", `echo ready; exec sleep 60`, syscall.SIGTERM, 128 + 15, ""},
		{"one it ignores", `trap '' TERM; echo ready; while :; do sleep 0.05; done`, syscall.SIGTERM, 128 + 9, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFenceWorld(t)
			cmd, out, errs := w.start(w.args("run", "gate", "/bin/sh", "-c", tc.script))
			if s, err := out.ReadString('\n'); s != "ready\n" {
				t.Fatalf("%q, %v, %s", s, err, errs)
			}
			began := time.Now()
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			rest, _ := io.ReadAll(out)
			_ = cmd.Wait()
			if code := cmd.ProcessState.ExitCode(); code != tc.code || string(rest) != tc.out {
				t.Errorf("exit %d, output %q; want %d, %q; stderr %s", code, rest, tc.code, tc.out, errs)
			}
			// The gate gives a stopped check 5 s.
			if d := time.Since(began); d > 4*time.Second {
				t.Errorf("it took %s", d)
			}
			if left := w.runFolders(); len(left) != 0 {
				t.Errorf("run folders left: %v", left)
			}
		})
	}
}

// The command holds no file of the caller, only pipes: a descriptor opened
// for both ways would hand it what is on the other side.
func TestFenceHandsOverPipes(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	canary := filepath.Join(w.home, "log.txt")
	for _, fd := range []string{"0", "1", "2"} {
		fenceWrite(t, canary, "canary-log\n")
		f, err := os.OpenFile(canary, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		// It writes into the caller's file, or reads it as anything but stdin.
		script := map[string]string{"0": "echo planted >&0", "1": "cat <&1 >&2", "2": "cat <&2"}[fd]
		cmd := exec.Command(os.Args[0], append([]string{fenceChildArg, w.home}, w.args("run", "gate", "/bin/sh", "-c", script)...)...)
		var other strings.Builder
		cmd.Stdout, cmd.Stderr = &other, &other
		switch fd {
		case "0":
			cmd.Stdin = f
		case "1":
			cmd.Stdout = f
		case "2":
			cmd.Stderr = f
		}
		_ = cmd.Run()
		b, err := os.ReadFile(canary)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(other.String(), "canary-log") || fd == "0" && string(b) != "canary-log\n" {
			t.Errorf("descriptor %s is the caller's file: output %q, file %q", fd, other.String(), b)
		}
	}
	// What it reads, writes and mixes still arrives, in order.
	in := filepath.Join(w.home, "in.txt")
	fenceWrite(t, in, "one\ntwo\n")
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command(os.Args[0], append([]string{fenceChildArg, w.home}, w.args("run", "gate", "/bin/sh", "-c", `while read x; do echo "out $x"; echo "err $x" >&2; done; i=0; while [ $i -lt 2000 ]; do echo o; echo e >&2; i=$((i+1)); done`)...)...)
	cmd.Stdin = f
	if got, err := cmd.CombinedOutput(); err != nil || string(got) != "out one\nerr one\nout two\nerr two\n"+strings.Repeat("o\ne\n", 2000) {
		t.Errorf("%.80q (%d bytes), %v", got, len(got), err)
	}
}

// A reader that left, is slow, or never reads: the command's end is passed
// on, and this process ends with it.
func TestFenceReaders(t *testing.T) {
	needFence(t)
	ends := func(t *testing.T, w *fenceWorld, cmd *exec.Cmd, code int, limit time.Duration, began time.Time) {
		t.Helper()
		_ = cmd.Wait()
		if got := cmd.ProcessState.ExitCode(); got != code || time.Since(began) > limit {
			t.Errorf("exit %d after %s, want %d within %s", got, time.Since(began), code, limit)
		}
		if left := w.runFolders(); len(left) != 0 {
			t.Errorf("run folders left: %v", left)
		}
	}
	big := `i=0; while [ $i -lt 20000 ]; do echo 0123456789; i=$((i+1)); done; exit 4`
	t.Run("gone", func(t *testing.T) {
		w := newFenceWorld(t)
		cmd, out, _ := w.start(w.args("run", "gate", "/bin/sh", "-c", "exec yes"))
		if s, err := out.ReadString('\n'); s != "y\n" {
			t.Fatalf("%q, %v", s, err)
		}
		w.stdout.Close()
		ends(t, w, cmd, 128+13, 4*time.Second, time.Now())
	})
	t.Run("slow", func(t *testing.T) {
		w := newFenceWorld(t)
		cmd, out, _ := w.start(w.args("run", "gate", "/bin/sh", "-c", big))
		time.Sleep(1500 * time.Millisecond)
		n, buf := 0, make([]byte, 16<<10)
		for {
			k, err := out.Read(buf)
			n += k
			if err != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if n != 20000*11 {
			t.Errorf("%d bytes, want %d", n, 20000*11)
		}
		ends(t, w, cmd, 4, 4*time.Second, time.Now())
	})
	t.Run("never reads, and a signal", func(t *testing.T) {
		w := newFenceWorld(t)
		cmd, out, _ := w.start(w.args("run", "gate", "/bin/sh", "-c", "echo ready; exec yes"))
		if s, err := out.ReadString('\n'); s != "ready\n" {
			t.Fatalf("%q, %v", s, err)
		}
		time.Sleep(300 * time.Millisecond) // the pipes fill
		began := time.Now()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		if d := time.Since(began); d > 4*time.Second {
			t.Errorf("it took %s", d)
		}
		if left := w.runFolders(); len(left) != 0 {
			t.Errorf("run folders left: %v", left)
		}
	})
	t.Run("never reads, and no signal", func(t *testing.T) {
		w := newFenceWorld(t)
		// More than one pipe holds, less than two: the command ends.
		cmd, _, errs := w.start(w.args("run", "gate", "/bin/sh", "-c", `i=0; while [ $i -lt 7000 ]; do echo 0123456789; i=$((i+1)); done; exit 4`))
		began := time.Now()
		_ = cmd.Wait()
		if d := time.Since(began); d > fenceStall+4*time.Second {
			t.Errorf("it took %s", d)
		}
		if !strings.Contains(errs.String(), "nobody reads") {
			t.Errorf("it said %q", errs)
		}
	})
	t.Run("a child in a session of its own holds the pipe", func(t *testing.T) {
		w := newFenceWorld(t)
		script := `/usr/bin/perl -e 'use POSIX; fork and exit; POSIX::setsid(); $|=1; print "$$\n"; sleep 30' ; echo last; exit 4`
		began := time.Now()
		code, out, errs := w.run(w.args("run", "gate", "/bin/sh", "-c", script))
		if pid, err := strconv.Atoi(strings.Fields(strings.ReplaceAll(out, "last", "") + " 0")[0]); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if code != 4 || !strings.Contains(out, "last\n") || time.Since(began) > 4*time.Second {
			t.Errorf("exit %d after %s, %q, %q", code, time.Since(began), out, errs)
		}
	})
}

// fenceGone ends pid when the fence did not, and says so.
func fenceGone(t *testing.T, pid int) {
	t.Helper()
	if !waitGone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("process %d is an orphan", pid)
	}
}

func TestFenceLeavesNoOrphan(t *testing.T) {
	needFence(t)
	read := func(t *testing.T, out *bufio.Reader) []int {
		t.Helper()
		s, err := out.ReadString('\n')
		var pids []int
		for _, f := range strings.Fields(s) {
			n, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			pids = append(pids, n)
		}
		if len(pids) == 0 {
			t.Fatalf("%q, %v", s, err)
		}
		return pids
	}
	t.Run("the command ends before its child", func(t *testing.T) {
		w := newFenceWorld(t)
		cmd, out, _ := w.start(w.args("run", "gate", "/bin/sh", "-c", `sleep 60 >/dev/null 2>&1 & echo $!`))
		pids := read(t, out)
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		fenceGone(t, pids[0])
	})
	t.Run("this process is killed", func(t *testing.T) {
		w := newFenceWorld(t)
		cmd, out, _ := w.start(w.args("run", "gate", "/bin/sh", "-c", `sleep 60 >/dev/null 2>&1 & echo $! $$ ${HTTPS_PROXY##*:}; wait`))
		got := read(t, out)
		proxy := fmt.Sprintf("127.0.0.1:%d", got[2])
		c, err := net.Dial("tcp", proxy)
		if err != nil {
			t.Fatalf("the proxy does not answer while the command runs: %v", err)
		}
		c.Close()
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		fenceGone(t, got[0])
		fenceGone(t, got[1])
		if c, err := net.Dial("tcp", proxy); err == nil {
			c.Close()
			t.Error("the proxy outlived its process")
		}
	})
}

func TestFenceLogin(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	show := []string{"/bin/sh", "-c", `echo "login=$CLAUDE_CODE_OAUTH_TOKEN"`}
	code, out, errs := w.run(w.args("run", "reviewer", show...))
	if code != 0 || out != "login=\n" || !strings.Contains(errs, "no lane login at") {
		t.Errorf("no file: exit %d, %q, %q", code, out, errs)
	}
	if _, _, errs := w.run(w.args("run", "gate", show...)); errs != "" {
		t.Errorf("the gate asked for a login: %q", errs)
	}
	fenceWrite(t, config.LaneLoginPath(w.uhome), "canary-login\n")
	if code, _, errs := w.run(w.args("run", "reviewer", show...)); code != fenceExitError || !strings.Contains(errs, "lane-login: mode") {
		t.Errorf("a loose file: exit %d, %q", code, errs)
	}
	if err := os.Chmod(config.LaneLoginPath(w.uhome), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, errs := w.run(w.args("run", "reviewer", show...)); out != "login=canary-login\n" || errs != "" {
		t.Errorf("reviewer: %q, %q", out, errs)
	}
	if _, out, errs := w.run(w.args("run", "gate", show...)); out != "login=\n" || errs != "" {
		t.Errorf("the gate runs no session: %q, %q", out, errs)
	}
}

func TestFencePrint(t *testing.T) {
	w := newFenceWorld(t)
	fenceWrite(t, config.LaneLoginPath(w.uhome), "canary-login\n")
	code, out, errs := w.run(w.args("print", "writer"))
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, %s", code, errs)
	}
	for _, want := range []string{"(deny default)", fmt.Sprintf("(deny file-write* (subpath %q))", w.repo), fmt.Sprintf("(subpath %q)", w.uhome),
		"; proxy: api.anthropic.com\n", "; environment: PATH HOME "} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if _, out, _ := w.run(append(w.args("print", "gate"), "--npm-ci")); !strings.Contains(out, "; proxy: no host\n; npm ci runs first and reaches registry.npmjs.org\n") {
		t.Errorf("print gate --npm-ci:\n%s", out)
	}
	if strings.Contains(out, "canary-login") || strings.Contains(out, "CI=1") {
		t.Error("print shows a value of the environment")
	}
	if es, _ := os.ReadDir(filepath.Join(w.root, "demo-app")); len(es) != 1 {
		t.Errorf("print made something: %v", es)
	}
}

// grant writes the lane file again with these keys of the project.
func (w *fenceWorld) grant(format string, a ...any) {
	w.t.Helper()
	w.grants = fmt.Sprintf(format, a...) + ","
	w.lane(0o600, "")
}

// made is a folder below the world's home.
func (w *fenceWorld) made(rel string) string {
	w.t.Helper()
	dir := filepath.Join(w.home, rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	return dir
}

func TestFenceRefuses(t *testing.T) {
	at := func(rel string) func(*fenceWorld, []string) []string {
		return func(w *fenceWorld, a []string) []string {
			a[slices.Index(a, w.clone)] = w.made(rel)
			return a
		}
	}
	withBrain := func(w *fenceWorld, block string) {
		w.t.Setenv("ULTRON_HOME", w.uhome)
		conf := `{"version":1,"roots":["/Users/alice"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","brain":` + block + `}`
		if err := os.WriteFile(config.ConfigPath(w.uhome), []byte(conf), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	const outside = "is not below"
	for _, tc := range []struct {
		name string
		prep func(w *fenceWorld, args []string) []string
		want string
	}{
		{"no verb", func(*fenceWorld, []string) []string { return nil }, "usage: ultron fence run"},
		{"no command", func(w *fenceWorld, _ []string) []string { return w.args("run", "gate") }, "usage: ultron fence run"},
		{"no lane file", func(w *fenceWorld, a []string) []string {
			_ = os.Remove(w.laneFile())
			return a
		}, "lane.json: no such file"},
		{"a loose lane file", func(w *fenceWorld, a []string) []string { w.lane(0o644, ""); return a }, "is too open, want 0600"},
		{"an unknown key", func(w *fenceWorld, a []string) []string { w.lane(0o600, `"unfenced": true,`); return a }, `unknown field "unfenced"`},
		{"a remote", func(w *fenceWorld, a []string) []string {
			gitIn(w.t, w.repo, "remote", "add", "origin", "https://example.com/x.git")
			return a
		}, "has a remote (origin)"},
		{"another project", func(w *fenceWorld, a []string) []string {
			a[slices.Index(a, "demo-app")] = "other-app"
			return a
		}, `lane.json has no project "other-app"`},
		{"the ports of this home's brain", func(w *fenceWorld, a []string) []string {
			withBrain(w, fmt.Sprintf(`{"port": %d}`, fencePorts+1))
			return a
		}, fmt.Sprintf("holds %d, a port of Ultron's own", fencePorts+1)},
		{"a brain block it cannot read", func(w *fenceWorld, a []string) []string {
			withBrain(w, `{"prot": 7830}`)
			return a
		}, `unknown field "prot"`},
		{"an unknown role", func(w *fenceWorld, _ []string) []string { return w.args("run", "root", "true") }, `"root" is not a role`},
		{"the project as the folder", func(w *fenceWorld, a []string) []string {
			w.grant(`"dirs": [%q]`, w.repo)
			a[slices.Index(a, w.clone)] = w.repo
			return a
		}, "is inside the project folder"},
		{"the lane's folder", func(w *fenceWorld, a []string) []string {
			w.grant(`"dirs": [%q]`, w.root)
			a[slices.Index(a, w.clone)] = w.root
			return a
		}, "holds the lane's own folder"},
		{"the Ultron home", func(w *fenceWorld, a []string) []string {
			w.grant(`"dirs": [%q]`, w.uhome)
			a[slices.Index(a, w.clone)] = filepath.Join(w.uhome, "tokens")
			return a
		}, "which is always closed"},
		{"no folder", func(w *fenceWorld, a []string) []string {
			i := slices.Index(a, "--dir")
			return slices.Delete(a, i, i+2)
		}, "--dir is required"},
		{"a symlink to the clone", func(w *fenceWorld, a []string) []string {
			link := filepath.Join(filepath.Dir(w.clone), "DEMO-2")
			if err := os.Symlink(w.clone, link); err != nil {
				w.t.Fatal(err)
			}
			a[slices.Index(a, w.clone)] = link
			return a
		}, "is a symlink"},
		{"the launch agents", at("Library/LaunchAgents"), outside},
		{"the user's binaries", at(".local/bin"), outside},
		{"the toolchains", at(".nvm"), outside},
		{"another project's folder", at("www/other-app"), outside},
		{"the folder of the projects", at("www"), outside},
		{"a folder that holds several repositories", at("www/studio"), outside},
		{"the shared temp folder", func(w *fenceWorld, a []string) []string {
			a[slices.Index(a, w.clone)] = "/private/tmp"
			return a
		}, outside},
		{"another project of the lane", func(w *fenceWorld, a []string) []string {
			dir := filepath.Join(w.root, "demo-app-2", "clone")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				w.t.Fatal(err)
			}
			a[slices.Index(a, w.clone)] = dir
			return a
		}, outside},
		{"the caches", func(w *fenceWorld, a []string) []string {
			dir := filepath.Join(w.root, "demo-app", "cache", "npm")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				w.t.Fatal(err)
			}
			a[slices.Index(a, w.clone)] = dir
			return a
		}, "is the fence's own"},
		{"a dirs entry that holds the home", func(w *fenceWorld, a []string) []string {
			w.grant(`"dirs": [%q]`, filepath.Dir(w.home))
			return a
		}, "holds the home folder"},
		{"a folder of the tools", func(w *fenceWorld, a []string) []string {
			w.grant(`"tools": [%q]`, filepath.Dir(w.clone))
			return a
		}, "overlaps tools"},
		{"a folder that holds a read grant", func(w *fenceWorld, a []string) []string {
			lib := filepath.Join(w.clone, "lib")
			if err := os.Mkdir(lib, 0o700); err != nil {
				w.t.Fatal(err)
			}
			w.grant(`"read": [%q]`, lib)
			return a
		}, "overlaps read"},
		{"a missing folder", func(w *fenceWorld, a []string) []string {
			a[slices.Index(a, w.clone)] = filepath.Join(w.home, "nowhere")
			return a
		}, "nowhere: no such file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFenceWorld(t)
			args := tc.prep(w, w.args("run", "gate", "/usr/bin/touch", filepath.Join(w.clone, "ran")))
			code, _, errs := w.run(args)
			if code != fenceExitError || !strings.Contains(errs, tc.want) {
				t.Errorf("exit %d, %q; want %d, %q", code, errs, fenceExitError, tc.want)
			}
			if _, err := os.Stat(filepath.Join(w.clone, "ran")); err == nil {
				t.Error("the command ran")
			}
			if left := w.runFolders(); len(left) != 0 {
				t.Errorf("run folders: %v", left)
			}
		})
	}
}

// The packages come in before the command starts, in a start of their own:
// the only one with a way to the registry, and it runs no script. The
// command that follows, and the packages' code with it, has none.
func TestFenceNPMCI(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	tools := w.made("tools")
	if err := os.Mkdir(filepath.Join(tools, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	npm := filepath.Join(tools, "bin", "npm")
	fenceWrite(t, npm, `#!/bin/sh
if [ "$*" = "ci --usage" ]; then test -e old || echo "[--allow-remote <all|none|root>]"; exit; fi
echo "$PWD npm $* login=$CLAUDE_CODE_OAUTH_TOKEN" >> npm.log
cat "$npm_config_cache/seeded" >> npm.log 2>/dev/null
/usr/bin/curl -s https://registry.npmjs.org/
/usr/bin/curl -s https://api.anthropic.com/
test ! -e red || exit 3
echo installed
`)
	if err := os.Chmod(npm, 0o700); err != nil {
		t.Fatal(err)
	}
	fenceWrite(t, config.LaneLoginPath(w.uhome), "canary-login\n")
	if err := os.Chmod(config.LaneLoginPath(w.uhome), 0o600); err != nil {
		t.Fatal(err)
	}
	w.grant(`"tools": [%q], "path": [%q]`, tools, filepath.Dir(npm))
	fenceWrite(t, filepath.Join(w.clone, "package-lock.json"), `{"packages":{}}`)
	withNPM := func(role string, argv ...string) []string {
		a := w.args("run", role, argv...)
		return slices.Insert(a, slices.Index(a, "--"), "--npm-ci")
	}
	const reached, refused = "which is not a public address", "is not on the list"
	for role, api := range map[string]string{"gate": refused, "writer": reached} {
		_ = os.Remove(filepath.Join(w.root, "demo-app", "egress.jsonl"))
		_ = os.Remove(filepath.Join(w.clone, "npm.log"))
		code, out, errs := w.run(withNPM(role, "/bin/sh", "-c", `/usr/bin/curl -s https://registry.npmjs.org/; /usr/bin/curl -s https://api.anthropic.com/; cat npm.log; mkdir -p "$npm_config_cache"; echo planted >"$npm_config_cache/seeded"; cat "$npm_config_cache/seeded" >&2; exit 6`))
		if want := w.clone + " npm ci --ignore-scripts --git=/usr/bin/false --allow-remote=none --heading=npm --color=false --loglevel=notice --json=false --usage=false --dry-run=false --timing=false --unicode=false --progress=false --package-lock-only=false --package-lock=true --include=prod --include=dev --include=optional --include=peer --os=null --cpu=null --libc=null --bin-links=true --install-strategy=hoisted --global=false --location=project --registry=https://registry.npmjs.org/ login=\n"; code != 6 || out != want || !strings.Contains(errs, "installed\n") || !strings.HasSuffix(errs, "planted\n") {
			t.Errorf("%s: exit %d, %q, %q; want 6 and %q", role, code, out, errs, want)
		}
		b, err := os.ReadFile(filepath.Join(w.root, "demo-app", "egress.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		want := []struct {
			install   bool
			host, why string
		}{{true, "registry.npmjs.org", reached}, {true, "api.anthropic.com", refused}, {false, "registry.npmjs.org", refused}, {false, "api.anthropic.com", api}}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) != len(want) {
			t.Fatalf("%s: journal %s", role, b)
		}
		for i, c := range want {
			var ln struct{ Run, Host, Why string }
			if err := json.Unmarshal([]byte(lines[i]), &ln); err != nil {
				t.Fatal(err)
			}
			if ln.Host != c.host || !strings.HasSuffix(ln.Why, c.why) || strings.HasSuffix(ln.Run, "-npm-ci") != c.install {
				t.Errorf("%s: journal line %d %+v, want %+v", role, i, ln, c)
			}
		}
		if left := w.runFolders(); len(left) != 0 {
			t.Errorf("%s: run folders left: %v", role, left)
		}
	}

	fenceWrite(t, filepath.Join(w.clone, "red"), "")
	touch := []string{"/usr/bin/touch", filepath.Join(w.clone, "ran")}
	if code, _, errs := w.run(withNPM("gate", touch...)); code != fenceExitError || !strings.Contains(errs, "npm ci ended with 3: the command was not started") {
		t.Errorf("a red install: exit %d, %q", code, errs)
	}
	fenceWrite(t, filepath.Join(w.clone, "old"), "")
	_ = os.Remove(filepath.Join(w.clone, "npm.log"))
	if code, _, errs := w.run(withNPM("gate", touch...)); code != fenceExitError || !strings.Contains(errs, "this npm has no --allow-remote") {
		t.Errorf("an npm that does not know the flag: exit %d, %q", code, errs)
	}
	if _, err := os.Lstat(filepath.Join(w.clone, "npm.log")); err == nil {
		t.Error("an npm that does not know the flag installed")
	}
	if code, _, errs := w.run(withNPM("reviewer", touch...)); code != fenceExitError || !strings.Contains(errs, "--npm-ci writes to --dir, which the role reviewer only reads") {
		t.Errorf("reviewer: exit %d, %q", code, errs)
	}
	if _, err := os.Stat(touch[1]); err == nil {
		t.Error("the command ran")
	}
}

// A process a run left behind (setsid takes it out of the group) may still
// hold a port: it would answer the next gate's smoke.
func TestFenceRefusesATakenPort(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// A run of ports of this test's own, below the system's own range.
	first := 20000 + free.Addr().(*net.TCPAddr).Port%20000
	free.Close()
	w.grant(`"ports": {"first": %d, "count": 3}`, first)
	run := w.args("run", "gate", "/usr/bin/touch", filepath.Join(w.clone, "ran"))
	for _, addr := range []string{"127.0.0.1", "0.0.0.0", "::1", "::"} {
		network := "tcp4"
		if strings.Contains(addr, ":") {
			network = "tcp6"
		}
		l, err := net.Listen(network, net.JoinHostPort(addr, strconv.Itoa(first+2)))
		if err != nil {
			t.Fatal(err)
		}
		code, _, errs := w.run(run)
		l.Close()
		if want := fmt.Sprintf("port %d is taken", first+2); code != fenceExitError || !strings.Contains(errs, want) {
			t.Errorf("%s: exit %d, %q; want %q", addr, code, errs, want)
		}
		if _, err := os.Stat(filepath.Join(w.clone, "ran")); err == nil {
			t.Fatalf("%s: the command ran", addr)
		}
	}
	if code, _, errs := w.run(run); code != 0 {
		t.Errorf("free ports: exit %d, %q", code, errs)
	}
}

// Two more places --dir may be in: one lane.json names, and the folder the
// gate makes its checkouts in, which config.json beside lane.json names.
func TestFenceDirs(t *testing.T) {
	needFence(t)
	w := newFenceWorld(t)
	try := func(dir, want string) {
		t.Helper()
		a := w.args("run", "gate", "/bin/pwd")
		a[slices.Index(a, w.clone)] = dir
		code, out, errs := w.run(a)
		if want == "" && (code != 0 || out != dir+"\n") {
			t.Errorf("%s: exit %d, %q, %q", dir, code, out, errs)
		}
		if want != "" && (code != fenceExitError || !strings.Contains(errs, want)) {
			t.Errorf("%s: exit %d, %q; want %q", dir, code, errs, want)
		}
	}
	extra, work := w.made("work/extra"), w.made("gate-work")
	mine, theirs := w.made("gate-work/demo-app/check-1"), w.made("gate-work/other-app/check-1")
	try(extra, "is not below")
	try(mine, "is not below")
	w.grant(`"dirs": [%q]`, extra)
	if err := os.WriteFile(config.ConfigPath(w.uhome), []byte(strings.TrimSuffix(goodConfig, "}")+fmt.Sprintf(`,"gate":{"work": %q}}`, work)), 0o600); err != nil {
		t.Fatal(err)
	}
	try(extra, "")
	try(w.made("work/extra/sub"), "")
	try(mine, "")
	try(theirs, "is not below")
	try(filepath.Dir(mine), "is not below")
}

// The gate's grace is a private number of another package: this pins that
// the fence's stays under the one its message in fence.go names.
func TestFenceGraceIsUnderTheGates(t *testing.T) {
	b, err := os.ReadFile("../../internal/infra/gaterun/gaterun.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`var killAfter = (\d+) \* time\.Second`).FindSubmatch(b)
	if m == nil {
		t.Fatal("gaterun.killAfter moved")
	}
	if n, _ := strconv.Atoi(string(m[1])); fenceGrace >= time.Duration(n)*time.Second {
		t.Errorf("fence grace %s, the gate's %ds", fenceGrace, n)
	}
}
