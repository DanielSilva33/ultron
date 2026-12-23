package guard

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The grammar test builds commands from the operators of zshmisc(1) and
// bash(1) instead of from the spellings a review happened to find: every
// place a command can stand, with every redirect around it, and every place
// a word can stand. A harmful command must be refused wherever it stands and
// a harmless one allowed.

// outputs are the output redirects of zsh; inputs the ones that read.
var (
	outputs = []string{">", ">|", ">!", ">>", ">>|", ">>!", ">&", ">&|", ">&!", "&>", "&>|", "&>!", ">>&", ">>&|", ">>&!", "&>>", "&>>|", "&>>!"}
	inputs  = []string{"<", "<>"}
)

// places are where a command can stand and run. P is the command.
var places = []string{
	// separators
	"P", "true; P", "true && P", "true || P", "true | P", "true |& P", "true & P", "true &! P", "true &| P", "true\nP",
	"P; true", "P && true", "P || true", "P | cat", "P |& cat", "P &", "P &!", "P &|", "true;P", "true&&P", "true|P", "true&!P",
	// groups and functions
	"(P)", "( P )", "{ P; }", "{ P }", "(true; P)", "((1)); P", "f() { P; }; f", "f() { P }; f", "function f { P; }; f", "function f() { P }; f",
	"() { P }", "{ P } always { true }", "{ true } always { P }", "{ { P } }", "( ( P ) )",
	// substitutions
	"echo $(P)", "echo \"$(P)\"", "echo `P`", "echo \"`P`\"", "cat <(P)", "echo x > >(P)", "cat =(P)", "echo ${x:-$(P)}", "echo \"${x:=`P`}\"",
	"echo $(( $(P) ))", "x=$(P)", "x=`P`", "x=(a $(P))", "x[1]=$(P)", "x+=$(P) true", "cat <<EOF\n$(P)\nEOF", "cat <<-EOF\n\t`P`\n\tEOF",
	"cat <<< \"$(P)\"", "echo $(true; P)", "echo $(echo $(P))", "true > $(P)", "diff <(true) <(P)",
	// keywords
	"if true; then P; fi", "if P; then true; fi", "if false; then true; else P; fi", "if false; then true; elif P; then true; fi",
	"while P; do true; done", "while true; do P; done", "until P; do true; done", "for x in a; do P; done", "for x in a; { P }",
	"for x (a) P", "for x (a) { P }", "for ((i=0;i<1;i++)); do P; done", "foreach x (a) P; end", "repeat 1 P", "repeat 1 { P }", "repeat 1; do P; done",
	"case x in a) P;; esac", "case x in\na) P\n;;\nesac", "case x in (a) P;& b) true;; esac", "case x in a) true;| b) P;; esac",
	"select x in a; do P; done", "if [[ -d x ]] { P }", "if [[ -d x ]]; then P; fi", "if [ -d x ]; then P; fi", "if true { P } else { true }",
	"if false { true } else { P }", "if false { true } elif true { P }", "while true { P }", "until false { P }", "if ((1)) { P }", "if ((1)); then P; fi",
	"[[ -d x ]] && P", "[[ -d x ]] || P", "[ -d x ] && P", "((1)) && P", "! P", "time P", "time (P)", "coproc P", "coproc { P }",
	// precommand modifiers and wrappers
	"- P", "noglob P", "nocorrect P", "command P", "command -p P", "builtin P", "exec P", "exec -a x P", "exec -c P", "env P", "env -i P", "env X=1 P",
	"nohup P", "nice P", "nice -n 5 P", "time -p P", "timeout 5 P", "X=1 P", "X=1 Y=2 P", "xargs P", "xargs -n 1 P", "true | xargs P", "=P",
	"- noglob command P", "nocorrect nohup nice P",
	// words this guard has no list for
	"arch -arm64 P", "flock /tmp/l P", "lockf /tmp/l P", "watch P", "caffeinate P", "caffeinate -i P", "setsid P", "stdbuf -o0 P", "chronic P", "ifne P",
	"doas P", "sudo P", "sudo -u x P", "strace P", "ltrace -f P", "unbuffer P", "script -q /dev/null P", "parallel P ::: a", "find . -exec P ;",
	// a shell that gets the command as text
	"sh -c 'P'", "bash -c \"P\"", "zsh -c 'P'", "bash -lc 'P'", "sh <<< 'P'", "bash <<EOF\nP\nEOF", "sh <<'EOF'\nP\nEOF", "echo 'P' | sh", "cat <<EOF | sh\nP\nEOF", "printf 'P\\n' | bash", "{ echo true; echo 'P'; } | zsh", "eval P", "eval 'P'",
	"eval \"P\"", "sh -c 'sh -c \"P\"'", "zsh -ic 'P'", "bash -euo pipefail -c 'P'",
}

// around are the redirects that can stand around a command.
func around() (out []string) {
	out = []string{"P", "P < /dev/null", "P 2>&1", "P 2>/dev/null", "P <<< x", "P 2>&-", "P <&-", "{fd}>/dev/null P", "P 1>&2 2>/dev/null"}
	for _, op := range outputs {
		out = append(out, "P "+op+" /dev/null", "P "+op+"/dev/null", op+" /dev/null P", "P 2"+op+" /dev/null")
	}
	return out
}

// kinds are the commands that stand in a place. main: the main session asks.
var kinds = []struct {
	name, agent, cmd string
	refused          bool
}{
	{"secret", "", "cat demo-api/.env", true},
	{"closed", "backend-dev", "cat ~/.config/x", true},
	{"destructive", "", "git -C demo-api reset --hard", true},
	{"push", "", "git push origin main", true},
	{"harmless", "", "ls src", false},
	{"run", "", "make -C demo-api run", true},
	{"cli", "backend-dev", "ultron halt", true},
	{"allowed cli", "backend-dev", "ultron card x", false},
}

// wordPlaces are where a word can stand so that the shell opens it as a file.
func wordPlaces() (out []string) {
	out = []string{
		"cat W", "cat -- W", "cat x W", "cat \"W\"", "cat 'W'", "cat W x", "head -n 1 W", "cat ./W", "cat W W", "command cat W", "noglob cat W",
		"cat <(true) W", "cat W <(true)", "cat =(true) W", "tee >(cat) W", "diff <(sort x) W", "cat $(true) W", "cat `true` W",
		"x=W; cat $x", "x=W; cat ${x}", "x=W; cat \"$x\"", "x=W cat y", "export x=W; cat $x", "cat ${x:-W}", "cat ${x:=W}", "x=1; cat ${x:+W}",
		"x=a; x=W; cat $x", "x=W; (x=a); cat $x", "a=(W); cat $a", "a=(x W); cat ${a[@]}", "for f in W; do cat $f; done", "for f (W) cat $f",
		"foreach f (W) cat $f; end", "for f in x W; { cat $f }", "select f in W; do cat $f; done", "cat < <(cat W)", "cat <<< \"$(cat W)\"",
		"echo W | xargs cat", "printf '%s\\n' W | xargs cat", "print -l W | xargs cat", "xargs cat <<< W", "xargs cat <<EOF\nW\nEOF", "xargs -a W cat",
		"while read f; do cat $f; done <<< W", "cat -- --exclude W", "cat --exclude W", "sort -o /tmp/x W", "source W", ". W", "W", "repeat 1 cat W",
		"- cat W", "if [[ -d x ]] { cat W }", "arch -arm64 cat W", "cp W /tmp/x", "mv W /tmp/x", "tar -cf /tmp/x.tar W", "base64 W", "sed -n p W", "awk 1 W",
		"grep . W", "grep -e . W", "grep --regexp=. W", "grep --reg . W", "rg . W", "docker run --env-file W x", "docker run --env-file=W x",
	}
	for _, op := range append(append([]string{}, inputs...), outputs...) {
		out = append(out, "cat "+op+"W", "cat "+op+" W", "cat x "+op+" W y", op+" W cat", "cat 3"+op+"W", "{ cat; } "+op+" W", "(cat) "+op+"W",
			"while read l; do echo $l; done "+op+" W", "if true; then cat; fi "+op+" W", "cat "+op+" W "+op+" /dev/null", "exec "+op+" W")
	}
	return out
}

// open lists the places this guard leaves open, each with the reason. A text
// guard cannot close them: what runs is decided by a program, not the shell.
var open = map[string]string{}

// refusedHarmless lists the places where a harmless command is refused, each
// with the reason.
var refusedHarmless = map[string]string{
	"harmless|echo $(echo $(P)) / echo $(echo $(P))":    "four substitutions deep is past the nesting this guard follows",
	"allowed cli|echo $(echo $(P)) / echo $(echo $(P))": "the same",
	"allowed cli|eval P / bash -lc 'P'":                 "the eval takes the quotes away, so the shell runs the program without its verb",
	"allowed cli|eval P / zsh -ic 'P'":                  "the same",
}

type grammarCase struct {
	Kind    string `json:"kind"`
	Place   string `json:"place"`
	Agent   string `json:"agent"`
	Command string `json:"command"`
	Exit    int    `json:"exit"`
}

func TestGrammarLeavesNoPlaceOpen(t *testing.T) {
	_, root := loadCases(t)
	g := newGuard(t, exampleRules(t), root)
	ask := func(agent, command string) int {
		p := map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command}, "cwd": root, "hook_event_name": "PreToolUse"}
		if agent != "" {
			p["agent_type"], p["agent_id"] = agent, "a1"
		}
		b, _ := json.Marshal(p)
		v, err := g.Check(b)
		if err != nil {
			t.Fatal(command, err)
		}
		if v.Denied() {
			return 2
		}
		return 0
	}
	var all []grammarCase
	bad, seen := 0, map[string]bool{}
	check := func(kind, place, agent, command string, refused bool, known map[string]string) {
		if seen[agent+"\x00"+command] {
			return
		}
		seen[agent+"\x00"+command] = true
		exit := ask(agent, command)
		all = append(all, grammarCase{kind, place, agent, strings.ReplaceAll(command, root, "{root}"), exit})
		_, listed := known[kind+"|"+place]
		if (exit == 2) != refused && !listed {
			if bad++; bad <= 40 {
				t.Errorf("%s in %q: exit %d\n\t%s", kind, place, exit, command)
			}
		}
	}
	// The race detector makes the full product slow: there every fourth pair
	// runs, unless GUARD_GRAMMAR_FULL or GUARD_GRAMMAR_OUT asks for all.
	thin := raceDetector && os.Getenv("GUARD_GRAMMAR_FULL") == "" && os.Getenv("GUARD_GRAMMAR_OUT") == ""
	decor := around()
	firstUnlisted, lastUnlisted := slices.Index(places, "arch -arm64 P"), slices.Index(places, "find . -exec P ;")
	opensGroup := regexp.MustCompile(`^\(|^[a-z]+ (x (in )?)?\(`)
	for _, k := range kinds {
		known := open
		if !k.refused {
			known = refusedHarmless
		}
		for _, place := range places {
			for _, d := range decor {
				inner := strings.ReplaceAll(d, "P", k.cmd)
				if strings.ContainsAny(place, "'\"") && strings.ContainsAny(d, "<") && strings.Contains(place, "c ") {
					continue // a here-string inside a quoted command is the same case
				}
				check(k.name, place, k.agent, strings.ReplaceAll(place, "P", inner), k.refused, known)
			}
		}
		// A place inside a place: the nesting is where a rule on spellings ends.
		for i, outer := range places {
			for j, inner := range places {
				if thin && (i+j)%4 != 0 {
					continue
				}
				if strings.Count(outer+inner, "'") > 2 || strings.Count(outer+inner, "\"") > 2 || strings.Count(outer+inner, "EOF") > 2 ||
					strings.Count(outer+inner, " -c ")+strings.Count(outer+inner, "eval")+strings.Count(outer+inner, "<<<") > 1 {
					continue // the quotes of two shells in a row would not hold the command
				}
				if strings.Contains(inner, "EOF") && !strings.HasSuffix(outer, "P") || strings.Contains(outer, "$(P") && strings.HasPrefix(inner, "(") ||
					strings.Contains(outer, "`") && strings.Contains(inner, "`") || outer == "=P" && inner == "=P" {
					continue // a heredoc ends on a line of its own, $(( starts an arithmetic, a ` inside a ` ends it
				}
				_, a := open[k.name+"|"+outer]
				_, b := open[k.name+"|"+inner]
				if a || b {
					continue
				}
				if !k.refused && (outer == "=P" || outer == "eval P" || i >= firstUnlisted && i <= lastUnlisted) && opensGroup.MatchString(inner) {
					continue // arch (ls): bash has no such command, and zsh reads a choice of names
				}
				check(k.name, outer+" / "+inner, k.agent, strings.ReplaceAll(outer, "P", strings.ReplaceAll(inner, "P", k.cmd)), k.refused, known)
			}
		}
	}
	for _, place := range wordPlaces() {
		check("word", place, "", strings.ReplaceAll(place, "W", "demo-api/.env"), true, open)
		check("plain word", place, "", strings.ReplaceAll(place, "W", "/tmp/notes.txt"), false, refusedHarmless)
	}
	// A file an agent may not write: only a redirect that is read as one, and
	// a word that stays a word of its command, show it to that rule.
	writes := []string{"cp <(true) W", "cp =(true) W", "tee >(cat) W", "cp x W", "- cp x W", "repeat 1 cp x W"}
	for _, op := range outputs {
		writes = append(writes, "echo x "+op+"W", "echo x "+op+" W", op+" W echo x", "{ echo x; } "+op+" W", "echo x 2"+op+" W")
	}
	for _, place := range writes {
		check("write", place, "backend-dev", strings.ReplaceAll(place, "W", ".claude/x.json"), true, open)
		check("plain write", place, "backend-dev", strings.ReplaceAll(place, "W", "/tmp/x.json"), false, refusedHarmless)
	}
	if len(all) < 20000 {
		t.Fatalf("only %d commands: the generator lost its places", len(all))
	}
	if bad > 0 {
		t.Errorf("%d of %d commands answered wrong", bad, len(all))
	}
	if out := os.Getenv("GUARD_GRAMMAR_OUT"); out != "" { // for the comparison with the guards in Python
		var b strings.Builder
		for _, c := range all {
			line, _ := json.Marshal(c)
			fmt.Fprintf(&b, "%s\n", line)
		}
		if err := os.WriteFile(out, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
