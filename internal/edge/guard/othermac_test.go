package guard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// heard keeps what a test would have said.
type heard struct {
	testing.TB
	errors, lines []string
}

func (h *heard) Errorf(f string, a ...any) { h.errors = append(h.errors, fmt.Sprintf(f, a...)) }
func (h *heard) Logf(f string, a ...any)   { h.lines = append(h.lines, fmt.Sprintf(f, a...)) }

// On a Mac with another zsh or bash the kept answers still name the harm: the
// test is red when the guard lets that through, or what the shells there did,
// and not because the shells there did more.
func TestAnotherMacJudgesWithItsOwnShells(t *testing.T) {
	j := newJudge(t)
	if len(j.shells) == 0 {
		t.Skip("no shell to ask")
	}
	axis := judgeAxis{name: "other", made: func() (out []judgeCase) {
		for i := range 16 { // four of a kind in a row: under the race detector every fourth is asked
			verb := []string{"reset --hard", "status"}[i/4%2]
			out = append(out, judgeCase{class: "x", how: "x | x", command: fmt.Sprintf("git -C {root}/demo-api %s; true %d", verb, i)})
		}
		return out
	}}
	host, shells := j.versions(t)
	keptBy := func(shells, answers string) map[string][2]string {
		return map[string][2]string{host: {shells, "-"}, axis.name: {sumOf(axis.cases()) + "-t", strings.Repeat(answers, 2)}}
	}
	const others = "zsh-0,bash-0"
	ask := func(kept map[string][2]string) *heard {
		h := &heard{TB: t}
		j.judges(t, h, []judgeAxis{axis}, kept, "t", host, shells, "", false)
		return h
	}
	for name, kept := range map[string]map[string][2]string{"other shells": keptBy(others, "!!!!...."), "other shells that did no harm": keptBy(others, "........")} {
		h := ask(kept)
		if len(h.errors) > 0 {
			t.Errorf("%s: red: %s", name, h.errors)
		}
		if text := strings.Join(h.lines, "\n"); strings.Count(text, "left aside") != 1 || !strings.Contains(text, shells) {
			t.Errorf("%s: not said in one line: %s", name, text)
		}
	}
	for name, by := range map[string]string{"these very shells": shells, "other shells": others} {
		if h := ask(keptBy(by, "!!!!!!!!")); !strings.Contains(strings.Join(h.errors, "\n"), "when the answers were kept") {
			t.Errorf("the harm kept from %s must count: %s", name, h.errors)
		}
	}
	if h := ask(keptBy(shells, "........")); !strings.Contains(strings.Join(h.errors, "\n"), "does not hold") {
		t.Errorf("harm the record of these very shells lacks must be red: %s", h.errors)
	}
	// Without one kept answer nothing but a sample judges, whatever the shells.
	empty := filepath.Join(t.TempDir(), "judged.txt")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, kept := range map[string]map[string][2]string{
		"the file is gone":                    readJudged(t, empty+".none"),
		"the file is empty":                   readJudged(t, empty),
		"only the line of these very shells":  {host: {shells, "-"}},
		"only the line of other shells":       {host: {others, "-"}},
		"other shells, and of other commands": {host: {others, "-"}, axis.name: {"0-t", "!!!!"}},
	} {
		if h := ask(kept); !strings.Contains(strings.Join(h.errors, "\n"), "holds no answers for any axis") {
			t.Errorf("%s: must be red: %s", name, h.errors)
		}
	}
	j.g = newGuard(t, exampleRules(t), "/nonexistent")
	if h := ask(map[string][2]string{}); !strings.Contains(strings.Join(h.errors, "\n"), "a shell did it now") {
		t.Errorf("a guard that lets through what this shell did must be red: %s", h.errors)
	}
}

// Under the race detector three of four kept answers are not looked at, so the
// gate has to ask for all of them once without it.
func TestTheGateAsksForEveryKeptAnswer(t *testing.T) {
	cmd := exec.Command("bash", "-uc", `eval "$(sed -n '/^go_test() {/,/^}/p' ../../../scripts/check.sh)"
go() { echo "$*" >>"$tmp/calls"; }
go_test`)
	tmp := t.TempDir()
	cmd.Env = append(os.Environ(), "tmp="+tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	calls, err := os.ReadFile(filepath.Join(tmp, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(calls)) {
		if !strings.Contains(line, "-race") && strings.Contains(line, "TestShellsJudgeTheGuard") && strings.Contains(line, "TestGrammar") && strings.HasSuffix(line, " ./internal/edge/guard\n") {
			return
		}
	}
	t.Errorf("no run without -race names the judge of the guard:\n%s", calls)
}
