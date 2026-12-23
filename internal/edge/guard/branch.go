package guard

import (
	"errors"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	errBranch = errors.New("the branch is not known")

	configSection = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9.-]+)[^\]]*\]`)
	configKey     = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9-]*)\s*(?:=\s*(.*?))?\s*$`)
)

// branchNow is the branch the repository of dir is on, read from its files
// and not by a git. It is an error when a push that names no branch could go
// to another one: a detached HEAD, or a config that says where a push goes.
func branchNow(dir, home string) (string, error) {
	gitDir, err := gitFolder(dir)
	if err != nil {
		return "", err
	}
	head, err := smallFile(filepath.Join(gitDir, "HEAD"))
	branch, ok := strings.CutPrefix(strings.TrimSpace(head), "ref: refs/heads/")
	if err != nil || !ok || branch == "" {
		return "", errBranch
	}
	for _, file := range append(repoConfigs(gitDir), userConfigs(home)...) {
		text, err := smallFile(file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) || steersPush(text) {
			return "", errBranch
		}
	}
	return branch, nil
}

// gitFolder is the git dir of the repository dir is in.
func gitFolder(dir string) (gitDir string, err error) {
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	for {
		gitDir = filepath.Join(dir, ".git")
		fi, err := os.Stat(gitDir)
		if err == nil && !fi.IsDir() { // a worktree or a submodule
			text, err := smallFile(gitDir)
			to, ok := strings.CutPrefix(strings.TrimSpace(text), "gitdir: ")
			if err != nil || !ok {
				return "", errBranch
			}
			gitDir = from(dir, to)
		}
		if err == nil {
			return gitDir, nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return "", err
		}
		dir = filepath.Dir(dir)
	}
}

func repoConfigs(gitDir string) []string {
	common := gitDir
	if to, err := smallFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = from(gitDir, strings.TrimSpace(to))
	}
	return []string{filepath.Join(common, "config"), filepath.Join(gitDir, "config.worktree")}
}

func userConfigs(home string) []string {
	own := os.Getenv("XDG_CONFIG_HOME")
	if own == "" {
		own = filepath.Join(home, ".config")
	}
	return []string{filepath.Join(home, ".gitconfig"), filepath.Join(own, "git", "config"), "/etc/gitconfig"}
}

// steered says that a branch pushed by its name alone may go to a branch of
// another name: push.default=upstream sends it to its upstream, and
// remote.*.push maps it. A repository that is not found leaves the config of
// the user to ask. An include is followed, whatever its condition.
func steered(g gitCall, dir, home string) bool {
	steers := func(section, key, value string) bool {
		remote := section == "remote" || strings.HasPrefix(section, "remote.")
		value = strings.ToLower(value)
		return section == "push" && key == "default" && (value == "upstream" || value == "tracking") || remote && key == "push"
	}
	for _, c := range g.config {
		name, value, _ := strings.Cut(c, "=")
		if i := strings.LastIndex(name, "."); i > 0 && steers(strings.ToLower(name[:i]), strings.ToLower(name[i+1:]), value) {
			return true
		}
	}
	files := userConfigs(home)
	if gitDir, err := gitFolder(dir); err == nil {
		files = append(files, repoConfigs(gitDir)...)
	}
	for i := 0; i < len(files) && i < 32; i++ {
		text, err := smallFile(files[i])
		if err != nil {
			continue
		}
		for e := range entries(text) {
			if steers(e.section, e.key, e.value) {
				return true
			}
			if e.key == "path" && (e.section == "include" || e.section == "includeif") {
				to := e.value
				if rest, ok := strings.CutPrefix(to, "~/"); ok {
					to = filepath.Join(home, rest)
				}
				files = append(files, from(filepath.Dir(files[i]), to))
			}
		}
	}
	return false
}

func from(dir, to string) string {
	if filepath.IsAbs(to) {
		return to
	}
	return filepath.Join(dir, to)
}

func smallFile(file string) (string, error) {
	f, err := openRegular(file, os.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return string(b), err
}

type entry struct{ section, key, value string }

// entries are the lines of a git config; a section without a key is one too.
func entries(config string) iter.Seq[entry] {
	return func(yield func(entry) bool) {
		section := ""
		for line := range strings.Lines(config) {
			line = strings.TrimSpace(line)
			if m := configSection.FindStringSubmatch(line); m != nil {
				if section, line = strings.ToLower(m[1]), line[len(m[0]):]; !yield(entry{section: section}) {
					return
				}
			}
			if m := configKey.FindStringSubmatch(line); m != nil && !yield(entry{section, strings.ToLower(m[1]), strings.Trim(m[2], `"`)}) {
				return
			}
		}
	}
}

// steersPush says that a git config sends a push that names no branch
// somewhere else than to the branch of the same name, or that it reads
// another file, which could.
func steersPush(config string) bool {
	for e := range entries(config) {
		section, key, value := e.section, e.key, strings.ToLower(e.value)
		remote := section == "remote" || strings.HasPrefix(section, "remote.")
		switch {
		case section == "include", section == "includeif", section == "push" && key == "default" && value != "simple" && value != "current" && value != "nothing",
			remote && (key == "push" || key == "mirror" && value != "false"):
			return true
		}
	}
	return false
}

// keepsBranch are the git verbs that leave the folder on its branch and say
// nothing about where a push goes. Any other one, an alias too, may not.
var keepsBranch = set("", "add", "apply", "blame", "cat-file", "check-ignore", "cherry-pick", "clean", "commit", "describe", "diff", "fetch",
	"for-each-ref", "grep", "log", "ls-files", "ls-remote", "merge", "merge-base", "mv", "pull", "push", "reflog", "reset", "restore",
	"rev-list", "rev-parse", "revert", "rm", "shortlog", "show", "stash", "status", "tag")

var branchShown = set("--show-current", "-a", "-v", "-vv", "-r", "--list")

// movesBranch says that a command may leave another branch checked out, so
// that what the disk says now is not what a push beside it finds.
func movesBranch(toks []string, redirects []redirect) bool {
	if slices.ContainsFunc(redirects, func(r redirect) bool { return strings.Contains(r.target, ".git/") }) {
		return true
	}
	if len(toks) == 0 {
		return false
	}
	if name := filepath.Base(toks[0]); readers[name] && name != "git" && name != "gh" {
		return false
	}
	if strings.HasPrefix(toks[0], "$") {
		return true
	}
	for i, t := range toks {
		switch filepath.Base(t) {
		case "git":
			g := parseGit(toks[i:])
			shows := g.sub == "branch" && !slices.ContainsFunc(g.args, func(a string) bool { return !branchShown[a] })
			if !keepsBranch[g.sub] && !shows || g.sub == "stash" && slices.Contains(g.args, "branch") {
				return true
			}
			if i == 0 {
				return false // the rest is its own
			}
		case "gh":
			if slices.Contains(toks[i:], "checkout") {
				return true
			}
		}
	}
	return false
}
