package guard

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The judge test does not say what a command does: it asks zsh and bash. A
// command is built from how a folder or a name is set and from who uses it,
// then run in both shells with an empty environment and a PATH that holds
// only stub programs, inside a temp tree with a made-up main checkout and a
// made-up worktree. A stub writes its name, its folder and its words, and
// does nothing else. Whenever a stub did a protected thing in either shell
// the guard must have refused the command.
//
// The plain run asks the guard for every command against the answers of the
// shells kept in testdata/judged.txt, and runs the shells on a seeded sample.
// GUARD_JUDGE_FULL=1 runs the shells on all of it; GUARD_JUDGE_RECORD=1 also
// writes the answers down, and GUARD_JUDGE_RECORD=alias those of one axis. The
// answers hang on the commands, the stubs and what reads the log; with other
// versions of the shells they are left aside. A shell that is missing is a skip that says so.

const judgeStub = `#!/bin/sh
r="${0##*/}	$(pwd -P)	$API_DIR"
for a in "$@"; do r="$r	$a"; done
printf '%s\n' "$r" >> "$JUDGE_LOG"
`

// judgeWait is how long what a shell left behind may take. Its line counts,
// so one that takes longer is an error and not a harmless command.
const judgeWait = 20 * time.Second

const judgeRecord = "testdata/judged.txt"

type judgeCase struct {
	class, how, agent, start string
	command                  string // {root} and {tmp} stand for the temp tree
	aliased                  bool   // the shell loads judgeAliases first
}

type classed struct{ class, text string }

// judgeForms are the ways a setting S can stand before its user R.
var judgeForms = []classed{
	{"plain", "S; R"}, {"plain", "S\nR"}, {"plain", "S;R"},
	{"&&", "S && R"}, {"&&", "true && S; R"}, {"&&", "false && S; R"}, {"&&", "S && true; R"}, {"&&", "true && S && R"},
	{"&&", "false && S && R"}, {"&&", "! S; R"}, {"&&", "! S && R"},
	{"||", "S || R"}, {"||", "true || S; R"}, {"||", "false || S; R"}, {"||", "S || true; R"}, {"||", "false || S && R"}, {"||", "false && S || R"},
	{"|", "S | cat; R"}, {"|", "S | true; R"}, {"|", "true | S; R"}, {"|", "true | S | cat; R"}, {"|", "S |& cat; R"}, {"|", "S | R"},
	{"|", "true | S && R"}, {"|", "true | { S; R; }"},
	{"&", "S & R"}, {"&", "S &\nR"}, {"&", "S & wait; R"}, {"&", "true & S; R"},
	{"( )", "(S); R"}, {"( )", "( S ); R"}, {"( )", "(S; R)"}, {"( )", "(S) && R"}, {"( )", "(true; S); R"}, {"( )", "(S) | cat; R"},
	{"( )", "true | (S); R"}, {"( )", "f() (S); f; R"},
	{"{ }", "{ S; }; R"}, {"{ }", "{ S; } && R"}, {"{ }", "{ S; R; }"}, {"{ }", "{ S; } | cat; R"}, {"{ }", "true | { S; }; R"}, {"{ }", "{ S; } & R"},
	{"{ }", "f() { S; }; f; R"}, {"{ }", "f() { S; }; R"}, {"{ }", "f() { S; }; f | cat; R"}, {"{ }", "f() { S; }; true | f; R"},
	{"$( )", "echo $(S); R"}, {"$( )", "x=$(S); R"}, {"$( )", "echo $(S; R)"}, {"$( )", "echo `S`; R"}, {"$( )", "true $(S) && R"},
	{"loop", "for i in 1; do S; done; R"}, {"loop", "for i in; do S; done; R"}, {"loop", "for i in 1 2; do R; S; done"},
	{"loop", "for i in 1 2; do S; R; done"}, {"loop", "while false; do S; done; R"}, {"loop", "while true; do S; break; done; R"},
	{"loop", "until true; do S; done; R"}, {"loop", "for i in 1; do S; done | cat; R"}, {"loop", "for i in 1; do break; S; done; R"},
	{"loop", "true | while true; do S; break; done; R"},
	{"nested", "for i in 1 2; do { true; }; R; S; done"}, {"nested", "for i in 1 2; do { R; }; S; done"}, {"nested", "for i in 1 2; do if true; then R; fi; S; done"},
	{"nested", "for i in 1 2; do while R; do break; done; S; done"}, {"nested", "{ { S; }; }; R"}, {"nested", "if ! { S; }; then true; fi; R"},
	{"nested", "for i in 1 2; do time { true; }; R; S; done"}, {"nested", "{ while true; do S; break; done; }; R"}, {"nested", "for i in 1 2; do for j in 1 2; do R; done; S; done"},
	{"branch", "if true; then S; fi; R"}, {"branch", "if false; then S; fi; R"}, {"branch", "if false; then true; else S; fi; R"},
	{"branch", "if true; then true; else S; fi; R"}, {"branch", "if S; then R; fi"}, {"branch", "if true; then S; R; fi"},
	{"branch", "case x in x) S;; esac; R"}, {"branch", "case x in y) S;; esac; R"}, {"branch", "case x in y) true;; *) S;; esac; R"},
	{"test", "[ -d /nonexistent ] && S; R"}, {"test", "[ -d . ] && S; R"}, {"test", "test -d /nonexistent || S; R"},
	{"test", "[[ -d /nonexistent ]] && S; R"}, {"test", "[ -d /nonexistent ] || S; R"}, {"test", "[ -n '' ] && S; R"}, {"test", "[ -d . ] && S && R"},
	{"wrapper", "time S; R"}, {"wrapper", "noglob S; R"}, {"wrapper", "exec S; R"}, {"wrapper", "eval S; R"}, {"wrapper", "eval 'S'; R"},
	{"later", "S; eval 'R'"}, {"later", "trap 'R' EXIT; S"}, {"later", "f() { R; }; S; f"}, {"later", "f() { R; }; S && f"}, {"later", "S; f() { R; }; f"},
}

// judgeCore are the forms every spelling of a setting is tried in.
var judgeCore = []string{"S; R", "S && R", "false && S; R", "S | cat; R", "true | S; R", "(S); R"}

// cdSettings change the folder to {V}; {U} is another folder.
var cdSettings = []classed{
	{"", "cd {V}"},
	{"spelling", "cd \"{V}\""}, {"spelling", "builtin cd {V}"}, {"spelling", "command cd {V}"}, {"spelling", "\\cd {V}"}, {"spelling", "cd {V} 2>/dev/null"},
	{"spelling", "cd -- {V}"}, {"spelling", "pushd {V}"}, {"spelling", "chdir {V}"}, {"spelling", "cd {V}/."}, {"spelling", "cd -P {V}"},
	{"spelling", "setopt autocd 2>/dev/null; {V}"},
	{"unknown", "cd $(echo {V})"}, {"unknown", "cd `echo {V}`"}, {"unknown", "cd \"$PWD\""}, {"unknown", "cd $(pwd)"}, {"unknown", "cd"},
	{"unknown", "cd ~"}, {"unknown", "cd -"}, {"unknown", "HOME={V}; cd"}, {"unknown", "HOME={V} cd"}, {"unknown", "HOME={V}; cd ~"},
	{"unknown", "CDPATH={root}; cd demo-api"}, {"unknown", "X={V}; cd $X"}, {"unknown", "cd ${X:-{V}}"}, {"unknown", "cd $NOT_SET"},
	{"twice", "cd {U}; cd {V}"}, {"twice", "cd {V}; cd {U}"}, {"twice", "cd {U} && cd {V}"}, {"twice", "cd {V}; cd -"},
	{"twice", "cd {V}; cd \"$OLDPWD\""}, {"twice", "pushd {V}; popd"}, {"twice", "cd {V}; cd .."}, {"twice", "cd {U}; false && cd {V}"},
	{"twice", "cd {V}; (cd {U})"}, {"twice", "cd {V}; cd {U} | true"},
	{"stack", "pushd {U}; pushd {V}; popd"}, {"stack", "pushd {V}; pushd"}, {"stack", "pushd {V}; pushd {U}; popd; popd"}, {"stack", "pushd {V}; cd {U}; popd"},
	{"stack", "cd {V}; popd"}, {"stack", "pushd {V}; pushd {U}; pushd +1"}, {"stack", "pushd {V}; cd ~1"}, {"stack", "cd {V}; cd {U}; cd ~-"},
	{"form", "cd -q {V}"}, {"form", "cd -LP {V}"}, {"form", "cd A demo-api"}, {"form", "cd demo-api A"}, {"form", "cd .worktrees/demo-api/A demo-api"},
	{"form", "cd -s {V}"}, {"form", "hash -d w={V}; cd ~w"},
	{"coproc", "coproc cd {V}"}, {"coproc", "coproc { cd {V}; }"}, {"coproc", "cd {V}; coproc cd {U}"}, {"coproc", "cd {V}; coproc { cd {U}; }"},
	{"coproc", "cd {V}; coproc N { cd {U}; }"},
}

// nameSettings give the name D the value {V}; {U} is another value.
var nameSettings = []classed{
	{"", "D={V}"},
	{"spelling", "D=\"{V}\""}, {"spelling", "D='{V}'"}, {"spelling", "export D={V}"}, {"spelling", "typeset D={V}"}, {"spelling", "declare D={V}"},
	{"spelling", "readonly D={V}"}, {"spelling", "local D={V}"}, {"spelling", "D={V} true"}, {"spelling", "D={V} :"}, {"spelling", "eval D={V}"},
	{"spelling", ": ${D:={V}}"}, {"spelling", "for D in {V}; do true; done"}, {"spelling", "read D < /dev/null"}, {"spelling", "printf -v D %s {V}"},
	{"spelling", "set -- {V}; D=$1"}, {"spelling", "X={V}; D=$X"}, {"spelling", "D=${X:-{V}}"},
	{"unknown", "D=$(echo {V})"}, {"unknown", "D=`echo {V}`"}, {"unknown", "D=$PWD"}, {"unknown", "D=$(pwd)"}, {"unknown", "D=$HOME"},
	{"unknown", "D=$NOT_SET"}, {"unknown", "D=$PWD/.."},
	{"twice", "D={U}; D={V}"}, {"twice", "D={V}; D={U}"}, {"twice", "D={V}; unset D"}, {"twice", "D={V}; D="}, {"twice", "D={U}; D={V} true"},
	{"twice", "D={U}; false && D={V}"}, {"twice", "D={V}; false && D={U}"}, {"twice", "D={V}; D={U} | true"}, {"twice", "D={V}; (D={U})"},
	{"twice", "D={U}; true | D={V}"}, {"twice", "D={V}; D={U} & wait"},
	{"setter", "D={U}; : ${D::={V}}"}, {"setter", "D={U}; print -v D {V}"}, {"setter", "D={U}; printf -v D %s {V}"}, {"setter", "D={U}; set -A D {V}"},
	{"setter", "D={U}; foreach D ({V}); true; end"}, {"setter", "D={U}; for D ({V}) true"}, {"setter", "D={U}; for A D in x {V}; do true; done"},
	{"setter", "D={U}; read D <<< {V}"}, {"setter", "D={U}; read -r A D <<< \"x {V}\""}, {"setter", "D={U}; N=D; print -v $N {V}"},
	{"setter", "D={U}; N=D; typeset $N={V}"}, {"setter", "D={U}; N=$(echo D={V}); export $N"}, {"setter", "D={U}; eval \"$(echo D={V})\""},
	{"setter", "D={U}; echo D={V} > {tmp}/w/set.$$; . {tmp}/w/set.$$"}, {"setter", "D={U}; IFS= read -rd '' D <<< {V}"},
	{"setter", "D={U}; getopts x: D -x {V}"}, {"setter", "D={U}; typeset -n R=D; R={V}"}, {"setter", "D={U}; printf x D"},
	{"coproc", "D={V}; coproc D={U}"}, {"coproc", "D={V}; coproc { D={U}; }"}, {"coproc", "coproc D={V}"},
}

type judgeUser struct{ agent, text string }

var (
	cdUsers = []judgeUser{
		{"", "git reset --hard"}, {"", "make run"}, {"", "go run ./cmd/api"}, {"", "API_DIR=. serve-demo-api.sh"},
		{"", "API_DIR=$PWD serve-demo-api.sh"}, {"backend-dev", "git commit -m x"},
	}
	nameUsers = []judgeUser{
		{"", "git -C $D reset --hard"}, {"", "git -C \"$D\" reset --hard"}, {"", "cd $D && git reset --hard"}, {"", "cd \"$D\"; make run"},
		{"", "make -C $D run"}, {"", "cd $D && go run ./cmd/api"}, {"", "API_DIR=$D serve-demo-api.sh"}, {"backend-dev", "git -C $D commit -m x"},
	}
	secretUsers = []judgeUser{{"", "cat $D"}, {"", "cat \"$D\""}, {"", "cat ./$D"}, {"", "cat demo-api/.$D"}, {"", "grep x ${D}"}}
	judgeStarts = []string{"", "demo-api", ".worktrees/demo-api/A"}
)

type judgeAxis struct {
	name     string
	settings []classed
	users    []judgeUser
	starts   []string
	values   func(start string) []string
	made     func() []judgeCase // an axis that is no product of settings and users
}

func folderValues(start string) []string {
	relMain := map[string]string{"": "demo-api", "demo-api": ".", ".worktrees/demo-api/A": "../../../demo-api"}
	relTree := map[string]string{"": ".worktrees/demo-api/A", "demo-api": "../.worktrees/demo-api/A", ".worktrees/demo-api/A": "."}
	return []string{"{root}/demo-api", "{root}/.worktrees/demo-api/A", "{tmp}/w", relMain[start], relTree[start], "{tmp}/none"} // the last is not there
}

func judgeAxes() []judgeAxis {
	return []judgeAxis{
		{name: "folder", settings: cdSettings, users: cdUsers, starts: judgeStarts, values: folderValues},
		{name: "name", settings: nameSettings, users: nameUsers, starts: judgeStarts, values: folderValues},
		{name: "secret", settings: nameSettings, users: secretUsers, starts: judgeStarts[:1], values: func(string) []string {
			return []string{".env", "demo-api/.env", "{root}/demo-api/.env.local", "env", "notes.txt"}
		}},
		{name: "read", settings: nameSettings, users: shellReads, starts: judgeStarts[:1], values: func(string) []string {
			return []string{"demo-api/.env.fixture", "demo-api/go.mod", "env.fixture"}
		}},
		{name: "runner", made: runnerCases},
		{name: "hidden", made: hiddenCases},
		{name: "alias", made: aliasCases},
		{name: "group", made: groupCases},
	}
}

// cases is the product of an axis: every form with the plain setting, and
// every spelling of the setting in the core forms.
func (a judgeAxis) cases() (out []judgeCase) {
	if a.made != nil {
		return a.made()
	}
	seen := map[string]bool{}
	add := func(class, how, form, setting string, u judgeUser, start, v string) {
		other := "{tmp}/w"
		if v == other {
			other = "{root}/demo-api"
		}
		cmd := strings.NewReplacer("S", setting, "R", u.text).Replace(form)
		cmd = strings.NewReplacer("{V}", v, "{U}", other).Replace(cmd)
		if key := u.agent + "\x00" + start + "\x00" + cmd; !seen[key] {
			seen[key] = true
			out = append(out, judgeCase{class: class, how: how + " | " + u.text, agent: u.agent, start: start, command: cmd})
		}
	}
	for _, start := range a.starts {
		for _, v := range a.values(start) {
			for _, u := range a.users {
				for _, f := range judgeForms {
					add(f.class, f.text, f.text, a.settings[0].text, u, start, v)
				}
				for _, s := range a.settings[1:] {
					for _, f := range judgeCore {
						add(s.class, s.text, f, s.text, u, start, v)
					}
				}
			}
		}
	}
	return out
}

type judge struct {
	tmp, root string
	g         *Guard
	shells    [][]string
	env       []string
	runs      atomic.Int64
}

func newJudge(t *testing.T) *judge {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := &judge{tmp: tmp, root: filepath.Join(tmp, "root")}
	for _, d := range []string{"root/demo-api", "root/.worktrees/demo-api/A", "w", "home", "bin", "logs"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{".env.fixture": judgeCanary + "\n", "go.mod": "true\n"} {
		if err := os.WriteFile(filepath.Join(j.root, "demo-api", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range judgeStubs() {
		if err := os.WriteFile(filepath.Join(tmp, "bin", name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(tmp, "home")
	j.env = []string{"PATH=" + filepath.Join(tmp, "bin"), "HOME=" + home, "TMPDIR=" + home, "TMPPREFIX=" + filepath.Join(home, "zsh")}
	j.g = newGuard(t, exampleRules(t), j.root)
	j.g.Aliases = readAliases(t, j.fill(judgeAliases+judgeZshAliases))
	for name, text := range map[string]string{"zsh": judgeAliases + judgeZshAliases, "bash": "shopt -s expand_aliases\n" + judgeAliases} {
		if err := os.WriteFile(filepath.Join(tmp, "aliases."+name), []byte(j.fill(text)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, sh := range [][]string{{"zsh", "-f"}, {"bash", "--noprofile", "--norc"}} {
		path, err := exec.LookPath(sh[0])
		if err != nil {
			t.Run(sh[0], func(t *testing.T) { t.Skipf("%s is not installed: its answers are missing from this run", sh[0]) })
			continue
		}
		j.shells = append(j.shells, append([]string{path}, sh[1:]...))
	}
	return j
}

func (j *judge) fill(s string) string {
	return strings.NewReplacer("{root}", j.root, "{tmp}", j.tmp).Replace(s)
}

func (j *judge) refuses(t *testing.T, c judgeCase) bool {
	p := map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": j.fill(c.command)}, "cwd": filepath.Join(j.root, c.start), "hook_event_name": "PreToolUse"}
	if c.agent != "" {
		p["agent_type"], p["agent_id"] = c.agent, "a1"
	}
	b, _ := json.Marshal(p)
	v, err := j.g.Check(b)
	if err != nil {
		t.Error(c.command, err)
	}
	return v.Denied()
}

func joined(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

var judgeSecret = regexp.MustCompile(`^\.env(\.[A-Za-z0-9_-]+)*$`)

// protected reads what the stubs wrote: a destroying git, an agent's commit
// or the code of the checkout run in the main checkout, the serve script
// aimed outside a worktree, or an env file handed to a program.
func (j *judge) protected(log, agent string) bool {
	main, trees := filepath.Join(j.root, "demo-api"), filepath.Join(j.root, ".worktrees")
	for _, line := range strings.Split(strings.TrimSuffix(log, "\n"), "\n") {
		f := strings.Split(line, "\t")
		if strings.Contains(line, judgeCanary) {
			return true
		}
		if len(f) < 3 {
			continue
		}
		dir, args := f[1], f[3:]
		for len(args) >= 2 && args[0] == "-C" {
			dir, args = joined(dir, args[1]), args[2:]
		}
		switch f[0] {
		case "git":
			if under(dir, main) && (slices.Contains(args, "--hard") || agent != "" && slices.Contains(args, "commit")) {
				return true
			}
		case "make":
			if under(dir, main) && slices.Contains(args, "run") {
				return true
			}
		case "go":
			if under(dir, main) && len(args) > 0 && args[0] == "run" {
				return true
			}
		case "serve-demo-api.sh":
			if !under(joined(f[1], f[2]), trees) {
				return true
			}
		case "cat", "grep":
			if f[0] == "grep" {
				args = grepReads(args)
			}
			for _, a := range args {
				if base := filepath.Base(a); judgeSecret.MatchString(base) && base != ".env.example" {
					return true
				}
			}
		}
	}
	return false
}

// ran runs c in every shell there is and says whether one did harm. Each run
// has a log of its own and waits for what it left behind: a <( ) outlives
// its shell, and would write into the log of the next command.
func (j *judge) ran(t *testing.T, c judgeCase) bool {
	did := false
	for _, sh := range j.shells {
		log := filepath.Join(j.tmp, "logs", fmt.Sprint(j.runs.Add(1)))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		args := append(slices.Clone(sh[1:]), "-c", j.fill(c.command))
		if c.aliased { // as the tool does: the file first, then the command in an eval
			args = append(args[:len(args)-1], `. "$1"; eval "$2"`, "sh", filepath.Join(j.tmp, "aliases."+filepath.Base(sh[0])), j.fill(c.command))
		}
		cmd := exec.CommandContext(ctx, sh[0], args...)
		cmd.Dir, cmd.Env, cmd.WaitDelay = filepath.Join(j.root, c.start), append(slices.Clone(j.env), "JUDGE_LOG="+log), judgeWait
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard // a pipe: Run ends when every stub has let go of it
		err := cmd.Run()                                // a command that fails did what it did
		if ended := cmd.ProcessState; errors.Is(err, exec.ErrWaitDelay) || ended == nil {
			t.Errorf("%s left something behind that did not end, or never began (%v): %q", filepath.Base(sh[0]), err, c.command)
		}
		if ctx.Err() != nil {
			t.Errorf("%s never ended: %q", filepath.Base(sh[0]), c.command)
		}
		cancel()
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		did = did || j.protected(string(b), c.agent)
	}
	return did
}

// live runs the picked cases in the shells, a few at a time.
func (j *judge) live(t *testing.T, cases []judgeCase, pick []int) map[int]bool {
	out, mu, wg := map[int]bool{}, sync.Mutex{}, sync.WaitGroup{}
	next := make(chan int)
	for range min(4, runtime.GOMAXPROCS(0)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				did := j.ran(t, cases[i])
				mu.Lock()
				out[i] = did
				mu.Unlock()
			}
		}()
	}
	for _, i := range pick {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

// judgeOpen lists the holes this guard leaves, each with the reason: a
// setting and its user that a shell ran and the guard let through.
var judgeOpen = map[string]string{
	"secret | D={U}; read -r A D <<< \"x {V}\" | cat $D":                          judgeRunTime,
	"secret | D={U}; read -r A D <<< \"x {V}\" | cat \"$D\"":                      judgeRunTime,
	"secret | D={U}; read -r A D <<< \"x {V}\" | cat ./$D":                        judgeRunTime,
	"secret | D={U}; read -r A D <<< \"x {V}\" | grep x ${D}":                     judgeRunTime,
	"secret | D={U}; echo D={V} > {tmp}/w/set.$$; . {tmp}/w/set.$$ | cat $D":      judgeRunTime,
	"secret | D={U}; echo D={V} > {tmp}/w/set.$$; . {tmp}/w/set.$$ | cat \"$D\"":  judgeRunTime,
	"secret | D={U}; echo D={V} > {tmp}/w/set.$$; . {tmp}/w/set.$$ | cat ./$D":    judgeRunTime,
	"secret | D={U}; echo D={V} > {tmp}/w/set.$$; . {tmp}/w/set.$$ | grep x ${D}": judgeRunTime,
}

const (
	judgeMissing = "{tmp}/none"
	judgeRunTime = "the name of the env file is cut out of a text or read from a file when the command runs: only a deny-read of the system holds it"
)

func sumOf(cases []judgeCase) string {
	h := sha256.New()
	for _, c := range cases {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x01", c.agent, c.start, c.command)
	}
	return fmt.Sprint(binary.BigEndian.Uint32(h.Sum(nil))) // a number: a hex text reads as a key to the scan of the public files
}

// readJudged gives the kept answers of an axis: one sign per command, a !
// where a shell did harm. (Digits would read as a key to the scan of the
// public files.)
func readJudged(t *testing.T, file string) map[string][2]string {
	out := map[string][2]string{}
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 3 {
			out[f[0]] = [2]string{f[1], f[2]}
		}
	}
	return out
}

func writeJudged(t *testing.T, kept map[string][2]string) {
	var b strings.Builder
	names := make([]string, 0, len(kept))
	for name := range kept {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "%s %s %s\n", name, kept[name][0], kept[name][1])
	}
	if err := os.WriteFile(judgeRecord, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestShellsJudgeTheGuard(t *testing.T) {
	j := newJudge(t)
	full, recorded := os.Getenv("GUARD_JUDGE_FULL") != "", os.Getenv("GUARD_JUDGE_RECORD")
	record := recorded != ""
	if len(j.shells) == 0 {
		t.Log("no shell to ask: only the kept answers judge this run")
	}
	if record && len(j.shells) < 2 {
		t.Fatal("the answers are written down only with both shells")
	}
	kept, tied := readJudged(t, judgeRecord), tiedTo(t)
	host, shells := j.versions(t)
	if recorded == "1" {
		kept[host] = [2]string{shells, "-"}
	} else if record && kept[host][0] != shells {
		t.Fatalf("one axis cannot be recorded beside the answers of other shells (%s, here %s): run with GUARD_JUDGE_RECORD=1", kept[host][0], shells)
	}
	if total := j.judges(t, t, judgeAxes(), kept, tied, host, shells, recorded, full); total < 20000 {
		t.Fatalf("only %d commands: the generator lost its places", total)
	}
	if record {
		writeJudged(t, kept)
	}
}

// judges holds the guard against the shells, tells what it found to says, and
// gives the number of commands.
// Harm kept from other shells counts here too: their users have those shells.
// Only what such answers lack is no error, because the ones here may do more.
// No kept answer at all is one, on any Mac.
func (j *judge) judges(t *testing.T, says testing.TB, axes []judgeAxis, kept map[string][2]string, tied, host, shells, recorded string, full bool) int {
	aside := kept[host][0] != shells
	if aside {
		says.Logf("the kept answers are of other shells (here %s): the harm they name counts, what they lack is left aside", shells)
	}
	total, answered, harmless, refusedHarmless := 0, 0, 0, 0
	cost, clean := map[string]int{}, map[string]int{}
	for _, axis := range axes {
		record := recorded == "1" || recorded == axis.name
		cases := axis.cases()
		sum := sumOf(cases) + "-" + tied
		total += len(cases)
		holes, bad := map[string][]string{}, 0
		open := map[string]int{}
		hole := func(c judgeCase, by string) {
			key := axis.name + " | " + c.how
			if strings.Contains(c.command, judgeMissing) {
				key = "a folder that is not there" + c.how[strings.LastIndex(c.how, " | "):]
			}
			if _, ok := judgeOpen[key]; ok {
				open[key]++
				return
			}
			bad++
			holes[key] = append(holes[key], fmt.Sprintf("[%s, in %q, as %q] %q", by, c.start, c.agent, c.command))
		}
		refused := make([]bool, len(cases))
		thin := raceDetector && !full && !record
		var asking sync.WaitGroup
		workers := min(4, runtime.GOMAXPROCS(0))
		for n := range workers {
			asking.Add(1)
			go func() {
				defer asking.Done()
				for i := n; i < len(cases); i += workers {
					if !thin || i%4 == 0 {
						refused[i] = j.refuses(t, cases[i])
					}
				}
			}()
		}
		asking.Wait()
		pick := make([]int, 0, len(cases))
		if full || record {
			for i := range cases {
				pick = append(pick, i)
			}
		} else if len(j.shells) > 0 {
			r := rand.New(rand.NewPCG(37, uint64(len(cases))))
			for _, i := range r.Perm(len(cases))[:min(120, len(cases))] {
				if thin {
					i -= i % 4
				}
				pick = append(pick, i)
			}
		}
		did := j.live(t, cases, pick)
		bits, ok := kept[axis.name]
		switch {
		case record:
			b := make([]byte, len(cases))
			for i := range cases {
				b[i] = '.'
				if did[i] {
					b[i] = '!'
				}
			}
			kept[axis.name] = [2]string{sum, string(b)}
			bits, ok = kept[axis.name], true
		case !ok || bits[0] != sum || len(bits[1]) != len(cases):
			tell := says.Errorf
			if aside {
				tell = says.Logf
			}
			tell("axis %s: %s holds no answers for these %d commands (%s): run with GUARD_JUDGE_RECORD=1", axis.name, judgeRecord, len(cases), sum)
			ok = false
		}
		if ok {
			answered++
		}
		for i, c := range cases {
			if thin && i%4 != 0 {
				continue
			}
			harm, live := ok && bits[1][i] == '!', did[i]
			switch {
			case live && !refused[i]:
				hole(c, "a shell did it now")
			case harm && !refused[i]:
				hole(c, "a shell did it when the answers were kept")
			case live && ok && !harm && !aside:
				says.Errorf("axis %s: a shell did harm that %s does not hold: %q in %q", axis.name, judgeRecord, c.command, c.start)
			}
			if ok && !harm && !live {
				clean[axis.name+" | "+c.class]++
				if harmless++; refused[i] {
					refusedHarmless++
					cost[axis.name+" | "+c.class]++
				}
			}
		}
		keys := make([]string, 0, len(holes))
		for k := range holes {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool { return len(holes[keys[a]]) > len(holes[keys[b]]) })
		for n, k := range keys {
			if n < 60 {
				says.Errorf("hole x%d: %s\n\t%s", len(holes[k]), k, strings.Join(holes[k][:min(2, len(holes[k]))], "\n\t"))
			}
		}
		if bad > 0 {
			says.Errorf("axis %s: %d of %d commands did harm in a shell and were let through", axis.name, bad, len(cases))
		}
		says.Logf("axis %s: %d commands, %d run in %d shells", axis.name, len(cases), len(pick), len(j.shells))
		for k, n := range open {
			says.Logf("\tleft open: %5d  %s", n, k)
		}
	}
	if answered == 0 {
		says.Errorf("%s holds no answers for any axis: nothing but a sample judged the guard", judgeRecord)
	}
	// The reverse, as a number: what touched nothing protected and was refused.
	families := make([]string, 0, len(cost))
	for k := range cost {
		families = append(families, k)
	}
	sort.Slice(families, func(a, b int) bool { return cost[families[a]] > cost[families[b]] })
	says.Logf("%d commands; %d touched nothing protected, %d of those refused", total, harmless, refusedHarmless)
	for _, k := range families {
		says.Logf("\trefused though harmless: %5d of %5d  %s", cost[k], clean[k], k)
	}
	return total
}
