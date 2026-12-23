package waste

import (
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge"
)

// Command classes are heuristics over the command text, split the way the
// hook splits it. They fail closed: a substitution, a heredoc or a file
// redirect is never read-only.

var (
	readHeads = set("cat", "head", "tail", "sed", "nl", "grep", "egrep", "rg", "ls", "wc", "find", "stat", "file",
		"jq", "cut", "sort", "uniq", "pwd", "echo", "printf", "test", "tree", "diff", "awk", "du", "which", "date",
		"basename", "dirname", "true")
	fileReaders = set("cat", "head", "tail", "sed", "nl")
	gitReads    = set("status", "log", "show", "diff", "rev-parse", "ls-files", "blame", "grep")
	writeHeads  = set("sed", "perl", "python", "python3", "tee", "patch", "mv", "cp", "rm")
	gitWrites   = set("apply", "checkout", "restore", "revert", "merge", "rebase", "cherry-pick")

	// nullRedirect matches the redirects that write no file.
	nullRedirect = regexp.MustCompile(`[0-9&]?>+ ?(/dev/null|&[0-9])`)
	redirect     = regexp.MustCompile(`[0-9&]?>+\s*\S+`)
	markPrefix   = regexp.MustCompile(`^\s*ultron mark\s+('[^']*'|"[^"]*")\s*&&\s*`)
	gateRun      = regexp.MustCompile(`^(\S*/)?(go (test|vet|build)|(npm|pnpm|yarn|bun) (run )?(test|lint|build|typecheck|check)|make|pytest|cargo (test|build|clippy)|tsc|vitest|playwright test|[^\s;&|]*check[^\s;&|]*\.sh)(\s|;|$)`)
	wrapArg      = regexp.MustCompile(`^[$\w.-]+$`)
)

func set(s ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range s {
		m[k] = true
	}
	return m
}

// segments splits a command at its operators and drops assignments and cd.
func segments(cmd string) [][]string {
	var out [][]string
	for _, seg := range strings.FieldsFunc(strings.NewReplacer("&&", ";", "||", ";", "|", ";", "\n", ";").Replace(cmd),
		func(r rune) bool { return r == ';' }) {
		f := strings.Fields(seg)
		for len(f) > 0 && strings.Contains(f[0], "=") && !strings.ContainsAny(f[0], `/"'`) {
			f = f[1:]
		}
		if len(f) == 0 || f[0] == "cd" {
			continue
		}
		f[0] = path.Base(f[0])
		out = append(out, f)
	}
	return out
}

func has(f []string, flags ...string) bool {
	for _, a := range f {
		for _, fl := range flags {
			if a == fl {
				return true
			}
		}
	}
	return false
}

// inPlace reports a sed -i, with or without a backup suffix.
func inPlace(f []string) bool {
	for _, a := range f[1:] {
		if strings.HasPrefix(a, "-i") {
			return true
		}
	}
	return false
}

func writesFile(cmd string) bool {
	return strings.Contains(nullRedirect.ReplaceAllString(cmd, ""), ">")
}

// readOnly reports whether every segment only reads.
func readOnly(cmd string) bool {
	if strings.Contains(cmd, "$(") || strings.ContainsAny(cmd, "`") || strings.Contains(cmd, "<<") || writesFile(cmd) {
		return false
	}
	segs := segments(cmd)
	for _, f := range segs {
		switch {
		case f[0] == "git":
			if len(f) < 2 || !gitReads[f[1]] {
				return false
			}
		case !readHeads[f[0]], f[0] == "sed" && inPlace(f), f[0] == "find" && has(f, "-delete", "-exec", "-execdir"):
			return false
		}
	}
	return len(segs) > 0
}

// edits reports whether a command may change a file between two gate runs.
func edits(cmd string) bool {
	if writesFile(cmd) {
		return true
	}
	for _, f := range segments(cmd) {
		if f[0] == "git" && len(f) > 1 && gitWrites[f[1]] || f[0] == "sed" && inPlace(f) || f[0] != "sed" && writeHeads[f[0]] {
			return true
		}
	}
	return false
}

// span is a file a command prints and the lines of it.
type span struct {
	path   string
	lo, hi int
}

// readPaths lists the files a read-only command prints.
func readPaths(cmd string) []string {
	var out []string
	for _, s := range readSpans(cmd) {
		out = append(out, s.path)
	}
	return out
}

var (
	sedLines = regexp.MustCompile(`^(\d+)(?:,(\d+))?p$`)
	headN    = regexp.MustCompile(`^-n?(\d+)$`)
)

// linesOf is the lines a cat, head, tail, sed or nl segment prints: a
// sed -n 'A,Bp' or a head -n N is bounded; anything else (tail included,
// whose start depends on the file) prints the whole file.
func linesOf(f []string, script string) (lo, hi int) {
	lo, hi = 1, math.MaxInt
	switch f[0] {
	case "sed":
		if m := sedLines.FindStringSubmatch(strings.Trim(script, `"'`)); m != nil && has(f, "-n") {
			lo, _ = strconv.Atoi(m[1])
			hi = lo
			if m[2] != "" {
				hi, _ = strconv.Atoi(m[2])
			}
			if lo < 1 || hi < lo {
				return 1, math.MaxInt
			}
		}
	case "head":
		for i := 1; i < len(f); i++ {
			if m := headN.FindStringSubmatch(f[i]); m != nil {
				hi, _ = strconv.Atoi(m[1])
			} else if f[i] == "-n" && i+1 < len(f) {
				hi, _ = strconv.Atoi(f[i+1])
			}
		}
		if hi < 1 {
			return 1, math.MaxInt
		}
	}
	return lo, hi
}

// readSpans lists the files a read-only command prints, with the lines of
// each: the file arguments of cat, head, tail, sed and nl, relative ones
// joined to the command's cd.
func readSpans(cmd string) []span {
	if !readOnly(cmd) {
		return nil
	}
	dir := edge.CdDir(cmd)
	var out []span
	seen := map[string]bool{}
	for _, f := range segments(cmd) {
		if !fileReaders[f[0]] {
			continue
		}
		script := ""
		first := f[0] == "sed"
		var files []string
		for i := 1; i < len(f); i++ {
			a := f[i]
			if strings.HasPrefix(a, "-") {
				if (a == "-n" || a == "-c") && f[0] != "sed" && f[0] != "cat" {
					i++ // the count
				}
				continue
			}
			if first {
				first, script = false, a
				continue
			}
			if len(a) >= 2 && (a[0] == '"' || a[0] == '\'') && a[len(a)-1] == a[0] {
				a = a[1 : len(a)-1]
			}
			if a == "" || strings.ContainsAny(a, "*?$[]{}\"'\\<>()~") {
				continue
			}
			if !path.IsAbs(a) && dir != "" {
				a = path.Join(dir, a)
			}
			files = append(files, a)
		}
		lo, hi := linesOf(f, script)
		for _, a := range files {
			if !seen[a] {
				seen[a] = true
				out = append(out, span{a, lo, hi})
			}
		}
	}
	return out
}

// gateKey is the command's build, test and check segments, in order, with
// redirects and spacing dropped: the same gate keeps one key whatever it is
// chained to or piped into. "" when the command runs none.
func gateKey(cmd string) string {
	var keys []string
	for _, seg := range strings.FieldsFunc(strings.NewReplacer("&&", ";", "||", ";", "|", ";", "\n", ";").Replace(markPrefix.ReplaceAllString(cmd, "")),
		func(r rune) bool { return r == ';' }) {
		k := strings.Join(strings.Fields(redirect.ReplaceAllString(seg, "")), " ")
		if gateAtHead(k) {
			keys = append(keys, k)
		}
	}
	return strings.Join(keys, " && ")
}

var wrappers = set("time", "env", "nice", "exec", "sudo", "npx", "command", "timeout", "bash", "sh")

// gateAtHead reports whether a segment runs a gate as its command, behind
// at most env assignments and wrappers (time, ultron-env, a $W variable and
// the plain arguments they take). A gate word that is only an argument
// (grep -rn make docs, echo make it so) is not a run.
func gateAtHead(seg string) bool {
	f := strings.Fields(seg)
	wrapped := false
	for i := range f {
		if gateRun.MatchString(strings.Join(f[i:], " ")) {
			return true
		}
		base := path.Base(f[i])
		switch {
		case strings.Contains(f[i], "=") && !strings.ContainsAny(f[i], `/"'`):
		case wrappers[base], strings.Contains(base, "env"), strings.HasPrefix(f[i], "$"):
			wrapped = true
		case wrapped && wrapArg.MatchString(f[i]):
		default:
			return false
		}
	}
	return false
}
