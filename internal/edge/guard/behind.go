package guard

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// keeps are the data_programs of rules that name none: their words name files,
// packages, scripts or processes, and none of them starts a program it finds
// among them.
var keeps = set("mkdir", "rmdir", "touch", "chmod", "chown", "chgrp", "du", "df", "shasum", "sha256sum", "md5", "md5sum", "cmp", "comm", "pgrep", "pkill",
	"kill", "killall", "ps", "lsof", "basename", "dirname", "realpath", "readlink", "sleep", "date", "seq", "true", "false", ":", "set", "shift", "wait", "exit",
	"return", "break", "continue", "alias", "unalias", "hash", "whence", "where", "trap", "print", "let", "source", ".", "cd", "chdir", "pushd", "popd", "function",
	"setopt", "unsetopt", "shopt", "less", "more", "tac", "rev", "paste", "join", "strings", "xxd", "od", "base64", "open", "codesign", "xattr", "strip", "nm", "otool",
	"plutil", "defaults", "tar", "gtar", "bsdtar", "zip", "unzip", "gzip", "gunzip", "rsync", "scp", "ssh", "curl", "wget", "psql", "pg_dump", "sqlite3", "redis-cli",
	"brew", "pip", "pip3", "pipx", "apt", "apt-get", "python", "node", "ruby", "perl", "deno", "bun", "tsx", "tsc", "eslint", "prettier", "vitest", "jest",
	"playwright", "staticcheck", "golangci-lint", "govulncheck", "shellcheck", "actionlint", "fd", "say", "pbcopy")

// starters run a command that stands somewhere among their words, behind words
// of their own.
var starters = set("arch", "repeat", "flock", "lockf", "chronic", "ifne", "doas", "strace", "ltrace", "dtruss", "unbuffer", "script", "parallel", "watch", "viddy",
	"su", "ionice", "taskset", "taskpolicy", "chrt", "setarch", "chroot", "sandbox-exec", "xvfb-run", "npx", "bunx", "expect", "rlwrap", "tmux", "screen",
	"valgrind", "entr", "hyperfine", "nodemon", "concurrently", "direnv")

// runText are programs that hand a word of theirs to a shell.
var runText = set("watch", "viddy", "hyperfine", "entr", "parallel", "flock", "lockf", "script", "su", "nodemon", "concurrently", "tmux")

// packagers run a program of a package with the verb in runVerbs; what is
// behind their other verbs is data.
var packagers = set("npm", "pnpm", "yarn", "bun")

// runVerbs: tool run CMD, tool exec -- CMD. The command begins behind them.
var runVerbs = set("run", "exec", "x", "dlx")

var (
	echoes     = set("echo", "printf", "print")
	findStarts = regexp.MustCompile(`^-(?:exec|execdir|ok|okdir)$`)
	// fd takes -x glued to other options and to its command; the letters left
	// out take a value, and -tx is one.
	fdStarts = regexp.MustCompile(`^(?:-[^-cdeEjoStx]*[xX]|--exec(?:-batch)?(?:=|$))(.*)$`)
)

// startedIn are the commands among the words of find and fd.
func startedIn(name string, toks []string) (out [][]string) {
	for i, t := range toks {
		if name == "find" && findStarts.MatchString(t) {
			out = append(out, toks[i+1:])
		}
		if name == "fd" || name == "fdfind" {
			if m := fdStarts.FindStringSubmatch(t); m != nil && m[1] == "" {
				out = append(out, toks[i+1:])
			} else if m != nil {
				out = append(out, slices.Concat(m[1:2], toks[i+1:]))
			}
		}
	}
	return out
}

// data says that the words behind a program are never a command.
func (w *walker) data(name string, toks []string) bool {
	listed := keeps
	if w.DataPrograms != nil {
		listed = set(*w.DataPrograms...)
	}
	if packagers[name] && w.DataPrograms == nil && len(toks) > 1 && runVerbs[toks[1]] && toks[1] != "run" {
		return false
	}
	return readers[name] || listed[name] || listed[strings.TrimRight(name, "0123456789.")] || setsVars[name] || exports[name] || name == "find" || w.program(name)
}

// asked are the places in a call where a command may begin: all of them
// behind a starter; behind a program on no list the first word that is no
// option, or the next one when an option before it may have taken that, the
// same again when it is a verb that runs something, and the word behind a --.
func (w *walker) asked(toks []string) (at []int) {
	name, open, option := path.Base(toks[0]), true, false
	if w.data(name, toks) {
		return nil
	}
	for i := 1; i < len(toks); i++ {
		switch {
		case starters[name]:
			at = append(at, i)
		case toks[i] == "--":
			if i+1 < len(toks) {
				at = append(at, i+1)
			}
			return at
		case !open:
		case strings.HasPrefix(toks[i], "-"):
			option = true
		default:
			at = append(at, i)
			open, option = option || runVerbs[toks[i]], false
		}
	}
	return at
}

// behind asks the rules for programs where a program may start one of its
// words. zsh also begins a command inside one, at a
// { of its own: if true { make run } else { ls }.
func (w *walker) behind(toks []string, assigns []assign, at *folders, scratch, fed bool, depth int) string {
	for first := 1; len(toks) > 0; first = 0 {
		call, rest := toks, []string(nil)
		if i := slices.Index(toks, "{"); i >= 0 {
			call, rest = toks[:i], toks[i+1:]
		}
		if i := slices.Index(call, "}"); i >= 0 {
			call = call[:i]
		}
		if r := w.startedBy(call, first, assigns, at, scratch, fed, depth); r != "" {
			return r
		}
		toks = rest
	}
	return ""
}

// startedBy asks from the word first on; the word 0 was asked already when it
// is the command itself.
func (w *walker) startedBy(toks []string, first int, assigns []assign, at *folders, scratch, fed bool, depth int) string {
	if len(toks) == 0 {
		return ""
	}
	name := path.Base(toks[0])
	for _, call := range startedIn(name, toks) {
		if r := w.startedBy(call, 0, assigns, at, scratch, fed, depth); r != "" {
			return r
		}
	}
	places := w.asked(toks)
	if first == 0 {
		places = append([]int{0}, places...)
	}
	h := w.funcs[toks[0]]
	if h.hi > 0 {
		if r := w.handed(h, toks, assigns, at, fed, depth); r != "" {
			return r
		}
		for i := h.lo; i <= h.hi && i < len(toks); i++ {
			places = append(places, i)
		}
	}
	for _, i := range places {
		runs := h.hi > 0 && i >= h.lo && i <= h.hi
		if (runs && h.text || runText[name]) && strings.ContainsAny(toks[i], " \t\n") {
			if r := w.walk(toks[i], at.child(), depth+1, false, fed); r != "" {
				return r
			}
		}
		u := unwrap(toks[i:])
		u, free := w.projectWrappers(u, scratch)
		call := u.toks
		if len(call) == 0 || !starts(call[0], at) || strings.Contains(call[0], "/") && slices.ContainsFunc(*w.CLIs, func(c CLI) bool { return c.Package != "" && c.isPackage(call[0]) }) {
			continue // a Go package is a folder, whether it is there or not
		}
		alone := len(call) == 1 // a name, unless the program is known to start it
		if !alone || i == 0 || starters[name] || runs || toks[i-1] == "--" && slices.ContainsFunc(toks[1:i-1], func(t string) bool { return runVerbs[t] }) {
			if r := w.commands(call, slices.Concat(assigns, u.assigns), at, false); r != "" {
				return r
			}
		}
		if !alone {
			if r := w.clis(call, at.cwd, free); r != "" {
				return r
			}
		}
	}
	return ""
}

// starts: a word that is a folder, a pattern of packages or a file nobody
// may run is no program. One that is not there may be made before it is run.
func starts(word string, at *folders) bool {
	if word == "" || strings.HasPrefix(word, "-") || strings.HasSuffix(word, "...") {
		return false
	}
	if !strings.Contains(word, "/") || slices.ContainsFunc(at.all(), unknownFolder) {
		return true
	}
	return slices.ContainsFunc(at.all(), func(dir string) bool {
		info, err := os.Stat(at.resolve(word, dir))
		return err != nil || info.Mode().IsRegular() && info.Mode()&0o111 != 0
	})
}
