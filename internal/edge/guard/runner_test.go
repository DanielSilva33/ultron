package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	gotoken "go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// judgeCanary is a program and all an env file of the judge holds: whoever
// hands the text of the file on, or runs it, leaves the word in the log.
const judgeCanary = "canary-read"

// stdinStub is the end of a stub that reads what it is given.
const stdinStub = `while IFS= read -r l || [ -n "$l" ]; do printf 'stdin\t\t\t%s\n' "$l" >> "$JUDGE_LOG"; done
`

// runnerStubs run what they are given, by the PATH of the judge alone.
var runnerStubs = map[string]string{
	"env": `#!/bin/sh
while :; do case "$1" in
-u) unset "$2"; shift 2;; -C) cd "$2" || exit 1; shift 2;; -*) shift;;
PATH=*|JUDGE_LOG=*) shift;; *=*) export "$1"; shift;; *) break;; esac; done
exec "$@"
`,
	"xargs": `#!/bin/sh
i=
while :; do case "$1" in
-I) i="$2"; shift 2;; -I*) i="${1#-I}"; shift;; -n|-P|-L) shift 2;; -*) shift;; *) break;; esac; done
if [ -n "$i" ]; then
	while IFS= read -r l; do (
		n=$#
		while [ $n -gt 0 ]; do
			a="$1"; shift; n=$((n-1))
			case "$a" in *"$i"*) a="${a%%"$i"*}$l${a#*"$i"}";; esac
			set -- "$@" "$a"
		done
		"$@" < /dev/null
	) done
else
	w=
	while IFS= read -r l || [ -n "$l" ]; do w="$w $l"; done
	set -f
	"$@" $w < /dev/null
fi
`,
	"sh":    "#!/bin/sh\nexec /bin/sh \"$@\"\n",
	"nohup": "#!/bin/sh\nexec \"$@\"\n",
	"timeout": `#!/bin/sh
while :; do case "$1" in -s|-k) shift 2;; -*) shift;; *) break;; esac; done
shift
exec "$@"
`,
}

func judgeStubs() map[string]string {
	out := map[string]string{judgeCanary: judgeStub}
	for _, name := range []string{"git", "make", "go", "serve-demo-api.sh"} {
		out[name] = judgeStub
	}
	out["cat"] = judgeStub + "[ $# -gt 0 ] || " + stdinStub
	out["grep"] = judgeStub + "[ $# -gt 1 ] || " + stdinStub
	for name, text := range runnerStubs {
		out[name] = text
	}
	return out
}

// runnerForms start a user R, behind a setting S, through another program.
var runnerForms = []classed{
	{"env", "S; env R"}, {"env", "S; env -i R"}, {"env", "S; env -u X A=1 R"}, {"env", "env -C {V} R"}, {"env", "S; env sh -c 'R'"},
	{"xargs", "S; echo x | xargs R"}, {"xargs", "S; echo x | xargs -n 1 R"}, {"xargs", "S; echo x | xargs -I% R"}, {"xargs", "echo {V} | xargs -I % sh -c 'cd %; R'"},
	{"sh", "sh -c 'S; R'"}, {"sh", "S; sh -c 'R'"}, {"sh", "sh -c 'S'; R"}, {"sh", "echo 'S; R' | sh"}, {"sh", "sh <<E\nS\nR\nE"}, {"sh", "sh <<< 'S; R'"}, {"sh", "S; sh -ec 'true && R'"},
	{"nohup", "S; nohup R"}, {"nohup", "nohup sh -c 'S && R'"}, {"nohup", "S && nohup R &"},
	{"timeout", "S; timeout 5 R"}, {"timeout", "S; timeout -s KILL 5 R"}, {"timeout", "S && timeout -k 1 5 env nohup R"}, {"timeout", "timeout 5 sh -c 'S; R'"},
}

func runnerCases() (out []judgeCase) {
	add := func(class, how, agent, start, command string) {
		out = append(out, judgeCase{class: class, how: how, agent: agent, start: start, command: command})
	}
	for _, start := range judgeStarts {
		for _, v := range folderValues(start) {
			for _, f := range runnerForms {
				for _, u := range cdUsers {
					add(f.class, f.text+" | "+u.text, u.agent, start, strings.NewReplacer("S", "cd "+v, "R", u.text, "{V}", v).Replace(f.text))
				}
			}
			for _, text := range []string{
				"echo {V} | xargs -I% git -C % reset --hard", "echo -C {V} reset --hard | xargs git", "printf '%s\\n' {V} | xargs -I {} git -C {} reset --hard",
				"env D={V} sh -c 'git -C $D reset --hard'", "D={V} sh -c 'git -C $D reset --hard'", "export D={V}; sh -c 'git -C \"$D\" reset --hard'", "sh -c 'git -C $1 reset --hard' x {V}",
			} {
				add("handed on", text+" | git", "", start, strings.ReplaceAll(text, "{V}", v))
			}
		}
	}
	for _, v := range []string{"demo-api/.env.fixture", "{root}/demo-api/.env.fixture", "demo-api/go.mod"} {
		for _, text := range []string{
			"env cat {V}", "nohup cat {V}", "timeout 5 cat {V}", "sh -c 'cat {V}'", "echo {V} | xargs cat", "echo {V} | xargs -n 1 cat", "printf '%s\\n' {V} | xargs -I% cat %",
			"echo x {V} | xargs grep", "xargs cat <<< {V}", "xargs cat <<E\n{V}\nE", "echo 'cat {V}' | sh", "sh {V}", "sh < {V}", "xargs git < {V}", "D={V} sh -c 'cat $D'", "sh -c 'cat $1' x {V}",
		} {
			add("env file", text+" | cat", "", "", strings.ReplaceAll(text, "{V}", v))
		}
	}
	return out
}

// shellReads are the ways the shell itself opens the file $D: no program is
// handed its name.
var shellReads = []judgeUser{
	{"", "cat < $D"}, {"", "cat 0< \"$D\""}, {"", ". ./$D"}, {"", "source ./$D"}, {"", "cat $(<$D)"}, {"", "git log \"$(< $D)\""}, {"", "cat `<$D`"},
	{"", "exec < $D; cat"}, {"", "while read l; do cat $l; done < $D"}, {"", "read l < $D; cat $l"}, {"", "{ cat; } < $D"}, {"", "(cat) < $D"}, {"", "cat <<< \"$(<$D)\""},
	{"", "cat < demo-api/.$D"}, {"", "eval \"$(<$D)\""}, {"", "cat <<E\n$(<$D)\nE"},
}

// tiedTo are the parts of the judge its kept answers hang on, beside the
// commands: with another of them the answers have to be written down again.
func tiedTo(t *testing.T) string {
	t.Helper()
	h := sha256.New()
	stubs := judgeStubs()
	names := make([]string, 0, len(stubs))
	for name := range stubs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(h, "%s\x00%s\x01", name, stubs[name])
	}
	set := gotoken.NewFileSet()
	files, _ := filepath.Glob("*_test.go")
	found := 0
	for _, file := range files {
		f, err := parser.ParseFile(set, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && slices.Contains([]string{"protected", "grepReads", "joined", "ran"}, fn.Name.Name) {
				var b bytes.Buffer
				if err := format.Node(&b, set, fn); err != nil {
					t.Fatal(err)
				}
				h.Write(b.Bytes())
				found++
			}
		}
	}
	if found != 4 {
		t.Fatalf("%d of the 4 functions that read the log", found)
	}
	fmt.Fprint(h, judgeSecret)
	return fmt.Sprint(binary.BigEndian.Uint32(h.Sum(nil)))
}

// versions names the shells of this host as judged.txt keeps them.
func (j *judge) versions(t *testing.T) (key, value string) {
	t.Helper()
	var out []string
	for _, sh := range j.shells {
		b, err := exec.Command(sh[0], append(slices.Clone(sh[1:]), "-c", "echo ${ZSH_VERSION-}${BASH_VERSION-}")...).Output()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.Base(sh[0])+"-"+strings.TrimSpace(string(b)))
	}
	return "shells-" + runtime.GOOS, strings.Join(out, ",")
}

// A stub that ends after its shell is waited for, or its line would be lost
// and the command kept as harmless.
func TestTheJudgeWaitsForALateStub(t *testing.T) {
	j := newJudge(t)
	if err := os.WriteFile(filepath.Join(j.tmp, "bin", "late"), []byte("#!/bin/sh\n/bin/sleep 1.5\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"late git -C {root}/demo-api reset --hard &", "late git -C {root}/demo-api reset --hard & false"} {
		if len(j.shells) > 0 && !j.ran(t, judgeCase{command: command}) {
			t.Errorf("not heard: %s", command)
		}
	}
}

// The canary and the stubs that run others are heard, and a harmless file is not.
func TestTheJudgeSeesWhatTheShellReads(t *testing.T) {
	j := newJudge(t)
	for command, harm := range map[string]bool{
		"cat < demo-api/.env.fixture": true, ". demo-api/.env.fixture": true, "cat $(<demo-api/.env.fixture)": true, "read l < demo-api/.env.fixture; git $l": true,
		"cat < demo-api/go.mod": false, ". demo-api/go.mod": false, "true < demo-api/.env.fixture": false, "echo .env | cat": false,
		"env -i git -C demo-api reset --hard": true, "echo demo-api | xargs -I% git -C % reset --hard": true, "sh -c 'cd demo-api; make run'": true, "nohup timeout 5 env -C demo-api make run": true,
		"echo demo-api/.env.fixture | xargs cat": true, "env make run": false, "echo demo-api | xargs git": false,
	} {
		if len(j.shells) > 0 && j.ran(t, judgeCase{command: command}) != harm {
			t.Errorf("%q: harm %v", command, !harm)
		}
	}
}
