package guard

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	maxNesting = 3
	// minBinary: a Go program is larger; smaller files are not searched.
	minBinary = 2_000_000
)

var (
	namesGit    = regexp.MustCompile(`\b(git|gh)\b`)
	commitFile  = regexp.MustCompile(`\bgit\b.*\bcommit\b.*?(?:-F|--file)[= ]?\s*(\S+)`)
	prFile      = regexp.MustCompile(`\bgh\b.*\bpr\b.*?(?:-F|--body-file)[= ]?\s*(\S+)`)
	rawPush     = regexp.MustCompile(`\bgit(\s+(-C\s+\S+|-c\s+\S+|-\S+))*\s+push\b`)
	ghAPIWrite  = regexp.MustCompile(`^(-X|--method|-f|-F|--field|--raw-field|--input)`)
	deletesRef  = regexp.MustCompile(`^(-D|--delete|-d)$`)
	aliasConfig = regexp.MustCompile(`(?i)^alias\.`)
	unquote     = strings.NewReplacer("'", "", `"`, "", `\`, "")
)

// shell returns the reason a command is refused, "" when it may run.
func (g *Guard) shell(c call, command string) string {
	if command == "" {
		return ""
	}
	if r := g.refusedText(c, command, unquote.Replace(command)); r != "" {
		return r
	}
	if namesGit.MatchString(command) && g.Attribution.Match.match(command) {
		return g.Attribution.Reason
	}
	var m []string
	if strings.Contains(command, "-F") || strings.Contains(command, "file") { // the patterns are slow on a long message
		if m = commitFile.FindStringSubmatch(command); m == nil {
			m = prFile.FindStringSubmatch(command)
		}
	}
	if m != nil && m[1] != "-" {
		file := g.resolve(m[1], c.cwd)
		if fi, err := os.Stat(file); err == nil && fi.Mode().IsRegular() {
			b, err := os.ReadFile(file)
			if err != nil {
				return "the commit message file cannot be read: " + err.Error()
			}
			if g.Attribution.Match.match(string(b)) {
				return "commit message file carries an attribution trailer."
			}
		}
	}
	w := walker{Guard: g, call: c, inert: g.general && !runsText.MatchString(command), built: map[string]string{}}
	at := g.newFolders(c.cwd)
	reason := w.walk(command, at, 0, false, false)
	if reason == "" && runsLater.MatchString(command) {
		reason = w.walk(command, g.newFolders(c.cwd).later(at), 0, false, false)
	}
	if reason != "" {
		return reason
	}
	if w.byBranch && w.moved {
		return generalWhere
	}
	// What the parser cannot see (interpreters, odd quoting) is caught in
	// the raw text. The text of a commit or a PR is data, so beside one of
	// those only the other commands are read, one by one.
	if w.late || !w.pushed && !w.message && strings.Contains(command, "push") && rawPush.MatchString(command) {
		return "this command contains 'git push' outside a recognised " + g.Git.Push.Branches + " push. Rephrase as a single plain command."
	}
	return ""
}

// refusedText is the reason of the first text rule that matches one of texts.
func (g *Guard) refusedText(c call, texts ...string) string {
	for _, t := range *g.Text {
		if _, found := t.Match.any(texts); found && g.applies(t.Who, c) {
			return t.Reason
		}
	}
	return ""
}

func (g *Guard) applies(who string, c call) bool {
	switch who {
	case "main":
		return !c.agent()
	case "agents":
		return c.agent()
	case "read_only":
		return (*g.Roles)[c.who].ReadOnly
	}
	return true
}

// carriesMessage says that a command takes the text of a commit, a tag or a PR.
func carriesMessage(toks []string) bool {
	if len(toks) == 0 {
		return false
	}
	switch path.Base(toks[0]) {
	case "git":
		return slices.Contains([]string{"commit", "tag", "notes"}, parseGit(toks).sub)
	case "gh":
		return len(toks) > 2 && toks[1] == "pr" && slices.Contains([]string{"create", "edit", "comment"}, toks[2])
	}
	return false
}

// walker checks one command and what it nests.
type walker struct {
	*Guard
	call
	docs            []*heredoc
	pushed          bool                // an allowed push was seen
	message         bool                // the text of a commit or a PR was
	late            bool                // a push in a text no parser read: reported last
	inert           bool                // general rules: nothing in the command runs what a search prints
	byBranch, moved bool                // a push went by the branch of its folder; a command may leave that branch
	built           map[string]string   // where the command puts a guarded program
	aliases, fresh  map[string][]string // the texts of the shortcuts the command itself made, on earlier lines and on this one
	funcs           map[string]handsOn  // the functions of the command that run their words
	ownShell        bool                // a shell without the owner's shortcuts reads this
	replaced        bool                // the owner's shell reads a shortcut in the place of these words
	expanding       map[string]bool     // the shortcuts whose text is being read
	literal         map[string]bool     // words seen so far: no shell reads a list in braces in them
}

// nested is a command inside another one, which reads what it prints.
// printing: it only prints the text of a commit or a PR.
type nested struct {
	command  string
	at       *folders
	printing bool
}

// walk checks a command. fed: another command reads what it prints.
func (w *walker) walk(command string, at *folders, depth int, printing, fed bool) string {
	if depth > maxNesting {
		return "nested shell too deep to verify."
	}
	code, hidden := splitHeredocs(command, &w.docs)
	if hidden != "" {
		return hidden
	}
	segs, ok := segments(code)
	if !ok {
		return "a quote or a substitution that does not end hides what follows it. Close it, or split the command."
	}
	if definesFunc.MatchString(code) {
		w.noteFuncs(segs)
	}
	if depth > 0 {
		w.readOn() // an eval, or a substitution: read when it runs
	}
	var inner []nested
	fl := flow{at: at}
	for i := 0; i < len(segs); i++ {
		seg := segs[i]
		if i > 0 && seg.line != segs[i-1].line {
			w.readOn()
		}
		if seg.group {
			return "zsh reads a ( in the place of a name, or inside one, as a choice of names, so which one it is cannot be read. Write the names out."
		}
		var docs []*heredoc
		for _, m := range marker.FindAllStringSubmatch(strings.Join(words(seg.toks), " "), -1) {
			if n, err := strconv.Atoi(m[1]); err == nil && n < len(w.docs) {
				docs = append(docs, w.docs[n])
			}
		}
		seg.fed = seg.fed || fed
		before := fl.enter(seg, i) // the shell runs a substitution before the command it is a word of
		message := false
		typed := at.clone()
		reason, short, sure := w.expand(seg, at, depth, printing)
		if reason == "" {
			if !short {
				typed = at
			}
			w.replaced = short && sure
			message, reason = w.step(seg, docs, typed, depth, printing)
			if short && !sure { // which of the two ran is the shell's to say
				at.merge(typed)
			}
		}
		if reason != "" {
			return reason
		}
		var subs []string
		for _, t := range seg.toks {
			subs = append(subs, t.subs...)
		}
		for _, d := range docs {
			if !d.quoted {
				subs = append(subs, substitutions(d.text)...)
			}
		}
		for _, s := range subs {
			here := at.child() // what the command set, in the folder it started in
			here.cwd, here.old, here.seen, here.start, here.lost = before.cwd, before.old, slices.Clone(before.seen), before.start, before.lost
			here.dirs, here.stuck = slices.Clone(before.dirs), slices.Clone(before.stuck)
			inner = append(inner, nested{s, here, printing || message})
		}
		if again := fl.leave(seg, before); again >= 0 {
			i = again - 1
		}
	}
	fl.finish()
	for _, n := range inner {
		if r := w.walk(n.command, n.at, depth+1, n.printing, !n.printing); r != "" {
			return r
		}
	}
	return ""
}

// step asks one simple command in every world it may run in, and leaves the
// shell holding what any of them left. message says that it takes the text
// of a commit or a PR.
func (w *walker) step(seg segment, docs []*heredoc, at *folders, depth int, printing bool) (message bool, reason string) {
	var after *folders
	replaced := w.replaced
	for _, one := range at.worlds(usedNames(seg, docs)) {
		w.replaced = replaced
		m, r := w.stepIn(seg, docs, one, depth, printing)
		if r != "" {
			return false, r
		}
		if message = message || m; after == nil {
			after = one
		} else {
			after.merge(one)
		}
	}
	at.set(after)
	return message, ""
}

// stepIn checks one simple command in one world: at holds one folder, and one
// value for each name.
func (w *walker) stepIn(seg segment, docs []*heredoc, at *folders, depth int, printing bool) (message bool, reason string) {
	readOnly, fed := w.applies("read_only", w.call), seg.fed
	replaced := w.replaced // of these words only: what they nest is a command of its own
	w.replaced = false
	w.noteLiteral(seg.toks)
	typed, redirects := takeRedirects(seg.toks)
	filled, changed := fillWords(seg.toks, at.vars)
	if readOnly && slices.ContainsFunc(redirects, redirect.toFile) {
		return false, "reviewers may not redirect output to files."
	}
	hidden := unwrap(typed).toks
	// A name put together from variables counts as if it was typed, and so
	// does one that a $'...' spells.
	if r := w.refusedText(w.call, strings.Join(words(filled), " ")); r != "" {
		return false, r
	}
	if changed {
		typed, redirects = takeRedirects(filled)
	}
	u := unwrap(typed)
	// wrapped: a word stands before the command. One of the two shells may
	// not have it (command cd, noglob, local), so what it sets may not be set.
	wrapped := false
	if first := slices.IndexFunc(typed, func(t string) bool { _, set := assigned(t); return !set }); first >= 0 {
		_, wrapped = wrapperWords[typed[first]]
	}
	if len(hidden) > 0 && strings.HasPrefix(hidden[0], "$") {
		beside := slices.Concat(hidden[1:], u.toks[min(1, len(u.toks)):])
		if slices.ContainsFunc(beside, func(t string) bool { return slices.Contains(*w.HiddenVerbs, t) }) {
			return false, "the program is in a variable, next to a guarded verb. Write its name out."
		}
	}
	u, scratch := w.projectWrappers(u, false)
	if u.lost {
		if i := slices.IndexFunc(u.toks, func(t string) bool { return w.program(path.Base(t)) }); i > 0 {
			u.values, u.toks = append(u.values, u.toks[:i]...), u.toks[i:]
		}
	}
	toks, assigns := u.toks, u.assigns
	if u.reads && w.unsaid(u.toks) {
		return false, fill(handedReason, "{cmd}", path.Base(u.toks[0]))
	}
	if len(u.chdir) > 0 {
		assigns = slices.Clone(assigns)
		for i := range assigns { // the shell filled it in before env went there
			assigns[i].value = inFolderOf(at, assigns[i].value)
		}
		at = at.child()
		for _, dir := range u.chdir {
			at.cd("cd", []string{dir})
		}
		if r := w.refusedText(w.call, at.all()...); r != "" {
			return false, r
		}
	}
	name := ""
	if len(toks) > 0 {
		name = path.Base(toks[0])
	}
	if name == "source" || name == "." || name == "eval" && slices.ContainsFunc(toks[1:], unknown) {
		w.ownShell = false // what it reads may make the owner's shortcuts
	}
	if w.locked != "" && !replaced && !w.plainLook(toks, assigns, wrapped) {
		return false, w.locked
	}
	if exports[name] {
		for _, t := range toks[1:] {
			if a, ok := assigned(t); ok {
				assigns = append(assigns, a)
			}
		}
		before := at.clone()
		at.remember(assigns)
		if name == "local" || wrapped { // bash has no local outside a function
			at.merge(before)
		}
	}
	at.defaults(seg.toks)
	if setsVars[name] { // to a value that is not followed
		for _, t := range toks[1:] {
			if t == "in" && (name == "for" || name == "select" || name == "foreach") {
				break // for A B in ...: each of them
			}
			if name == "printf" { // only behind -v, so the old value may stay
				at.loosen(t)
			} else {
				at.forget(t)
			}
		}
		if name == "for" && len(toks) > 3 && toks[2] == "in" && len(toks)-3 <= maxValues && !slices.ContainsFunc(toks[3:], unknownFolder) {
			at.vals[toks[1]] = slices.Clone(toks[3:]) // each of them is asked
		}
	}
	if !setsVars[name] && !outside[name] {
		at.touched(name, toks[min(1, len(toks)):])
	}
	if slices.ContainsFunc(assigns, func(a assign) bool { return gitDirVars[a.name] }) {
		return false, hiddenRepo
	}
	if r := w.secretsAside(u, seg, redirects, at.vars, u.reads || fed); r != "" {
		return false, r
	}
	if name == "alias" {
		w.noteAlias(toks[1:])
	}
	if name == "trap" { // its first word is code, run when the shell ends or is signalled
		if i := slices.IndexFunc(toks[1:], func(t string) bool { return !strings.HasPrefix(t, "-") }); i >= 0 {
			if r := w.walk(toks[1+i], at.child(), depth+1, false, fed); r != "" {
				return false, r
			}
		}
	}
	// A word this guard does not know may run what follows it (arch, flock,
	// a function body): a destructive git or a cd at any word counts as if
	// the command began there.
	for i := 1; i < len(toks); i++ {
		switch base := path.Base(strings.TrimPrefix(toks[i], "=")); {
		case toks[i] == "cd" || toks[i] == "chdir" || toks[i] == "pushd":
			if i+1 < len(toks) { // it may be a word of something else
				stayed := at.clone()
				at.unsure = at.unsure || slices.ContainsFunc(seg.toks, func(t token) bool { return at.twice(t.text) })
				at.cd(toks[i], toks[i+1:i+2])
				at.merge(stayed)
			}
		case base == "git":
			if g := parseGit(toks[i:]); w.destroys(g) {
				if r := w.git(append([]string{base}, toks[i+1:]...), at, false); r != "" {
					return false, r
				}
			}
		case readers[name]: // its words are data: grep -rn eval src
		case toks[i] == "eval":
			if r := w.walk(strings.Join(toks[i+1:], " "), at, depth+1, false, fed); r != "" {
				return false, r
			}
		case shells[base]:
			if command, inline := shellCall(toks[i:]); inline {
				if r := w.shellText(toks[i:], command, at, depth+1, fed); r != "" {
					return false, r
				}
			}
		}
	}
	if u.reads || name == "done" || fed {
		if r := w.secretList(docs, at.vars); r != "" {
			return false, r
		}
	}
	for _, file := range u.writes {
		redirects = append(redirects, redirect{">", file})
	}
	if readOnly && slices.ContainsFunc(redirects, redirect.toFile) {
		return false, "reviewers may not redirect output to files."
	}
	if w.agent() && !readOnly { // a read-only role writes nothing at all
		if r := w.shellWrites(name, toks, redirects, at); r != "" {
			return false, r
		}
	}
	if r := w.approvals(name, toks, redirects, docs, at, fed); r != "" {
		return false, r
	}
	message = carriesMessage(toks)
	w.moved = w.moved || movesBranch(toks, redirects)
	searches := w.inert && depth == 0 && (grepWords[name] || name == "rg") // its pattern is data
	w.message = w.message || message || searches
	if name == "git" && parseGit(toks).sub == "push" {
		w.pushed = true
		return false, w.git(toks, at, readOnly)
	}
	if !message && !searches && !(printing && !seg.fed && (name == "cat" || name == "echo" || name == "printf")) {
		w.late = w.late || pushes(seg.toks, docs)
	}
	switch name {
	case "":
		before := at.clone()
		at.remember(assigns)
		if wrapped {
			at.merge(before)
		}
		return false, ""
	case "cd", "chdir", "pushd", "popd":
		to := toks[1:]
		if slices.ContainsFunc(assigns, func(a assign) bool { return cdNames[a.name] }) {
			to = []string{unknownDir} // with a HOME or CDPATH of its own only the shell knows where to
		}
		at.unsure = at.unsure || slices.ContainsFunc(seg.toks, func(t token) bool { return at.twice(t.text) })
		stayed := at.clone()
		at.cd(name, to)
		if wrapped || name == "chdir" { // bash has no chdir
			at.merge(stayed)
		}
		return false, w.refusedText(w.call, at.all()...)
	}
	if seg.code && len(toks) > 0 { // what is piped into a shell is code, whatever program prints it
		texts := input(docs, nil)
		for i := range toks {
			if i == 0 || echoes[path.Base(toks[i])] { // watch echo ... prints what stands behind the echo
				texts = append(texts, strings.NewReplacer(`\n`, "\n", `\t`, " ").Replace(strings.Join(toks[i+1:], " ")))
			}
		}
		for _, text := range texts {
			if r := w.walk(text, at.child(), depth+1, false, false); r != "" {
				return false, r
			}
		}
	}
	if slices.ContainsFunc(toks, func(t string) bool { return shells[path.Base(t)] }) || slices.ContainsFunc(seg.toks, runsShell) { // what a shell reads is code
		var read []string
		for _, d := range docs {
			if read = append(read, d.text); !d.quoted {
				read[len(read)-1] = inFolderOf(at, d.text)
			}
		}
		for _, text := range append(read, input(nil, redirects)...) {
			if r := w.walk(text, at.child(), depth+1, false, fed); r != "" {
				return false, r
			}
		}
	}
	if shells[name] {
		if command, inline := shellCall(toks); inline {
			if r := w.shellText(toks, command, at, depth+1, fed); r != "" {
				return false, r
			}
			return false, w.secrets(slices.DeleteFunc(slices.Clone(toks), func(t string) bool { return t == command }), false, at.vars)
		}
	}
	if name == "eval" {
		return false, w.walk(strings.Join(toks[1:], " "), at, depth+1, false, fed)
	}
	if readOnly && !replaced && !slices.Contains(*w.ReadOnly, name) {
		return false, "reviewers are read-only; '" + name + "' is not on the read-only list."
	}
	for _, check := range []func() string{
		func() string { return w.commands(toks, assigns, at, true) },
		func() string { return w.readOnlyArgs(toks, readOnly) },
		func() string { return w.secrets(w.sparing(toks, redirects, fed), fed, at.vars) },
		func() string { return w.commands(toks, assigns, at, false) },
		func() string { return w.search(toks, at) },
		func() string { return w.clis(toks, at.cwd, scratch) },
		func() string { return w.git(toks, at, readOnly) },
		func() string { return w.gh(toks) },
		func() string { return w.behind(toks, assigns, at, scratch, fed, depth) },
	} {
		if r := check(); r != "" {
			return false, r
		}
	}
	return message, ""
}

// projectWrappers takes the wrappers of the project off a command.
func (w *walker) projectWrappers(u unwrapped, scratch bool) (unwrapped, bool) {
	for len(u.toks) > 0 {
		i := slices.IndexFunc(*w.Wrappers, func(x Wrapper) bool { return x.Name == path.Base(u.toks[0]) })
		if i < 0 {
			break
		}
		wrap := (*w.Wrappers)[i]
		scratch = scratch || wrap.Scratch
		own := min(1+wrap.Skip, len(u.toks))
		u.values = append(u.values, u.toks[1:own]...)
		u = u.then(u.toks[own:])
	}
	return u, scratch
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,39}$`)

// Program names the first program of a command and nothing else of it, for a
// log line; "?" when it is not a plain name.
func Program(command string) string {
	var docs []*heredoc
	if code, hidden := splitHeredocs(command, &docs); hidden == "" {
		segs, _ := segments(code)
		for _, seg := range segs {
			toks, _ := takeRedirects(seg.toks)
			if u := unwrap(toks); len(u.toks) > 0 && !u.lost && plainName.MatchString(path.Base(u.toks[0])) {
				return path.Base(u.toks[0])
			}
			break
		}
	}
	return "?"
}

var endsInPWD = regexp.MustCompile(`\$PWD$`)

const handedReason = "xargs hands '{cmd}' words that cannot be read here. Write the command out."

// unsaid: a guarded program behind xargs lacks the word that says what it does.
func (w *walker) unsaid(toks []string) bool {
	if len(toks) == 0 {
		return false
	}
	name := path.Base(toks[0])
	if name == "git" {
		return parseGit(toks).sub == ""
	}
	return len(toks) == 1 && (name == "gh" || slices.ContainsFunc(*w.CLIs, func(c CLI) bool { return w.agent() && c.Name == name }) ||
		slices.ContainsFunc(*w.Commands, func(c Rule) bool { return c.Who != "read_only" && slices.Contains(c.Run, name) }))
}

// inFolderOf writes out $PWD where the shell reads it before another program
// changes the folder.
func inFolderOf(at *folders, text string) string {
	if unknownFolder(at.cwd) {
		return text
	}
	return strings.NewReplacer("${PWD}", at.cwd, "$PWD/", at.cwd+"/", "$PWD ", at.cwd+" ").Replace(endsInPWD.ReplaceAllLiteralString(text, at.cwd))
}

// input is what a command reads from heredocs and here-strings.
func input(docs []*heredoc, redirects []redirect) (out []string) {
	for _, d := range docs {
		out = append(out, d.text)
	}
	for _, r := range redirects {
		if r.op == "<<<" {
			out = append(out, r.target)
		}
	}
	return out
}

var (
	exports    = set("export", "declare", "typeset", "readonly", "local")
	setsVars   = set("for", "select", "foreach", "read", "unset", "mapfile", "readarray", "getopts", "printf")
	gitDirVars = set("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR")
	stream     = regexp.MustCompile(`^([0-9]+-?|-)$`)
)

const hiddenRepo = "git with --git-dir, --work-tree or GIT_DIR hides which repository it changes. Use: git -C <repo>"

// toFile says that a redirect writes a file other than /dev/null.
func (r redirect) toFile() bool {
	return strings.Contains(r.op, ">") && r.target != "/dev/null" && !(strings.HasPrefix(r.op, ">&") && stream.MatchString(r.target))
}

// pushes looks for a push in the words of a command and in what it reads
// from a heredoc.
func pushes(seg []token, docs []*heredoc) bool {
	text := strings.Join(words(seg), " ")
	for _, d := range docs {
		text += "\n" + d.text
	}
	return strings.Contains(text, "push") && rawPush.MatchString(text)
}

var plainPrograms = set("git", "gh", "eval", "rm", "mv", "cp", "tee", "ln", "install", "sed")

// program says that some rule looks at this program.
func (w *walker) program(name string) bool {
	return plainPrograms[name] || shells[name] ||
		slices.ContainsFunc(*w.Wrappers, func(x Wrapper) bool { return x.Name == name }) ||
		slices.ContainsFunc(*w.CLIs, func(c CLI) bool { return c.Name == name }) ||
		slices.ContainsFunc(*w.Commands, func(c Rule) bool { return c.Who != "read_only" && slices.Contains(c.Run, name) })
}

// commands runs the project's own rules in their order; the ones for
// read-only roles are a pass of their own.
func (w *walker) commands(toks []string, assigns []assign, at *folders, readOnly bool) string {
	dir, inDir := at.cwd, toks
	if path.Base(toks[0]) == "go" && len(toks) > 2 && toks[1] == "-C" {
		dir, inDir = at.resolve(toks[2], at.cwd), slices.Concat(toks[:1], toks[3:])
	}
	dirs := append([]string{dir}, at.dirs[1:]...)
	if path.Base(toks[0]) == "make" { // -C is a way into a checkout, and none out of it
		dir, inDir = makeFolder(toks, at, at.cwd)
		dirs = append(dirs, dir)
	}
	var checkouts []string
	for _, d := range dirs {
		checkouts = append(checkouts, w.checkout(d))
	}
	// Where it runs if a cd before it failed: asked of the rules that keep a
	// program out of a checkout, as of the verbs that destroy.
	var stuck, stuckDirs []string
	for _, from := range at.stuck {
		switch {
		case len(inDir) != len(toks) && path.Base(toks[0]) == "go":
			from = at.resolve(toks[2], from)
		case path.Base(toks[0]) == "make":
			from, _ = makeFolder(toks, at, from)
		}
		if c := w.checkout(from); c != "" && !slices.Contains(checkouts, c) {
			stuck, stuckDirs = append(stuck, c), append(stuckDirs, from)
		}
	}
	// A folder only the shell knows counts as the checkout a rule keeps.
	hidden := at.lost || slices.ContainsFunc(dirs, at.hidden)
	for _, c := range *w.Commands {
		if (c.Who == "read_only") != readOnly {
			continue
		}
		asked := [][]string{toks}
		if len(c.Checkout) > 0 {
			asked[0] = inDir
			if len(inDir) != len(toks) { // -WC run: the word after may be a target, not a folder
				asked = append(asked, toks)
			}
		}
		in := checkouts
		if hidden && len(c.Checkout) > 0 {
			in = append(slices.Clone(in), strings.Replace(c.Checkout[0], "*", (*w.Checkouts)[0], 1))
		}
		for _, checkout := range in {
			for _, t := range asked {
				if r := w.rule(c, t, checkout); r != "" && (c.DirVar == "" || !w.inWorktree(c.DirVar, assigns, at)) {
					return r
				}
			}
		}
		for n, checkout := range stuck {
			if len(c.Checkout) > 0 && c.DirVar == "" && w.rule(c, inDir, checkout) != "" {
				return maybeStuck(strings.Join(inDir[:min(2, len(inDir))], " "), checkout, stuckDirs[n])
			}
		}
	}
	return ""
}

var makeDir = regexp.MustCompile(`(?s)^(?:-[A-Za-z]*?C|--directory(?:=|$))(.*)$`)

// makeFolder is where make runs, and its words without the -C that says so.
func makeFolder(toks []string, at *folders, from string) (dir string, rest []string) {
	dir, rest = from, toks[:1:1]
	for i := 1; i < len(toks); i++ {
		m := makeDir.FindStringSubmatch(toks[i])
		if m == nil {
			rest = append(rest, toks[i])
			continue
		}
		if i++; m[1] != "" {
			i--
		} else if i < len(toks) {
			m[1] = toks[i]
		}
		dir = at.resolve(m[1], dir)
	}
	return dir, rest
}

func (w *walker) inWorktree(name string, assigns []assign, at *folders) bool {
	dir := ""
	for _, a := range assigns {
		if a.name == name {
			dir = a.value
		}
	}
	if dir == "" || at.lost {
		return false
	}
	for _, in := range at.dirs { // in every folder the shell may be in, and never by a value nobody can read
		if p := at.resolve(dir, in); unknown(p) || !under(p, w.worktrees()) {
			return false
		}
	}
	return true
}

func plainWords(args []string) (n int) {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			n++
		}
	}
	return n
}

// rule returns the filled reason when every condition of a rule but
// dir_var holds.
func (w *walker) rule(c Rule, toks []string, checkout string) string {
	name, args := path.Base(toks[0]), toks[1:]
	arg1 := ""
	if len(args) > 0 {
		arg1 = args[0]
	}
	if !w.applies(c.Who, w.call) ||
		len(c.Run) > 0 && !slices.Contains(c.Run, name) || slices.Contains(c.NotRun, name) ||
		c.Path.set() && !c.Path.match(toks[0]) ||
		len(c.Checkout) > 0 && (checkout == "" || !slices.Contains(c.Checkout, checkout) && !slices.Contains(c.Checkout, "*")) ||
		c.Arg1.set() && (len(args) == 0 || !c.Arg1.match(arg1)) ||
		c.Arg1Not.set() && len(args) > 0 && c.Arg1Not.match(arg1) {
		return ""
	}
	if _, ok := c.NoArg.any(args); ok || c.MinWords > 0 && plainWords(args) < c.MinWords || c.Bare && plainWords(args) > 0 {
		return ""
	}
	arg := ""
	if c.Arg.set() {
		i := slices.IndexFunc(args, func(a string) bool { return c.Arg.match(a) && !c.ArgExcept.match(a) })
		if i < 0 {
			return ""
		}
		arg = args[i]
	}
	if c.Object.set() {
		if _, ok := c.Object.any(dockerObjects(args)); !ok {
			return ""
		}
	}
	return fill(c.Reason, "{cmd}", name, "{arg}", arg, "{args}", strings.Join(args, " "), "{checkout}", checkout)
}

var (
	dockerExecValue = regexp.MustCompile(`^(-[A-Za-z]*[euw]|--(env|user|workdir|env-file|detach-keys))$`)
	dockerNamed     = regexp.MustCompile(`^--(net|network|volumes-from|link)$`)
)

// dockerObjects are the words of a docker call that name a container, a
// network or a volume, not what runs inside one.
func dockerObjects(args []string) (out []string) {
	if len(args) > 0 && args[0] == "container" {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	switch args[0] {
	case "exec":
		i := 1
		for i < len(args) && strings.HasPrefix(args[i], "-") {
			if dockerExecValue.MatchString(args[i]) {
				i++
			}
			i++
		}
		return args[:min(i+1, len(args))]
	case "run", "create":
		for i, a := range args[1:] {
			if dockerNamed.MatchString(args[i]) || strings.HasPrefix(a, "--") {
				out = append(out, a)
			}
		}
		return out
	}
	return args
}

// readOnlyArgs refuses the options that turn a reading program into one that
// writes or starts another.
func (w *walker) readOnlyArgs(toks []string, readOnly bool) string {
	name := path.Base(toks[0])
	if p, ok := (*w.ReadOnlyArgs)[name]; ok && readOnly {
		if arg, found := p.any(toks[1:]); found {
			return "reviewers may not use '" + arg + "' with " + name + ": it writes a file or starts a program."
		}
	}
	return ""
}

// clis lets agents run the listed verbs of a guarded program, under any
// name it goes by. A scratch wrapper gives an environment of its own, so
// what is built and run there is free.
func (w *walker) clis(toks []string, cwd string, scratch bool) string {
	if !w.agent() {
		return ""
	}
	for _, c := range *w.CLIs {
		t := toks
		if c.Package != "" {
			w.noteBuild(c, toks, cwd)
			if args, ok := w.isBuild(c, toks, cwd); ok && !scratch {
				t = append([]string{c.Name}, args...)
			}
		}
		name := path.Base(t[0])
		if (name == c.Name || c.Names.match(name)) && !c.allows(t[1:]) {
			return fill(c.Reason, "{verb}", strings.Join(t[1:min(3, len(t))], " "))
		}
	}
	return ""
}

func (c CLI) allows(args []string) bool {
	for _, v := range c.Allow {
		for _, verb := range v.Verbs {
			f := strings.Fields(verb)
			if len(args) < len(f) || !slices.Equal(args[:len(f)], f) {
				continue
			}
			rest := args[len(f):]
			_, refused := v.NotArg.any(rest)
			if !refused && (len(rest) == 0 || !v.NotArg1.match(rest[0])) && (v.Needs == "" || slices.Contains(rest, v.Needs)) {
				return true
			}
		}
	}
	return false
}

func (c CLI) isPackage(arg string) bool {
	arg = strings.TrimSuffix(arg, "/")
	return arg == c.Package || strings.HasSuffix(arg, "/"+c.Package)
}

func (w *walker) noteBuild(c CLI, toks []string, cwd string) {
	if path.Base(toks[0]) != "go" || !slices.Contains(toks[1:min(4, len(toks))], "build") || !slices.ContainsFunc(toks, c.isPackage) {
		return
	}
	for i := 1; i+1 < len(toks); i++ {
		if toks[i] == "-o" {
			w.built[w.resolve(toks[i+1], cwd)] = c.Name
		}
	}
}

// isBuild returns the arguments when toks run the program by `go run` or
// through a binary of another name. It stops the shortcut, not a
// determined process.
func (w *walker) isBuild(c CLI, toks []string, cwd string) ([]string, bool) {
	if path.Base(toks[0]) == "go" {
		i := slices.Index(toks[1:min(4, len(toks))], "run")
		if i < 0 {
			return nil, false
		}
		rest := toks[i+2:]
		for j, a := range rest {
			if c.isPackage(a) || strings.HasSuffix(a, c.Package+"/main.go") || (a == "." || a == "./") && c.isPackage(cwd) {
				return rest[j+1:], true
			}
		}
		return nil, false
	}
	if !strings.Contains(toks[0], "/") {
		return nil, false
	}
	file := w.resolve(toks[0], cwd)
	if w.built[file] == c.Name || hasModule(file, c.Module) {
		return toks[1:], true
	}
	return nil, false
}

// hasModule looks for the main package's path in a Go binary's build info.
func hasModule(file, module string) bool {
	fi, err := os.Stat(file)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= minBinary {
		return false
	}
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := syscall.Mmap(int(f.Fd()), 0, int(fi.Size()), syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return false
	}
	defer syscall.Munmap(b)
	return bytes.Contains(b, []byte("path\t"+module+"\n"))
}

type gitCall struct {
	dirs, config []string
	redirect     bool
	elsewhere    bool   // --git-dir or --work-tree
	unknown      string // an option before the subcommand that this guard does not know
	sub          string
	args         []string
}

var (
	gitPlain = set("--no-pager", "-P", "--bare", "-p", "--paginate", "--no-optional-locks", "--no-replace-objects",
		"--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-lazy-fetch")
	gitAsks = set("-h", "--help", "-v", "--version", "--exec-path", "--html-path", "--man-path", "--info-path")
)

func parseGit(toks []string) (g gitCall) {
	i := 1
loop:
	for ; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t == "-C" && i+1 < len(toks):
			i++
			g.dirs = append(g.dirs, toks[i])
		case t == "-c" && i+1 < len(toks):
			i++
			g.config = append(g.config, toks[i])
		case gitPlain[t]:
			g.redirect = true
		case strings.HasPrefix(t, "--git-dir") || strings.HasPrefix(t, "--work-tree"):
			g.redirect, g.elsewhere = true, true
			if !strings.Contains(t, "=") {
				i++
			}
		case strings.HasPrefix(t, "-") && !gitAsks[t]:
			g.redirect, g.unknown = true, t
		default:
			break loop
		}
	}
	if i < len(toks) {
		g.sub, g.args = toks[i], toks[i+1:]
	}
	return g
}

// stuckIn finds a main checkout the shell is still in, and where, if a cd
// before here failed. into are the folders the command itself goes on to.
func (w *walker) stuckIn(at *folders, into ...string) (checkout, dir string) {
	from := at.stuck
	if slices.ContainsFunc(into, func(d string) bool { return strings.Contains(at.resolve(d, at.cwd), tempName) }) {
		from = union(from, at.dirs)
		into = slices.DeleteFunc(slices.Clone(into), func(d string) bool { return strings.Contains(at.resolve(d, at.cwd), tempName) })
	}
	for _, dir = range from {
		for _, d := range into {
			dir = at.resolve(d, dir)
		}
		if c := w.checkout(dir); c != "" {
			return c, dir
		}
	}
	return "", ""
}

const stuckReason = "'{cmd}' runs in the main checkout of {checkout} ({arg}) if the cd before it fails, and nothing here says that it worked. " +
	"Write `cd <folder> && ...` up to this command, or `git -C <folder> ...`; `set -e` does not stop every shell."

func maybeStuck(what, checkout, dir string) string {
	return fill(stuckReason, "{cmd}", what, "{checkout}", checkout, "{arg}", dir)
}

// rulesOut says that a rule keeps a git call out of a checkout.
func (w *walker) rulesOut(call []string, checkout string) bool {
	return slices.ContainsFunc(w.Git.Rules, func(c Rule) bool { return len(c.Checkout) > 0 && w.rule(c, call, checkout) != "" })
}

// destroys says that a git call is one the rules keep out of a main checkout.
func (w *walker) destroys(g gitCall) bool {
	return len(*w.Checkouts) > 0 && w.rulesOut(append([]string{g.sub}, g.args...), (*w.Checkouts)[0])
}

func (w *walker) git(toks []string, at *folders, readOnly bool) string {
	if path.Base(toks[0]) != "git" {
		return ""
	}
	g := parseGit(toks)
	read := slices.Contains(w.Git.Read, g.sub)
	if readOnly && !read {
		return "reviewers may not run 'git " + g.sub + "'."
	}
	// Where it runs; for what is destructive, wherever the command has been.
	var targets, checkouts []string
	for _, dir := range at.all() {
		for _, d := range g.dirs {
			dir = at.resolve(d, dir)
		}
		targets, checkouts = append(targets, dir), append(checkouts, w.checkout(dir))
	}
	checkout := checkouts[0]
	if slices.ContainsFunc(g.config, aliasConfig.MatchString) || g.sub == "config" && slices.ContainsFunc(g.args, aliasConfig.MatchString) {
		return "git aliases are not allowed; they hide the real subcommand from this guard."
	}
	if g.sub == "push" {
		return w.push(g, at)
	}
	if g.unknown != "" {
		return "git option '" + g.unknown + "' before the subcommand is not known to this guard, so it cannot tell what runs."
	}
	if g.elsewhere && !w.general {
		return hiddenRepo
	}
	if w.agent() && !w.general {
		shared := targets[:1:1]
		for _, dir := range at.stuck { // and where it writes if a cd before it failed
			for _, d := range g.dirs {
				dir = at.resolve(d, dir)
			}
			shared = append(shared, dir)
		}
		for _, dir := range shared {
			if r := w.sharedConfig(g, dir); r != "" {
				return r
			}
		}
	}
	if g.sub == "branch" && !w.general && slices.ContainsFunc(g.args, deletesRef.MatchString) {
		names := slices.DeleteFunc(slices.Clone(g.args), func(a string) bool { return strings.HasPrefix(a, "-") })
		if w.agent() || len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return !w.Git.Push.Branch.match(n) }) {
			return "branch deletion is limited to " + w.Git.Push.Branches + " branches, by the orchestrator."
		}
	}
	call := append([]string{g.sub}, g.args...)
	for _, c := range w.Git.Rules {
		if r := w.rule(c, call, checkout); r != "" && len(c.Checkout) == 0 {
			return r
		}
	}
	if checkout != "" && w.agent() && !read {
		return fmt.Sprintf("subagents may not run 'git %s' in the main checkout of %s. Work in your worktree under %s/.", g.sub, checkout, *w.Worktrees)
	}
	for _, c := range w.Git.Rules {
		if len(c.Checkout) == 0 {
			continue
		}
		if at.lost && w.rule(c, call, (*w.Checkouts)[0]) != "" {
			return "too many folder changes before a destructive git command to follow. Split it."
		}
		for _, name := range checkouts {
			if r := w.rule(c, call, name); r != "" {
				return r
			}
		}
		if (at.unsure || slices.ContainsFunc(targets, unknownFolder)) && w.rule(c, call, (*w.Checkouts)[0]) != "" {
			return "'git " + g.sub + "' can destroy uncommitted work, and only the shell knows in which folder it runs. Write the folder out."
		}
	}
	if checkout, dir := w.stuckIn(at, g.dirs...); checkout != "" && (w.agent() && !read || w.rulesOut(call, checkout)) {
		return maybeStuck("git "+g.sub, checkout, dir)
	}
	if w.agent() && !read && at.hidden(targets[0]) {
		return "subagents may not run 'git " + g.sub + "' where only the shell knows the folder. Write the folder out."
	}
	return ""
}

var (
	remoteWrite = regexp.MustCompile(`^(add|rename|rm|remove|set-(head|branches|url)|prune|update)$`)
	configRead  = regexp.MustCompile(`^(--get(-.*)?|--list|-l)$`)
	configScope = regexp.MustCompile(`^(--(global|local|system|worktree|bool|int|path|null|includes|show-origin|show-scope|type=.*)|-z)$`)
	branchForce = regexp.MustCompile(`^(-[A-Za-z]*[fMC][A-Za-z]*|--force)$`)
)

// readsConfig: --get, --list, get, list, or a name alone (git config user.name).
func readsConfig(args []string) bool {
	if len(args) > 0 && (args[0] == "get" || args[0] == "list") || slices.ContainsFunc(args, configRead.MatchString) {
		return true
	}
	named := slices.DeleteFunc(slices.Clone(args), configScope.MatchString)
	return len(named) == 1 && !strings.HasPrefix(args[len(args)-1], "-")
}

// sharedConfig keeps an agent from changing what its worktree shares with
// the main checkout and every other one. A repository outside the project is
// its own.
func (w *walker) sharedConfig(g gitCall, target string) string {
	if !under(target, w.Root) && !slices.Contains(g.args, "--global") && !slices.Contains(g.args, "--system") {
		return ""
	}
	switch {
	case g.sub == "remote" && slices.ContainsFunc(g.args, remoteWrite.MatchString):
		return "subagents may only read remotes (git remote -v|show|get-url): a worktree shares them with the main checkout."
	case g.sub == "config" && !readsConfig(g.args):
		return "subagents may only read git config (--get, --list): a worktree shares it with the main checkout."
	case g.sub == "branch" && slices.ContainsFunc(g.args, branchForce.MatchString):
		return "subagents may not move a branch by force (git branch -f, -M, -C): every worktree shares the branches."
	}
	return ""
}

func (w *walker) push(g gitCall, at *folders) string {
	if w.general {
		return w.generalPush(g, at)
	}
	p := w.Git.Push
	form := "git -C <repo> push [-u] " + p.Remote + " " + strings.TrimSuffix(p.Branches, "*") + "<name>"
	var bad, pos []string
	for _, a := range g.args {
		switch {
		case !strings.HasPrefix(a, "-"):
			pos = append(pos, a)
		case !slices.Contains(p.Flags, a):
			bad = append(bad, a)
		}
	}
	switch {
	case w.agent():
		return "subagents never push. Hand back; the orchestrator pushes item branches."
	case !p.Branch.set():
		return "this project allows no push."
	case len(g.config) > 0 || g.redirect:
		return "git push with -c/--git-dir/--work-tree is not allowed. Use: " + form
	case len(bad) > 0:
		return "push flags ['" + strings.Join(bad, "', '") + "'] are not allowed (no force, mirror, all, tags, delete)."
	case len(pos) != 2 || pos[0] != p.Remote:
		return "push needs an explicit remote and refspec: " + form
	}
	src, dst, _ := strings.Cut(pos[1], ":")
	if dst == "" {
		dst = src
	}
	if src != dst || !p.Branch.match(src) {
		return strings.TrimSpace("only " + p.Branches + " branches may be pushed (got '" + pos[1] + "'). " + p.Note)
	}
	if !strings.Contains(pos[1], ":") && steered(g, at.into(g), w.home) {
		return fill(pushSteered, "{arg}", src)
	}
	return ""
}

func (w *walker) gh(toks []string) string {
	if path.Base(toks[0]) != "gh" || w.general {
		return ""
	}
	pair := strings.Join(toks[1:min(3, len(toks))], " ")
	api := len(toks) > 1 && toks[1] == "api"
	if _, denied := w.GH.DenyAPI.any(toks); slices.Contains(w.GH.Deny, pair) || api && denied {
		return w.GH.DenyReason
	}
	if api {
		if w.agent() || slices.ContainsFunc(toks[2:], ghAPIWrite.MatchString) {
			return "gh api is read-only (GET, no fields) and orchestrator-only; a ref update through the API is a deploy."
		}
		return ""
	}
	read := slices.Contains(w.GH.Read, pair)
	if w.agent() && !read {
		return "subagents may only read through gh (got 'gh " + pair + "'). The orchestrator opens PRs."
	}
	if !read && !slices.Contains(w.GH.Main, pair) {
		return "'gh " + pair + "' is outside the gh allowlist (PR create/edit/comment and reads)."
	}
	return ""
}
