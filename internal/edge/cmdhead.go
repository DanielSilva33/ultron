package edge

import (
	"path"
	"regexp"
	"strings"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// subcommanded programs: only for these is the second word kept, so an
// argument such as `echo <secret>` never becomes part of the head.
var subcommanded = map[string]bool{
	"git": true, "go": true, "docker": true, "npm": true, "pnpm": true, "yarn": true, "npx": true,
	"make": true, "gh": true, "kubectl": true, "cargo": true, "brew": true, "railway": true,
	"vercel": true, "ultron": true, "terraform": true, "pip": true, "pip3": true, "uv": true,
	"bun": true, "deno": true, "systemctl": true, "launchctl": true, "claude": true,
}

// wrappers run the command that follows their options; the listed options
// take a value as the next word.
var wrappers = map[string]map[string]bool{
	"env":        {"-u": true, "--unset": true, "-C": true, "--chdir": true, "-S": true, "--split-string": true},
	"sudo":       {"-u": true, "-g": true, "-C": true, "-D": true, "-h": true, "-p": true, "-r": true, "-t": true, "-U": true, "-T": true},
	"time":       {"-f": true, "-o": true},
	"nice":       {"-n": true},
	"nohup":      {},
	"command":    {},
	"exec":       {"-a": true},
	"timeout":    {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"caffeinate": {"-t": true, "-w": true},
}

// maxHead caps cmd_head; maxNesting bounds one runner inside
// another.
const (
	maxHead    = 80
	maxNesting = 4
)

// A runner sets up an item's environment and runs what follows: NAME-env ITEM
// SLOT COMMAND, the two given as they are or as shell variables. An item has a
// number (DEMO-7): any other word may stand before a secret.
var (
	runnerItem = regexp.MustCompile(`^(?:[A-Z][A-Za-z0-9-]*-[0-9][A-Za-z0-9-]*|"?\$\{?[A-Za-z_]+\}?"?)$`)
	runnerSlot = regexp.MustCompile(`^(?:[0-9]{1,2}|"?\$\{?[A-Za-z_]+\}?"?)$`)
)

var skipped = map[string]bool{"cd": true, "pushd": true, "popd": true, "set": true, "export": true, "source": true, ".": true, "true": true}

// CmdHead reduces a shell command to its program and, for known tools, its
// subcommand: `cd x && FOO=1 demo-env DEMO-1 2 go test ./...` → `demo-env go test`.
func CmdHead(cmd string) string {
	for _, seg := range splitSegments(cmd) {
		if h := segmentHead(strings.Fields(seg), 0); h != "" {
			if len(h) > maxHead || scanner.Suspicious(h) {
				return "?"
			}
			return h
		}
	}
	return ""
}

// HasCommit reports whether any segment runs `git commit`, so a commit
// after `git add -A &&` is still detected.
func HasCommit(cmd string) bool {
	for _, seg := range splitSegments(cmd) {
		if strings.HasSuffix(segmentHead(strings.Fields(seg), 0), "git commit") {
			return true
		}
	}
	return false
}

func splitSegments(cmd string) []string {
	return strings.FieldsFunc(strings.NewReplacer("&&", ";", "||", ";", "|", ";", "\n", ";").Replace(cmd), func(r rune) bool { return r == ';' })
}

func segmentHead(f []string, depth int) string {
	for len(f) > 0 && isAssignment(f[0]) {
		f = f[1:]
	}
	for len(f) > 0 && wrappers[path.Base(f[0])] != nil {
		w := path.Base(f[0])
		f = f[1:]
		for len(f) > 0 && (strings.HasPrefix(f[0], "-") || isAssignment(f[0])) {
			if wrappers[w][f[0]] && len(f) > 1 {
				f = f[1:]
			}
			f = f[1:]
		}
		if w == "timeout" && len(f) > 0 {
			f = f[1:]
		}
	}
	if len(f) == 0 {
		return ""
	}
	prog := path.Base(strings.Trim(f[0], `"'`))
	if skipped[prog] {
		return ""
	}
	if !safeWord(prog, 40) {
		return "?"
	}
	if strings.HasSuffix(prog, "-env") {
		if len(f) > 3 && depth < maxNesting && runnerItem.MatchString(f[1]) && runnerSlot.MatchString(f[2]) {
			if h := segmentHead(f[3:], depth+1); h != "" && h != "?" {
				return prog + " " + h
			}
		}
		return prog
	}
	if prog == "git" {
		f = skipGitOptions(f)
	}
	if subcommanded[prog] && len(f) > 1 && isSubcommand(f[1]) {
		return prog + " " + f[1]
	}
	return prog
}

// gitOptArg are the global git options whose value is the next word.
var gitOptArg = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--config-env": true}

// skipGitOptions drops git's global options from f[1:], keeping f[0].
func skipGitOptions(f []string) []string {
	i := 1
	for i < len(f) && strings.HasPrefix(f[i], "-") {
		if gitOptArg[f[i]] {
			i++
		}
		i++
	}
	if i >= len(f) {
		return f[:1]
	}
	return append([]string{f[0]}, f[i:]...)
}

func isAssignment(s string) bool {
	i := strings.IndexByte(s, '=')
	return i > 0 && safeWord(s[:i], 64) && !strings.ContainsAny(s[:i], ".-/")
}

func isSubcommand(s string) bool {
	if len(s) == 0 || len(s) > 24 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func safeWord(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._+-", r)) {
			return false
		}
	}
	return true
}

// CdDir is the folder the first `cd <dir>` or `git -C <dir>` segment of cmd
// names, when that is a plain absolute path (one pair of outer quotes at
// most, no expansion, no glob); "" otherwise, and when a substitution or a
// heredoc comes first (its body splits into segments too).
func CdDir(cmd string) string {
	for _, seg := range splitSegments(cmd) {
		if strings.Contains(seg, "$(") || strings.Contains(seg, "`") || strings.Contains(seg, "<<") {
			return ""
		}
		f := strings.Fields(seg)
		switch {
		case len(f) == 2 && f[0] == "cd":
			return plainAbs(f[1])
		case len(f) > 2 && f[0] == "git":
			for i := 1; i+1 < len(f) && strings.HasPrefix(f[i], "-"); i++ {
				if f[i] == "-C" {
					return plainAbs(f[i+1])
				}
				if gitOptArg[f[i]] {
					i++
				}
			}
		}
	}
	return ""
}

func plainAbs(p string) string {
	if len(p) >= 2 && (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		p = p[1 : len(p)-1]
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	if strings.ContainsAny(p, "\"'\\$~*?[]{}<>()&|#") || !path.IsAbs(p) || path.Clean(p) != p {
		return ""
	}
	return p
}
