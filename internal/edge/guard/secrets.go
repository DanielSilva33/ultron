package guard

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	rgOut        = regexp.MustCompile(`^(--i?glob=|-g)!`)
	rgGlob       = set("-g", "--glob", "--iglob")
	pathspecOut  = regexp.MustCompile(`^:(!|\^|\(exclude\))`)
	messageValue = regexp.MustCompile(`^(-[A-Za-z]*m|--message|-t|--title|-b|--body|--notes)$`)
	messageArg   = regexp.MustCompile(`(?s)^(-m.|--(message|title|body|notes)=)`)
	findRuns     = regexp.MustCompile(`^-(exec|ok|fprint|delete)`)
	findNames    = set("-name", "-iname", "-path", "-ipath")

	grepWords     = set("grep", "egrep", "fgrep", "ggrep")
	searchLong    = set("--include", "--exclude", "--exclude-dir", "--max-count", "--glob", "--iglob", "--type", "--type-not", "--max-depth")
	grepNoPattern = regexp.MustCompile(`^(-[A-Za-z]*[ef]|--regexp|--file)`)
	grepTree      = regexp.MustCompile(`^(-[A-Za-z]*[rR][A-Za-z]*|--(dereference-)?recursive|--directories=recurse)$`)
	grepSilent    = regexp.MustCompile(`^(-[A-Za-z]*[lLcq][A-Za-z]*|--files-with(out)?-match(es)?|--count|--quiet)$`) // prints no line
	grepInclude   = regexp.MustCompile(`^--include=.*\.[A-Za-z]+$`)
)

var (
	// excludes have --exclude PATTERN; the value lists their one-letter
	// options that take a value. rg leaves out with a glob that starts with !.
	excludes = map[string]string{"grep": "efABCmdD", "egrep": "efABCmdD", "fgrep": "efABCmdD", "ggrep": "efABCmdD", "rsync": "efBTM",
		"tar": "fCTXbsKFgHILNV", "gtar": "fCTXbsKFgHILNV", "bsdtar": "fCTXbsKFgHILNV", "diff": "ILFxXUCW", "du": "dBtI", "rg": "gtTABCmjMrEdef"}
	tarWords = set("tar", "gtar", "bsdtar")
	listed   = regexp.MustCompile(`[ \t\n\r\f\v]+|\\[nt0]`)
)

// leftOut says which arguments name a file for the program to leave out,
// and which may be an option of it. Only a program that has such an option
// leaves a file out: before a --, and not where the word is a pattern or may
// be the value of the option before it. A git pathspec says it itself.
func leftOut(toks []string, text map[int]bool) (out, option map[int]bool) {
	name, args := path.Base(toks[0]), toks[1:]
	out, option = map[int]bool{}, map[int]bool{}
	letters, has := excludes[name]
	ended, value := false, false
	for i, a := range args {
		option[i] = !ended && !value && !text[i]
		before := i > 0 && option[i-1]
		switch {
		case name == "git":
			out[i] = pathspecOut.MatchString(a)
		case name == "rg":
			out[i] = option[i] && rgOut.MatchString(a) || before && rgGlob[args[i-1]] && strings.HasPrefix(a, "!")
		case has:
			// Apart from its value, --exclude counts only where the word before it
			// cannot take it as a value: tar reads a first word without a dash
			// as its letters.
			apart := before && args[i-1] == "--exclude" && !(i == 2 && tarWords[name] && !strings.HasPrefix(args[0], "-"))
			out[i] = !ended && !text[i] && strings.HasPrefix(a, "--exclude=") || apart
		}
		ended = ended || option[i] && a == "--"
		long := strings.HasPrefix(a, "--")
		value = option[i] && len(a) > 1 && a[0] == '-' && !ended &&
			(long && !strings.Contains(a, "=") || !long && strings.IndexByte(letters, a[len(a)-1]) >= 0)
	}
	return out, option
}

// named says that a word names a secret file for the program to open.
func (s SecretFiles) named(arg string) bool {
	return s.plainly(arg) || s.globbed(arg)
}

// replaced is a ${name/text/text}: what it spells can be worked out when the
// text it looks for is plain.
var replaced = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)/(/?)([^/}*?\[\\$#%]+)/?([^}$]*)\}`)

// holds: a piece of the value names a secret file, which is what a word that
// cuts a part off the value may spell.
func (s SecretFiles) holds(v string) bool {
	for i := range len(v) {
		if s.Name.match(v[i:]) || s.Name.match(v[:len(v)-i]) {
			return true
		}
		for j := i + 1; len(v) <= 64 && j < len(v); j++ {
			if s.Name.match(v[i:j]) {
				return true
			}
		}
	}
	return false
}

// plainly: without the globs that end early, which no shell expands in a
// list of names for another program.
func (s SecretFiles) plainly(arg string) bool {
	return s.Name.match(s.Except.re.ReplaceAllString(arg, "_${1}"))
}

// included: a glob of names to search takes in a secret file, one of the
// samples or one that is there. One that does not end in plain letters may.
func (s SecretFiles) included(include string, there []string) bool {
	return slices.ContainsFunc(braces(include), func(glob string) bool {
		return !grepInclude.MatchString(glob) || slices.ContainsFunc(slices.Concat(s.Samples, there), func(n string) bool {
			ok, err := path.Match(strings.ReplaceAll(strings.TrimPrefix(glob, "--include="), "[!", "[^"), n)
			return ok || err != nil
		})
	})
}

// globbed: the last part of a path is a glob that fits a secret file.
func (s SecretFiles) globbed(arg string) bool {
	last := strings.ReplaceAll(arg[strings.LastIndexByte(arg, '/')+1:], "[!", "[^")
	return strings.HasPrefix(last, ".") && strings.ContainsAny(last, "*?[") && slices.ContainsFunc(s.Samples, func(n string) bool {
		ok, _ := path.Match(last, n)
		return ok
	})
}

// word says what a word is checked as. text: only a word that is nothing but
// the file counts. list: it holds names for another program, so each part
// counts as a file. code: a program reads it as its own language, where braces
// are blocks.
type word struct{ text, list, code bool }

// codeTakers take a script as a word. A program that may hand its words to a
// shell is not among them.
var codeTakers = set("node", "perl", "python", "python3", "ruby", "awk", "jq")

// noteLiteral keeps the words whose braces all stand in quotes. One text that
// was seen both ways is a list.
func (w *walker) noteLiteral(toks []token) {
	if w.literal == nil {
		w.literal = map[string]bool{}
	}
	for _, t := range toks {
		if !t.op && strings.Contains(t.text, "{") {
			before, seen := w.literal[t.text]
			w.literal[t.text] = !t.bare && (before || !seen)
		}
	}
}

// dotUnknown is a file whose name is a dot and a value nobody can read.
var dotUnknown = regexp.MustCompile(`(^|/)\.\$[A-Za-z_{(][^/]*$`)

// secretWord refuses a word that names a secret file, in any of its spellings.
func (w *walker) secretWord(arg string, as word, vars map[string]string) string {
	s := w.SecretFiles
	if !as.text && dotUnknown.MatchString(arg) {
		return fill(s.Reason, "{arg}", arg)
	}
	for _, m := range edited.FindAllStringSubmatch(arg, -1) {
		if s.holds(vars[m[1]]) {
			return fill(s.Reason, "{arg}", arg)
		}
	}
	for _, m := range replaced.FindAllStringSubmatch(arg, -1) {
		v, ok := vars[m[1]]
		if n := 1 - 2*len(m[2]); ok && s.named(strings.Replace(arg, m[0], strings.Replace(v, m[3], m[4], n), 1)) {
			return fill(s.Reason, "{arg}", arg)
		}
	}
	var made []string
	for _, sp := range spellings(arg, vars) {
		made = append(made, sp)
		if words := braces(sp); len(words) > 1 {
			made = append(made, words...)
		}
	}
	for _, sp := range made {
		if len(made) >= maxBraces && !as.text && !as.code && strings.Contains(strings.ReplaceAll(sp, "..", ""), ".") {
			if _, _, _, more := cutBraces(sp); more { // more words than are read here, of files with a dot
				return fill(s.Reason, "{arg}", arg)
			}
		}
		parts := []string{sp}
		if as.list {
			parts = listed.Split(sp, -1)
		}
		for _, p := range parts {
			if p != "" && (as.list && s.plainly(p) || !as.list && s.named(p) && (!as.text || s.Word.match(p))) {
				return fill(s.Reason, "{arg}", p)
			}
		}
	}
	return ""
}

// secretsAside looks at the words of a command that are not among its
// arguments.
func (w *walker) secretsAside(u unwrapped, seg segment, redirects []redirect, vars map[string]string, list bool) string {
	for _, r := range redirects {
		here := r.op == "<<<"
		if reason := w.secretWord(r.target, word{text: here, list: list && here}, vars); reason != "" {
			return reason
		}
	}
	for _, v := range u.values {
		if reason := w.secretWord(v, word{}, vars); reason != "" {
			return reason
		}
	}
	for _, a := range u.assigns {
		if len(u.toks) == 0 && !strings.Contains(a.name, "[") {
			continue // checked where it is used; the value of a[0] could not be followed
		}
		if reason := w.secretWord(a.value, word{}, vars); reason != "" {
			return reason
		}
	}
	if len(u.toks) > 0 && !(seg.pattern && len(u.toks) == 1) { // alone too: a word no rule knows is not proved harmless
		return w.secretWord(u.toks[0], word{}, vars)
	}
	return ""
}

// secretList looks at what xargs or a loop reads: a line that is nothing but
// a secret file.
func (w *walker) secretList(docs []*heredoc, vars map[string]string) string {
	for _, d := range docs {
		for line := range strings.SplitSeq(expand(d.text, vars), "\n") {
			if line = strings.TrimSpace(line); w.SecretFiles.Word.match(line) && !strings.Contains(line, " ") {
				if reason := w.secretWord(line, word{}, vars); reason != "" {
					return reason
				}
			}
		}
	}
	return ""
}

// secrets refuses a command that names a secret file. In a word that is text
// to the program (a message, a pattern, what echo prints) only a word that is
// nothing but the file counts.
func (w *walker) secrets(toks []string, fed bool, vars map[string]string) string {
	s := w.SecretFiles
	if len(toks) == 0 || slices.Contains(s.NotRun, path.Base(toks[0])) {
		return ""
	}
	text := textArgs(toks, fed)
	out, _ := leftOut(toks, text)
	for i, arg := range toks[1:] {
		if out[i] {
			continue
		}
		if reason := w.secretWord(arg, word{text: text[i], list: fed && !text[i], code: codeTakers[path.Base(toks[0])] && w.literal[arg]}, vars); reason != "" {
			return reason
		}
	}
	return ""
}

// patternWords says which arguments of a grep or an rg are the pattern.
func patternWords(name string, args []string) map[int]bool {
	out, first, given, takes := map[int]bool{}, -1, false, "ABCmdD"
	if name == "rg" {
		takes = "gtTABCmjMrEd"
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if first < 0 && i+1 < len(args) {
				first = i + 1
			}
			break
		}
		if strings.HasPrefix(a, "--") {
			key, _, attached := strings.Cut(a, "=")
			switch {
			case key == "--files": // rg: every word is a place
				given = true
			case strings.HasPrefix(key, "--reg") || key == "--file":
				given = true
				if !attached {
					i++
					out[i] = key != "--file"
				}
			case searchLong[key] && !attached:
				i++
			}
			continue
		}
		if len(a) < 2 || a[0] != '-' {
			if first < 0 {
				first = i
			}
			continue
		}
		at := strings.IndexAny(a, takes+"ef")
		if at < 0 {
			continue
		}
		given = given || a[at] == 'e' || a[at] == 'f'
		pattern := a[at] == 'e'
		if at == len(a)-1 {
			i++
		}
		if pattern {
			out[i] = true
		}
	}
	if !given && first >= 0 {
		out[first] = true
	}
	return out
}

// textArgs says which arguments are text to the program and name no file.
// fed: another command reads the output, so what is printed names files
// after all.
func textArgs(toks []string, fed bool) map[int]bool {
	name, args, out := path.Base(toks[0]), toks[1:], map[int]bool{}
	switch {
	case name == "ultron" || !fed && (name == "echo" || name == "printf" || name == "ls" || name == "git" && parseGit(toks).sub == "ls-files"):
		for i := range args {
			out[i] = true
		}
	case name == "find" && !fed:
		if !slices.ContainsFunc(args, findRuns.MatchString) {
			for i, a := range args {
				out[i+1] = out[i+1] || findNames[a]
			}
		}
	case grepWords[name] || name == "rg":
		return patternWords(name, args)
	case carriesMessage(toks):
		value := false
		for i, a := range args {
			if value || messageArg.MatchString(a) {
				out[i] = true
			}
			value = !value && messageValue.MatchString(a)
		}
	}
	return out
}

// search refuses a recursive grep over a whole main checkout: it prints what
// its secret files hold.
func (w *walker) search(toks []string, at *folders) string {
	args := toks[1:]
	if !grepWords[path.Base(toks[0])] || !slices.ContainsFunc(args, grepTree.MatchString) || slices.ContainsFunc(args, grepSilent.MatchString) {
		return ""
	}
	var places, includes []string
	out, option := leftOut(toks, patternWords(path.Base(toks[0]), args))
	for i, a := range args {
		if i > 0 && option[i-1] && toks[i] == "--include" {
			a, option[i] = "--include="+a, true
		}
		if option[i] && strings.HasPrefix(a, "--include=") {
			includes = append(includes, a) // grep reads what any of them takes in
		}
		if out[i] && w.SecretFiles.Name.match(strings.TrimPrefix(a, "--exclude=")) {
			return ""
		}
		if !strings.HasPrefix(a, "-") && !out[i] {
			places = append(places, a)
		}
	}
	if len(places) > 0 && !slices.ContainsFunc(args, grepNoPattern.MatchString) {
		places = places[1:]
	}
	if len(places) == 0 {
		places = []string{"."}
	}
	for _, p := range places {
		dir := at.resolve(p, at.cwd)
		for _, c := range *w.Checkouts {
			top := w.top(c)
			if !under(top, dir) {
				continue
			}
			there := w.secretsIn(top)
			if len(there) > 0 && (len(includes) == 0 || slices.ContainsFunc(includes, func(a string) bool { return w.SecretFiles.included(a, there) })) {
				return fill(w.SecretFiles.SearchReason, "{arg}", p, "{checkout}", c)
			}
		}
	}
	return ""
}

// secretsIn are the secret files right in a folder.
func (w *walker) secretsIn(dir string) (out []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if w.SecretFiles.named(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}
