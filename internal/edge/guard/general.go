package guard

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

//go:embed general.json
var generalRules []byte

// General are the rules of a project that has none of its own: secret files,
// rewritten history and pushes to a protected branch. They know no role, no
// checkout and no folder of agents.
func General() (*Rules, error) {
	r, err := Parse(generalRules)
	if err != nil {
		return nil, fmt.Errorf("the general rules: %w", err)
	}
	r.general = true
	return r, nil
}

// General says that the project has no rules of its own.
func (g *Guard) General() bool { return g.general }

// LoadOrGeneral reads the rules file of the project at root, or takes the
// general rules when there is none. A file that is there and cannot be used
// stays an error.
func LoadOrGeneral(file, root string) (*Rules, error) {
	if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
		return Load(file)
	}
	if _, err := os.Stat(root); err != nil {
		return nil, err
	}
	return General()
}

const (
	generalFlags     = "push flags [{}] are not allowed (no force, mirror, all, delete)."
	generalNoRef     = "a push needs its remote and its branch written out, so that a protected branch cannot be meant."
	generalProtected = "a protected branch takes no push ('{}'). Push another branch and open a pull request."
)

var (
	protectedBranch = regexp.MustCompile(`(?i)^(main|master|trunk|production|prod|release([/-].*)?)$`)
	plainRef        = regexp.MustCompile(`^[A-Za-z0-9._/@#-]+(:[A-Za-z0-9._/@#-]+)?$`)
	pushFlags       = []string{"-u", "--set-upstream", "-n", "--dry-run", "-v", "--verbose", "-q", "--quiet", "--porcelain", "--progress",
		"--no-verify", "--tags", "--follow-tags", "--atomic", "-4", "-6"}
)

// pushSteered ends in the way out, too.
const pushSteered = "the git config sends '{arg}' to a branch of another name (push.default=upstream or remote.*.push). Name both: git push <remote> {arg}:{arg}."

// into is the folder a git call runs in.
func (f *folders) into(g gitCall) string {
	dir := f.cwd
	for _, d := range g.dirs {
		dir = f.resolve(d, dir)
	}
	return dir
}

// generalWhere ends in the way out.
const generalWhere = "this push names no branch, and which one it takes cannot be told here. Name it: git push <remote> <branch>."

var (
	ignoreFile = regexp.MustCompile(`(^|/)\.[a-z]*ignore$`)
	cpPlain    = regexp.MustCompile(`^-[nvp]+$|^--no-clobber$`) // -f and -i take the -n back on a Mac
	jqPlain    = regexp.MustCompile(`^(-[rcesSnMCaj]+|--(raw-output|compact-output|exit-status|slurp|sort-keys|null-input|tab))$`)

	// runsText are the ways the text a search prints may run after all.
	runsText = regexp.MustCompile(`\b(sh|bash|zsh|dash|ksh|fish|xargs|parallel|eval|source|tee|while|read|python[0-9.]*|perl|ruby|node|osascript|awk)\b|[<>]\(|--(pre|hostname-bin)\b`)
)

// sparing leaves out the words of a command that name a secret file and read
// none: one more line of an ignore file, a question to it, the copy of an
// example that writes over nothing (cp -n: the file there may be the only
// copy), a filter of jq. Only the general rules do this; the rules of a
// project are held to its older guard.
func (w *walker) sparing(toks []string, redirects []redirect, fed bool) []string {
	if !w.general || len(toks) < 2 {
		return toks
	}
	var files []string
	for _, r := range redirects {
		if r.toFile() {
			files = append(files, r.target)
		}
	}
	args := toks[1:]
	isOption := func(a string) bool { return strings.HasPrefix(a, "-") }
	switch path.Base(toks[0]) {
	case "echo", "printf":
		if !fed && len(files) == 1 && ignoreFile.MatchString(files[0]) {
			return toks[:1]
		}
	case "git":
		stdin := func(a string) bool { return strings.HasPrefix(a, "--s") }
		if g := parseGit(toks); g.sub == "check-ignore" && !fed && len(files) == 0 && !slices.ContainsFunc(g.args, stdin) {
			return toks[:len(toks)-len(g.args)]
		}
	case "cp":
		words := slices.DeleteFunc(slices.Clone(args), cpPlain.MatchString)
		keeps := slices.ContainsFunc(args, func(a string) bool { return cpPlain.MatchString(a) && strings.Contains(a, "n") })
		if keeps && len(words) == 2 && !slices.ContainsFunc(words, isOption) && words[1] == args[len(args)-1] {
			return toks[:len(toks)-1]
		}
	case "jq":
		filter := slices.IndexFunc(args, func(a string) bool { return !isOption(a) })
		if filter >= 0 && w.SecretFiles.Word.match(args[filter]) && !strings.Contains(args[filter], "/") &&
			!slices.ContainsFunc(args, func(a string) bool { return isOption(a) && !jqPlain.MatchString(a) }) {
			return slices.Concat(toks[:1+filter], args[filter+1:])
		}
	}
	return toks
}

// generalPush judges a push by the branch it goes to. One that names none is
// judged by the branch its folder is on.
func (w *walker) generalPush(g gitCall, at *folders) string {
	var bad, pos []string
	for _, a := range g.args {
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
		} else if !slices.Contains(pushFlags, a) {
			bad = append(bad, a)
		}
	}
	if len(bad) > 0 {
		return strings.ReplaceAll(generalFlags, "{}", "'"+strings.Join(bad, "', '")+"'")
	}
	refs := []string{"HEAD"}
	if len(pos) > 1 {
		refs = pos[1:]
	}
	for _, ref := range refs {
		if ref == "HEAD" {
			dir := at.into(g)
			branch, err := "", errBranch
			if len(g.config) == 0 && !g.elsewhere && g.unknown == "" && !at.lost && !at.unsure && !unknownFolder(dir) {
				branch, err = branchNow(dir, w.home)
			}
			if err != nil {
				return generalWhere
			}
			w.byBranch, ref = true, branch
		}
		_, dst, named := strings.Cut(ref, ":")
		if !named && len(pos) > 1 && ref != "HEAD" && steered(g, at.into(g), w.home) {
			return fill(pushSteered, "{arg}", ref)
		}
		if !named {
			dst = ref
		}
		dst = strings.TrimPrefix(strings.TrimPrefix(dst, "refs/"), "heads/")
		if !plainRef.MatchString(ref) || dst == "HEAD" || dst == "@" {
			return generalNoRef
		}
		if protectedBranch.MatchString(dst) {
			return strings.ReplaceAll(generalProtected, "{}", ref)
		}
	}
	return ""
}
