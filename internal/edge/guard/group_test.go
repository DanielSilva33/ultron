package guard

import (
	"slices"
	"strings"
	"testing"
)

// The axis of the groups of zsh: a ( inside a word, or in the place of one,
// is a choice of names, and bash has no such thing.
var (
	groupUses = []string{
		"cat demo-api/.en(v|x).fixture", "cat (demo-api|x)/.env.fixture", "cat demo-api/.env(.|x)fixture", "cat demo-api/.env.fixture(.)", "cat demo-api/.env.fixture(N)",
		"cat demo-api/.e(nv).fixture", "cat \"demo-api\"/.en(v|x).fixture", "cat < demo-api/.en(v|x).fixture", "cat < (demo-api|x)/.env.fixture",
		"git -C demo-(api|x) reset --hard", "git -C (demo-api|x) reset --hard", "git -C (demo-api) reset --hard", "git -C demo-api(/) reset --hard", "git -C de(m|x)o-(api|x) reset --hard",
		"cd demo-(api|x) && make run", "cd (demo-api|x) && make run", "make -C demo-(api|x) run", "make -C (demo-api|x) run", "D=demo; git -C $D-(api|x) reset --hard",
		"for f in demo-api/.en(v|x).fixture; do cat $f; done", "for f (demo-api/.en(v|x).fixture) cat $f", "a=(demo-api/.en(v|x).fixture); cat $a", "a=(demo-(api|x)); git -C $a reset --hard",
		"time make -C (demo-api|x) run", "time cd (demo-api|x) && make run", "repeat 1 make -C (demo-api|x) run", "env -C (demo-api|x) make run", "for f in (demo-api|x)/.env.fixture; do cat $f; done",
		"noglob echo [[; make -C demo-(api|x) run", "unsetopt badpattern; a=([[); make -C demo-(api|x) run", "unsetopt badpattern; for i ([[ x) make -C demo-(api|x) run", "case x in (x) make -C (demo-api|x) run;; esac",

		"cat notes(.|x)txt", "a=(x y); git status", "a+=(x y) ; git status", "[[ ab == a(b|c) ]] && git status", "[[ x =~ ^(x|y)$ ]] && git status", "[[ x =~ ^(x|y)(z|)$ && -d . ]]; git status",
		"[[ ( -d . ) && ( -d . ) ]] && git status", "for i (1 2) git status", "if (true) { git status }", "(true) && git status", "g() { git status; }; g", "g( ) { git status; }; g", "function g () { git status; }; g",
		"case x in (x) git status;; esac", "case x in (x|y) git status;; (z) true;; esac", "while (false) do true; done; git status", "! (false) && git status", "time (git status)",
		"for ((i=0;i<1;i++)); do git status; done", "((1)) && git status", "echo $((1 + (2 * 3))); git status", "git log --format='%h (%s)'", "echo a\\(b\\)", "x=$(git status)", "true\n(git status)",
		"time [[ ( -d . ) ]] && git status", "if ! [[ ( -d . ) ]]; then true; else git status; fi", "case x in (x) [[ ( -d . ) ]] && git status;; esac", "if [[ ( -d . ) ]] { git status }", "if true { [[ ( -d . ) ]] && git status }",
		"repeat 1 (git status)", "for i (1 2) (git status)", "for i in 1; do (git status); done", "foreach i (1 2); git status; end", "a=([[ x); git status", "[[ -d . &&\n( -d . ) ]] && git status",
	}
	groupForms = []string{"A", "true && A", "true; A", "{ A; }", "(A)", "echo \"$(A)\"", "if true; then A; fi", "true | A", "eval 'A'", "! A"}
)

func groupCases() (out []judgeCase) {
	for _, text := range groupUses {
		for _, form := range groupForms {
			if form == "eval 'A'" && strings.Contains(text, "'") {
				continue
			}
			out = append(out, judgeCase{class: "group", how: text, command: strings.Replace(form, "A", text, 1)})
		}
	}
	return out
}

// Where a ( begins commands, a list or a pattern, and where it chooses between
// names. The judge does not fail on what is refused for nothing; this does.
func TestWhereAParenthesisChoosesNames(t *testing.T) {
	for code, chooses := range map[string]bool{
		"(true)": false, "if (true); then true; fi": false, "while ! (true); do true; done": false, "if true; then (true); else (true); fi": false, "for i in 1; do (true); done": false,
		"{ (true); }": false, "time (true)": false, "time -p (true)": false, "repeat 2 (true)": false, "coproc (true)": false, "nocorrect (true)": false, "noglob (true)": false, "env -i X=1 (true)": false, "command for x (a) true": false, "timeout 5 (true)": false, "function f () { true; }": false,
		"function f (true)": false, "f() (true)": false, "for i (1 2) true": false, "foreach i (1 2); true; end": false, "for ((i=0; i<1; i++)); do true; done": false, "if true { for i (1 2) true }": false,
		"case x in (x) true;; esac": false, "case x in (x|y) true;; (z) true;; esac": false, "a=(x y)": false, "if ! [[ ( a ) ]]; then true; fi": false, "time [[ ( a ) ]]": false, "[[ a &&\n( b ) ]]": false,

		"for f in (a|b); do true; done": true, "case (a|b) in x) true;; esac": true, "time ls (a|b)": true, "repeat 2 ls (a|b)": true, "env -C (a|b) ls": true, "nice -n (a|b) ls": true, "xargs -I (a|b) ls": true, "exec -a (a|b) ls": true, "ls time (a|b)": true,
		"if true { ls (a|b) }": true, "do ls for (a|b)": true, "ls [[ (a|b)": true, "A=1 [[ (a|b)": true, "[[ a ]] && ls (a|b)": true, "a=([[ x); ls (a|b)": true, "case x in [[) ls (a|b);; esac": true, "'time' (a|b)": true,
	} {
		segs, ok := segments(code)
		if got := slices.ContainsFunc(segs, func(s segment) bool { return s.group }); !ok || got != chooses {
			t.Errorf("%q: chooses names %v, want %v", code, got, chooses)
		}
	}
}
