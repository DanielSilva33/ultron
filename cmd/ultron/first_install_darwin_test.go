package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// trial runs scripts/first-install.sh with a docker, a launchctl and a go
// that only write down what they are asked: never this Mac's own.
type trial struct {
	t                   *testing.T
	dir, tmp, repo, bin string
	port, pg            int
}

const trialReadme = `# A program

## Install

` + "```sh" + `
export GOTOOLCHAIN=auto
git clone https://github.com/DanielSilva33/ultron.git && cd ultron
go run ./cmd/ultron init
go run ./cmd/ultron install
~/.local/bin/ultron brain up
~/.local/bin/ultron doctor
` + "```" + `

## Take it off

` + "```sh" + `
~/.local/bin/ultron uninstall
` + "```" + `
`

const stubDocker = `#!/bin/sh
d=$(cd "$(dirname "$0")/.." && pwd)
echo "docker $*" >>"$d/calls"
if [ -e "$d/dead" ]; then echo "Cannot connect to the Docker daemon" >&2; exit 1; fi
case "$1" in
  version) echo 27.0.0 ;;
  context) echo "unix://$d/docker.sock" ;;
  info) printf '%s\n' "$d/plugins/docker-buildx" "$d/plugins/docker-compose" ;;
  ps) if [ -e "$d/names" ]; then cat "$d/names"; fi ;;
  exec) echo "MemAvailable:   $(cat "$d/free") kB" ;;
esac
`

const stubLaunchctl = `#!/bin/sh
d=$(cd "$(dirname "$0")/.." && pwd)
echo "launchctl $*" >>"$d/calls"
case "$1" in print) exit 113 ;; esac
`

// The command's own steps: init writes what its flags say, install puts a
// command there whose brain up is the moment Docker dies.
const stubGo = `#!/bin/sh
d=$(cd "$(dirname "$0")/.." && pwd)
echo "go $*" >>"$d/calls"
if [ "$1" = build ]; then cp "$d/ultron.sh" "$3"; exit; fi
shift 2
verb=$1; shift
case "$verb" in
  init)
    project=ultron port=7730 pg=5440
    while [ $# -gt 0 ]; do
      case "$1" in --project) project=$2 ;; --port) port=$2 ;; --postgres-port) pg=$2 ;; esac
      shift
    done
    mkdir -p "$HOME/.config/ultron"
    echo "{\"brain\": {\"project\": \"$project\", \"port\": $port, \"postgres_port\": $pg}}" >"$HOME/.config/ultron/config.json"
    echo "next: ultron install" ;;
  install)
    mkdir -p "$HOME/.local/bin"
    printf '#!/bin/sh\necho "ultron $*" >>"%s/calls"\ntouch "%s/dead"\nexit 1\n' "$d" "$d" >"$HOME/.local/bin/ultron-trialhome"
    chmod +x "$HOME/.local/bin/ultron-trialhome"
    echo "next: ultron brain up" ;;
esac
`

// What the cases want to read, and the exit code each one has.
const stubUltron = `#!/bin/sh
echo "Claude Code is not on this Mac. Start Claude Code once, then run install again. RED"
echo "Docker is not running. Docker is not installed. port PORT is taken by another program. next:"
case "$1" in doctor) exit 1 ;; esac
case "$DOCKER_HOST" in *no.sock) exit 1 ;; esac
command -v docker >/dev/null || exit 1
if nc -z 127.0.0.1 PORT 2>/dev/null; then exit 1; fi
[ "$1" = init ] || exit 0
mkdir -p "$HOME/.config/ultron"
echo "{\"brain\": {\"project\": \"$3\", \"port\": $7, \"postgres_port\": $9}}" >"$HOME/.config/ultron/config.json"
`

func newTrial(t *testing.T, readme string) *trial {
	t.Helper()
	for _, p := range []string{"/usr/bin/expect", "/usr/bin/jq", "/usr/bin/nc", "/usr/bin/git"} {
		if _, err := os.Stat(p); err != nil {
			t.Skip(err)
		}
	}
	d := t.TempDir()
	tr := &trial{t: t, dir: d, tmp: filepath.Join(d, "tmp"), repo: filepath.Join(d, "repo"), bin: filepath.Join(d, "bin"), port: freePort(t), pg: freePort(t)}
	for _, p := range []string{tr.tmp, tr.repo, tr.bin, filepath.Join(d, "home")} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tr.put("bin/docker", stubDocker)
	tr.put("bin/launchctl", stubLaunchctl)
	tr.put("bin/go", stubGo)
	tr.put("ultron.sh", strings.ReplaceAll(stubUltron, "PORT", strconv.Itoa(tr.port)))
	tr.put("free", "1600000\n")
	tr.put("calls", "")
	tr.put("repo/README.md", readme)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-qm", "A program"}} {
		c := exec.Command("/usr/bin/git", args...)
		c.Dir, c.Env = tr.repo, append(tr.env(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	return tr
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (tr *trial) put(name, text string) {
	tr.t.Helper()
	if err := os.WriteFile(filepath.Join(tr.dir, name), []byte(text), 0o755); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *trial) env() []string {
	return []string{"HOME=" + filepath.Join(tr.dir, "home"), "PATH=" + tr.bin + ":/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + tr.tmp, "USER=alice",
		"FIRST_INSTALL_REPO=" + tr.repo, fmt.Sprintf("TRIAL_PORT=%d", tr.port), fmt.Sprintf("TRIAL_PG_PORT=%d", tr.pg)}
}

// run gives the exit code, what it said and what the three were asked.
func (tr *trial) run(args ...string) (code int, said, calls string) {
	tr.t.Helper()
	script, err := filepath.Abs("../../scripts/first-install.sh")
	if err != nil {
		tr.t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(tr.t.Context(), 2*time.Minute)
	defer stop()
	c := exec.CommandContext(ctx, "/bin/bash", append([]string{script}, args...)...)
	c.Env, c.WaitDelay = tr.env(), 5*time.Second
	out, err := c.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		tr.t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(tr.dir, "calls"))
	if err != nil {
		tr.t.Fatal(err)
	}
	return c.ProcessState.ExitCode(), string(out), string(b)
}

func (tr *trial) tempFolders() []string {
	all, _ := filepath.Glob(filepath.Join(tr.tmp, "ultron first install.*"))
	return all
}

const installAsked = "go run ./cmd/ultron install"

// An init that did not take the trial's names made a home with the names of
// the first Ultron: an install there takes the live one's service label.
func TestFirstInstallStopsAtAHomeThatIsNotItsOwn(t *testing.T) {
	init := "go run ./cmd/ultron init\n"
	for name, line := range map[string]string{
		"a comment":       "go run ./cmd/ultron init   # asks two things\n",
		"a flag":          "go run ./cmd/ultron init --root ~/code\n",
		"both on a line":  "go run ./cmd/ultron init && go run ./cmd/ultron install\n",
		"names of README": "go run ./cmd/ultron init --project ultron --port 7730\n",
	} {
		t.Run(name, func(t *testing.T) {
			tr := newTrial(t, strings.Replace(trialReadme, init, line, 1))
			code, said, calls := tr.run()
			if code != 1 || !strings.Contains(said, "is not the trial's own") {
				t.Errorf("exit %d, it does not say why it stops:\n%s", code, said)
			}
			if strings.Contains(calls, installAsked) {
				t.Errorf("it installs from a home with the first Ultron's names:\n%s", calls)
			}
			if left := tr.tempFolders(); len(left) > 0 {
				t.Errorf("left %q", left)
			}
		})
	}
	t.Run("a clone line of another address", func(t *testing.T) {
		code, said, calls := newTrial(t, strings.Replace(trialReadme, "/ultron.git", "/moved.git", 1)).run()
		if code != 1 || !strings.Contains(said, "does not name the address") || strings.Contains(calls, installAsked) {
			t.Errorf("exit %d, it would clone what is published and not this commit:\n%s", code, said)
		}
	})
	t.Run("the trial's own", func(t *testing.T) {
		if _, said, calls := newTrial(t, trialReadme).run(); !strings.Contains(calls, installAsked) {
			t.Errorf("it never comes to install:\n%s\n%s", said, calls)
		}
	})
}

// On a Mac with no other Ultron there is nothing to compare.
func TestFirstInstallWithNoOtherUltron(t *testing.T) {
	code, said, _ := newTrial(t, trialReadme).run("--cases")
	if code != 0 || !strings.Contains(said, "== 0 faults") || !strings.Contains(said, "as before, 0 containers") {
		t.Errorf("exit %d:\n%s", code, said)
	}
}

// Docker dies while the brain starts: its containers come back with it, so
// what is left is named with the commands that clear it.
func TestFirstInstallCleansWhenDockerDies(t *testing.T) {
	tr := newTrial(t, trialReadme)
	code, said, calls := tr.run()
	if !strings.Contains(calls, "ultron brain up") {
		t.Fatalf("it never came to brain up:\n%s", said)
	}
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	for _, want := range []string{"left behind: ", "Docker does not answer", "docker rm -f trialhome-brain trialhome-migrate trialhome-pg", "docker volume rm trialhome-pgdata", "is not known"} {
		if !strings.Contains(said, want) {
			t.Errorf("it does not say %q", want)
		}
	}
	if left := tr.tempFolders(); len(left) > 0 {
		t.Errorf("the folder with the tokens stays: %q", left)
	}
	if t.Failed() {
		t.Log(said)
	}
}

func TestFirstInstallAsksForMemoryBeforeTheBuild(t *testing.T) {
	tr := newTrial(t, trialReadme)
	tr.put("free", "976562\n")
	code, said, calls := tr.run()
	if code != 1 || !strings.Contains(said, "Docker's machine has 999 MB of memory free, and a build beside what runs there wants 1000") {
		t.Errorf("exit %d:\n%s", code, said)
	}
	if strings.Contains(calls, "go run") || !strings.Contains(calls, "docker buildx rm trialhome-builder") {
		t.Errorf("it goes on, or its builder stays:\n%s", calls)
	}
	tr.put("free", "976563\n")
	if _, said, calls = tr.run(); !strings.Contains(calls, installAsked) {
		t.Errorf("1000 MB are not enough:\n%s", said)
	}
}

// A run that was killed cleans nothing: the next one names what it left.
func TestFirstInstallNamesWhatAKilledRunLeft(t *testing.T) {
	const names = "container trialhome-pg\n"
	left := func(t *testing.T, pid int) (*trial, string) {
		tr := newTrial(t, trialReadme)
		folder := filepath.Join(tr.tmp, "ultron first install.abc123")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		tr.put("names", names)
		tr.put("tmp/ultron first install.abc123/pid", strconv.Itoa(pid)+"\n")
		return tr, folder
	}
	t.Run("killed", func(t *testing.T) {
		dead := exec.Command("/usr/bin/true")
		if err := dead.Run(); err != nil {
			t.Fatal(err)
		}
		tr, folder := left(t, dead.Process.Pid)
		code, said, _ := tr.run()
		for _, want := range []string{"in use already", "a run that was killed left " + folder, "docker rm -f trialhome-brain trialhome-migrate trialhome-pg", "rm -rf '" + folder + "'"} {
			if !strings.Contains(said, want) {
				t.Errorf("it does not say %q", want)
			}
		}
		if _, err := os.Stat(folder); code != 1 || err != nil {
			t.Errorf("exit %d, %v: it only says how", code, err)
		}
		if t.Failed() {
			t.Log(said)
		}
	})
	t.Run("another one runs", func(t *testing.T) {
		busy := exec.Command("/bin/bash", "-c", "sleep 60; :", "first-install.sh")
		busy.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := busy.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = syscall.Kill(-busy.Process.Pid, syscall.SIGKILL); _ = busy.Wait() }()
		tr, folder := left(t, busy.Process.Pid)
		if code, said, _ := tr.run(); code != 1 || !strings.Contains(said, "another run of this script goes on in "+folder) || strings.Contains(said, "docker rm -f") {
			t.Errorf("exit %d:\n%s", code, said)
		}
	})
	t.Run("only its folder", func(t *testing.T) {
		tr, folder := left(t, 1) // another program has the number by now
		tr.put("names", "")
		_, said, calls := tr.run()
		first, _, _ := strings.Cut(said, "== a published repository")
		if !strings.Contains(first, "a run that was killed left "+folder) || strings.Contains(first, "docker rm -f") || !strings.Contains(calls, installAsked) {
			t.Errorf("it stops, or says nothing of the folder:\n%s", said)
		}
	})
	t.Run("nothing left", func(t *testing.T) {
		tr := newTrial(t, trialReadme)
		tr.put("names", names)
		if _, said, _ := tr.run(); !strings.Contains(said, "in use already") || strings.Contains(said, "docker rm -f") {
			t.Errorf("it offers to delete what no run of it left:\n%s", said)
		}
	})
}
