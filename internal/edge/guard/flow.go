package guard

// The walk keeps what a command may have done as SETS. The folder of the
// shell and every name hold each value they may have where a command stands;
// "unknown" (a value nobody can read: a $(...), a name the command never set)
// and "" are values like any other. A cd or an assignment replaces the set
// only where it surely ran in this shell. One that may not have run (behind
// && or ||, in a branch, a loop or a block) ADDS to the set, and one in a
// subshell (either side of |, left of &, ( ), $( ), a coproc) leaves the outer
// set alone. What may set a name in a way not read here (print -v, set -A,
// source) adds "unknown" to it, and a cd, pushd or popd in a form not read
// here goes to an unknown folder: neither ever keeps only what was there.
// A command is asked once per folder and per value of the names it uses:
// unknown counts as a main checkout for what destroys or runs code there, and
// as harmless for what only looks. A set over its bound is unknown.
//
// A cd may also fail. Only the && behind it, or `|| exit`, says that it
// worked; behind anything else the folder it left is kept aside (stuck) and
// asked of what destroys or writes. set -e proves nothing: zsh ignores it
// inside an eval that stands before &&, which is how Claude Code runs a
// command.

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

const (
	maxFolders = 64 // the folders one command is followed through
	maxDirs    = 8  // the folders the shell may be in at one command
	maxValues  = 8  // the values one name may hold
	maxWorlds  = 32 // the ways one command is asked
)

// unknownValue stands in a set for a value nobody can read.
const unknownValue = "\x00"

// unknownDir is a folder nobody can read.
const unknownDir = "$?"

// cdNames are the names a cd reads besides its words.
var cdNames = set("HOME", "CDPATH", "OLDPWD", "PWD")

// folders is what the shell may hold where a command stands.
type folders struct {
	g        *Guard
	cwd, old string
	dirs     []string // every folder the shell may be in now, cwd first
	seen     []string // every folder a cd named: what destroys is asked of all
	home     string   // the folder the call began in, whatever a cd does
	pushed   bool     // the one move so far was a pushd: popd goes back
	moves    int      // how many cd, pushd and popd ran, 2 for more
	start    string   // the folder it began in, until a cd surely leaves it or names it
	lost     bool     // more folders than followed
	// stuck: where the shell still stands if a cd before here failed and
	// nothing stopped it. Asked only for what destroys or writes. fell: the
	// same for a cd of this && list, whose next command proves it worked.
	stuck, fell []string
	// vals: every value a name may hold; a name not in it was never set.
	// vars: the one value of each name in the world being asked; a name
	// not in it stays as it is written, which is how unknown reads.
	vals map[string][]string
	vars map[string]string
	// was: every value a name was ever given. unsure: a cd read a name that
	// was given two; kept from the older guard, which trusts no reading of
	// what stands between the two for what destroys.
	was    map[string][]string
	unsure bool
}

func (g *Guard) newFolders(cwd string) *folders {
	return &folders{g: g, cwd: cwd, old: cwd, dirs: []string{cwd}, seen: []string{cwd}, home: cwd, start: cwd,
		vals: map[string][]string{"HOME": {g.home}, "CLAUDE_PROJECT_DIR": {g.Root}},
		vars: map[string]string{"HOME": g.home, "CLAUDE_PROJECT_DIR": g.Root}, was: map[string][]string{}}
}

func (f *folders) clone() *folders {
	c := *f
	c.dirs, c.seen, c.vals, c.vars = slices.Clone(f.dirs), slices.Clone(f.seen), maps.Clone(f.vals), maps.Clone(f.vars)
	c.was = maps.Clone(f.was)
	c.stuck, c.fell = slices.Clone(f.stuck), slices.Clone(f.fell)
	return &c
}

// child is the shell a nested command starts in.
func (f *folders) child() *folders {
	c := f.clone()
	c.old, c.fell = f.cwd, nil
	return c
}

// settle ends a list: whether its cd worked is not asked any more.
func (f *folders) settle() {
	f.stuck, f.fell = union(f.stuck, f.fell), nil
	f.bound()
}

// all returns every folder, the current one first.
func (f *folders) all() []string {
	out := []string{f.cwd}
	for _, s := range f.seen {
		if s != f.cwd {
			out = append(out, s)
		}
	}
	return out
}

// tempCall is a mktemp -d whose folder a text shows: in the temp folder of
// the system, or by a template with a whole path.
var tempCall = regexp.MustCompile(`\$\(mktemp -d(?: -t [\w.-]+| ((?:/[\w-][\w.-]*)*/[\w-]*)[\w.-]*X{3,})?\)`)

// tempName stands for the part of the name mktemp makes up. When mktemp fails
// there is no folder, and a cd or a -C to nothing stays where it is.
const tempName = "mktemp.folder"

// made puts the folder of a mktemp -d in the place of the call. TMPDIR says
// where that is, so a command that sets it hides it.
func (f *folders) made(p string) string {
	if !strings.Contains(p, "mktemp") || len(f.was["TMPDIR"]) > 0 {
		return p
	}
	return tempCall.ReplaceAllStringFunc(p, func(call string) string {
		if at := tempCall.FindStringSubmatch(call)[1]; at != "" {
			return at + tempName
		}
		return "/tmp/" + tempName
	})
}

func (f *folders) resolve(p, base string) string {
	p = f.made(p)
	if strings.Contains(p, "$") {
		vars := maps.Clone(f.vars)
		vars["PWD"] = base
		p = expand(p, vars)
	}
	if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return unknownDir // ~-, ~1 and the named folders of zsh
	}
	if p == "~" || strings.HasPrefix(p, "~/") { // the home is what HOME holds where the command stands
		home, ok := f.vars["HOME"]
		if !ok {
			home = "$HOME"
		}
		p = home + p[1:]
	}
	if i := strings.IndexAny(p, "$`"); i >= 0 && strings.Contains(p[i:], "..") {
		return unknownDir // a .. behind an unknown part would be taken off the wrong folder
	}
	return f.g.resolve(p, base)
}

// unknown says that a text holds a variable the command did not set.
func unknown(s string) bool { return strings.ContainsAny(s, "$`") }

// unknownFolder: a glob names a folder only the shell can tell, too.
func unknownFolder(s string) bool { return strings.ContainsAny(s, "$`*?[{") }

// hidden says that only the shell can tell where p is. The folder the call
// began in is one, whatever its name holds.
func (f *folders) hidden(p string) bool { return unknownFolder(strings.TrimPrefix(p, f.home)) }

// target is the word that says where a cd, pushd or popd goes. Every form
// but a plain one (two words, an option, a place of the stack) is unknown.
func (f *folders) target(verb string, args []string) string {
	for verb != "popd" && len(args) > 0 && (args[0] == "-P" || args[0] == "-L" || args[0] == "-e" || args[0] == "-@") {
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	switch {
	case verb == "popd" && len(args) == 0 && f.pushed && f.moves == 1:
		return "-"
	case verb == "popd" || verb == "pushd" && len(args) == 0 || len(args) > 1:
		return unknownDir
	case len(args) == 0:
		return "~"
	case args[0] != "-" && args[0] != "" && strings.IndexByte("-+", args[0][0]) >= 0:
		return unknownDir
	}
	return args[0]
}

// cd is a cd that runs: the walk adds back what it may not have left.
func (f *folders) cd(verb string, args []string) {
	target := f.target(verb, args)
	f.pushed, f.moves = verb == "pushd" && f.moves == 0, min(2, f.moves+1)
	plain := strings.HasPrefix(target, "/") || strings.HasPrefix(target, ".") || strings.HasPrefix(target, "~")
	if len(f.was["CDPATH"]) > 0 && !plain || len(f.was["OLDPWD"]) > 0 && target == "-" {
		target = unknownDir // the command gave cd another place to look in
	}
	before := f.cwd
	f.fell = union(f.fell, union(f.dirs, f.stuck))
	if target == "-" {
		f.cwd = f.old
	} else {
		for _, at := range f.all() {
			p := f.resolve(target, at)
			if slices.Index(f.seen, p) < 0 {
				f.seen = append(f.seen, p)
			} else if p == f.start {
				f.start = ""
			}
		}
		f.cwd = f.resolve(target, before)
		for i, at := range f.stuck { // it works from there too, a relative one into another folder
			f.stuck[i] = f.resolve(target, at)
		}
	}
	if strings.Contains(f.cwd, tempName) {
		f.stuck = union(f.stuck, f.dirs)
	}
	f.stuck = slices.DeleteFunc(slices.Clone(f.stuck), func(s string) bool { return s == f.cwd })
	f.old = before
	if i := slices.Index(f.seen, f.start); i >= 0 && len(f.seen) > 1 {
		f.seen = append(f.seen[:i:i], f.seen[i+1:]...) // left for good; a folder that a cd named stays
		f.start = ""
	}
	f.dirs = []string{f.cwd}
	f.bound()
}

func (f *folders) bound() {
	if len(f.seen) > maxFolders {
		f.seen, f.lost = f.seen[:maxFolders], true
	}
	if len(f.dirs) > maxDirs {
		f.dirs, f.lost = f.dirs[:maxDirs], true
	}
	if len(f.stuck) > maxFolders || len(f.fell) > maxFolders {
		f.stuck, f.fell, f.lost = f.stuck[:min(maxFolders, len(f.stuck))], f.fell[:min(maxFolders, len(f.fell))], true
	}
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// merge adds what the shell may hold on another way through the command.
func (f *folders) merge(o *folders) {
	if o == nil {
		return
	}
	f.dirs, f.seen, f.lost = union(f.dirs, o.dirs), union(f.seen, o.seen), f.lost || o.lost
	f.stuck, f.fell = union(f.stuck, o.stuck), union(f.fell, o.fell)
	f.unsure = f.unsure || o.unsure
	if f.moves != o.moves {
		f.moves = 2
	}
	for name, v := range o.was {
		f.was[name] = union(f.was[name], v)
	}
	if f.start == "" {
		f.start = o.start
	}
	f.bound()
	vals := make(map[string][]string, len(f.vals))
	for _, m := range []map[string][]string{f.vals, o.vals} {
		for name := range m {
			if _, done := vals[name]; done {
				continue
			}
			v := union(valuesOf(f.vals, name), valuesOf(o.vals, name))
			if len(v) > maxValues {
				v = []string{unknownValue}
			}
			vals[name] = v
		}
	}
	f.vals = vals
}

func valuesOf(vals map[string][]string, name string) []string {
	if v, ok := vals[name]; ok {
		return v
	}
	return []string{unknownValue}
}

// set makes f what o is; whoever holds f sees it.
func (f *folders) set(o *folders) { *f = *o.clone() }

func (f *folders) same(o *folders) bool {
	return slices.Equal(f.dirs, o.dirs) && slices.Equal(f.seen, o.seen) && slices.Equal(f.stuck, o.stuck) && f.lost == o.lost && f.unsure == o.unsure &&
		maps.EqualFunc(f.vals, o.vals, func(a, b []string) bool { return slices.Equal(a, b) })
}

// worlds are the ways a command may find the shell: in one of the folders,
// each name it uses holding one of its values. Over the bound a name is
// unknown.
func (f *folders) worlds(names []string) (out []*folders) {
	one := map[string]string{}
	for name, v := range f.vals {
		if len(v) == 1 && v[0] != unknownValue {
			one[name] = v[0]
		}
	}
	combos := []map[string]string{one}
	for _, name := range names {
		v := f.vals[name]
		if len(v) < 2 || len(combos)*len(v)*len(f.dirs) > maxWorlds {
			continue
		}
		var next []map[string]string
		for _, c := range combos {
			for _, value := range v {
				n := maps.Clone(c)
				if value != unknownValue {
					n[name] = value
				}
				next = append(next, n)
			}
		}
		combos = next
	}
	for _, dir := range f.dirs {
		for _, c := range combos {
			w := f.clone()
			w.cwd, w.dirs, w.vars = dir, []string{dir}, maps.Clone(c)
			out = append(out, w)
		}
	}
	return out
}

// remember keeps the variables a command sets for the ones after it.
func (f *folders) remember(assigns []assign) {
	for _, a := range assigns {
		vars := maps.Clone(f.vars)
		vars["PWD"] = f.cwd
		if _, set := f.vals[a.name]; !set { // += on a name never set adds to nothing
			vars[a.name] = ""
		}
		v := expand(f.made(a.value), vars)
		if unknown(v) {
			f.forget(a.name)
			if s := spelled(v, vars); !unknown(s) { // ${X:-word}: the word is one of its values
				f.vals[a.name] = []string{s, unknownValue}
			}
		} else {
			f.vars[a.name], f.vals[a.name] = v, []string{v}
		}
		f.was[a.name] = union(f.was[a.name], []string{v})
	}
}

// flagged is a ${(flags)name::=word} of zsh. With a P it sets the name that
// the name holds.
var flagged = regexp.MustCompile(`\$\{\(([^)]*)\)(?:\$\{[^}]*\}|\$?([A-Za-z_][A-Za-z0-9_]*)):{0,2}=`)

// defaults: a ${name:=word} at any word may give the name that word.
func (f *folders) defaults(seg []token) {
	for _, t := range seg {
		if !strings.Contains(t.text, "=") || !strings.Contains(t.text, "${") {
			continue
		}
		for _, m := range flagged.FindAllStringSubmatch(t.text, -1) {
			if f.loosen(m[2]); m[2] == "" || strings.Contains(m[1], "P") {
				f.loosenAll()
			}
		}
		for _, m := range parameter.FindAllStringSubmatch(t.text, -1) {
			if strings.HasPrefix(m[0][2+len(m[1]):], "::=") { // zsh: whatever it held
				f.loosen(m[1])
			}
			if m[2] != ":=" && m[2] != "=" {
				continue
			}
			v := []string{expand(m[3], f.vars), unknownValue}
			if unknown(v[0]) {
				v = v[1:]
			}
			if had, ok := f.vals[m[1]]; ok {
				v = union(had, v)
			}
			delete(f.vars, m[1])
			f.vals[m[1]] = v
			f.was[m[1]] = union(f.was[m[1]], v[:1])
		}
	}
}

// runsLater finds a command that holds code for later: a trap, a function.
var runsLater = regexp.MustCompile(`\btrap\b|\bfunction\b|\(\s*\)`)

// later makes f, a shell at its start, the shell such code may run in: in
// any folder a cd of the command named, each name with any value it was
// given there or none. end is the shell after the walk.
func (f *folders) later(end *folders) *folders {
	f.dirs = union(f.dirs, union(end.dirs, end.seen))
	f.seen, f.lost = slices.Clone(f.dirs), end.lost
	for name, v := range end.was {
		f.vals[name] = union(slices.Clone(v), []string{unknownValue})
		delete(f.vars, name)
		f.was[name] = slices.Clone(v)
	}
	f.bound()
	return f
}

// twice says that a word reads a name that was given two values.
func (f *folders) twice(word string) bool {
	return slices.ContainsFunc(used.FindAllStringSubmatch(word, -1), func(m []string) bool { return len(f.was[m[1]]) > 1 })
}

// forget: the name holds a value that is not followed.
func (f *folders) forget(name string) {
	delete(f.vars, name)
	f.vals[name] = []string{unknownValue}
}

// loosen: something not read here may have given the name another value. The
// old one is still asked, because unknown is harmless to what only looks.
func (f *folders) loosen(name string) {
	delete(f.vars, name)
	f.vals[name] = union(valuesOf(f.vals, name), []string{unknownValue})
	f.was[name] = union(f.was[name], []string{unknownValue})
}

// anyName fits a word that is the name of a variable and no more.
var anyName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// touched loosens every name a command may set: each one among its words,
// and all of them when a word that says which cannot be read, or when it
// runs code from somewhere else.
func (f *folders) touched(name string, args []string) {
	all := name == "source" || name == "." || name == "eval" && slices.ContainsFunc(args, unknown)
	for i, a := range args {
		if _, set := assigned(a); set && name != "let" {
			continue
		}
		names := setters[name] && (name != "printf" && name != "print" || i > 0 && args[i-1] == "-v")
		all = all || names && unknown(a)
		n, _, _ := strings.Cut(a, "=")
		if len(n) > 2 && n[0] == '-' && n[1] != '-' {
			if _, held := f.vals[n[2:]]; held { // -vD
				n = n[2:]
			}
		}
		if _, held := f.vals[n]; held && anyName.MatchString(n) {
			f.loosen(n)
		}
	}
	if all {
		f.loosenAll()
	}
}

func (f *folders) loosenAll() {
	for name := range f.vals {
		if name != "HOME" && name != "CLAUDE_PROJECT_DIR" {
			f.loosen(name)
		}
	}
}

// setters take the names of variables among their words.
var setters = set("print", "printf", "read", "set", "typeset", "declare", "local", "export", "readonly", "integer", "float", "vared", "let",
	"getopts", "mapfile", "readarray", "zparseopts", "strftime", "zstat", "sysread", "zformat", "zstyle")

// usedNames are the names the words of a command and its heredocs read.
func usedNames(seg segment, docs []*heredoc) (out []string) {
	add := func(text string) {
		if !strings.Contains(text, "$") {
			return
		}
		for _, m := range used.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	for _, t := range seg.toks {
		add(t.text)
	}
	for _, d := range docs {
		add(d.text)
	}
	slices.Sort(out)
	return out
}

var loops = set("while", "until", "for", "select", "repeat", "foreach")

// frame is a subshell or a block the walk is inside of: what the shell held
// when it opened, and the list it stood in.
type frame struct {
	saved, stops, begun *folders
	sub                 bool
	loop                int      // the first command of a loop, -1 for no loop
	word                int      // of that command, which opened the block
	again               bool     // the loop is walked once more, as its body left the shell
	co                  bool     // the block of a coproc, a shell of its own
	kept                *folders // of a block behind ||: what the shell holds if it was passed over
}

// flow moves the state of the shell from one command to the next.
type flow struct {
	at     *folders
	frames []frame
	stops  *folders // what the shell may hold if the list ended early
	begun  *folders // what it held when the list began
	subs   int
	sure   bool     // the command before did not fail, as far as a cd is trusted not to
	kept   *folders // before ||: what the shell holds if what follows is not run
	last   string   // the operator behind the command before
	exited bool     // the command before was an exit that ends the block it stands in
}

// trusted: a cd, an assignment, and mkdir -p, which fails more rarely than
// the cd after it. A && behind one leaves no doubt.
func trusted(seg segment) bool {
	if pipes(seg.before) || pipes(seg.after) || slices.ContainsFunc(seg.toks, func(t token) bool { return t.op || len(t.subs) > 0 }) {
		return false
	}
	toks := words(seg.toks)
	_, set := assigned(toks[0])
	return set && len(toks) == 1 || toks[0] == "cd" || toks[0] == "mkdir" && len(toks) > 2 && toks[1] == "-p"
}

func keyword(t token, words map[string]bool) bool { return !t.op && !t.quoted && words[t.text] }

// exits: a plain exit. A return is none: bash goes on after one outside a
// function, and after a function that returned both shells do.
func exits(seg segment) bool {
	toks := seg.toks
	if keyword(toks[0], set("{")) {
		toks = toks[1:]
	}
	return len(toks) > 0 && len(toks) < 3 && toks[0].text == "exit" && !slices.ContainsFunc(toks, func(t token) bool { return t.op || len(t.subs) > 0 }) &&
		!pipes(seg.before) && !pipes(seg.after) && !strings.HasPrefix(seg.after, "&!") && !strings.HasPrefix(seg.after, "&|") && seg.after != "&"
}

// coproc: the command runs beside the shell; block says whether it is a
// block of commands or a simple one.
func coproc(seg segment, block bool) bool {
	i := slices.IndexFunc(seg.toks, func(t token) bool { return !keyword(t, keywords) || t.text == "coproc" })
	if i < 0 || !keyword(seg.toks[i], set("coproc")) {
		return false
	}
	rest := seg.toks[i+1:]
	return block == (len(rest) > 0 && keyword(rest[0], opens) || len(rest) > 1 && keyword(rest[1], opens))
}

func pipes(op string) bool { return op == "|" || op == "|&" }

func (fl *flow) block() *frame {
	if n := len(fl.frames) - 1; n >= 0 && !fl.frames[n].sub {
		return &fl.frames[n]
	}
	return nil
}

func (fl *flow) push(sub bool, loop int, before string) {
	if before != "&&" { // a list of its own, or one that runs when the cd failed
		fl.at.settle()
	}
	fl.frames = append(fl.frames, frame{saved: fl.at.clone(), stops: fl.stops, begun: fl.begun, sub: sub, loop: loop})
	fl.at.fell = nil // inside, a cd before the && has worked
	fl.stops, fl.begun = nil, fl.at.clone()
}

// enter sets the shell as the command at i finds it. The result is what it
// holds if the command is passed over.
func (fl *flow) enter(seg segment, i int) (pre *folders) {
	at := fl.at
	for fl.subs > seg.depth && len(fl.frames) > 0 { // a subshell ended: nothing of it stays
		fr := fl.frames[len(fl.frames)-1]
		fl.frames = fl.frames[:len(fl.frames)-1]
		if fr.sub {
			at.set(fr.saved)
			fl.stops, fl.begun = fr.stops, fr.begun
			fl.subs--
		}
	}
	for ; fl.subs < seg.depth; fl.subs++ {
		fl.push(true, -1, fl.last) // the operator before the (
	}
	switch first := seg.toks[0]; {
	case seg.before == "&&" || seg.before == "||":
		pre = at.clone()
		if seg.before == "||" {
			fl.kept = at.clone()
			fl.kept.fell = nil // had a cd failed, what follows would run
		}
		if seg.before == "&&" && fl.sure {
			break
		}
		if fl.stops == nil {
			fl.stops = pre.clone()
		} else {
			fl.stops.merge(pre)
		}
		if seg.before == "||" { // it runs when something before it failed, wherever that was
			at.merge(fl.stops)
			at.settle()
		}
	case pipes(seg.before):
	default: // a new list
		b := fl.block()
		at.merge(fl.stops)
		switch {
		case i == 0: // the text of an eval goes on with the list of its caller
		case b != nil && (keyword(first, set("then", "do"))): // the cd in the condition worked, else this does not run
			b.saved.stuck, at.fell = union(b.saved.stuck, at.fell), nil
		default:
			at.settle()
		}
		fl.stops, fl.begun = nil, at.clone()
		if b != nil && (keyword(first, between) && first.text != "then" && first.text != "do" || strings.HasPrefix(seg.before, ";") && len(seg.before) == 2) {
			at.merge(b.saved) // another branch: the one before it may not have run
		}
	}
	again := -1 // the word whose loop runs once more: its frame is there, and those before it
	if b := fl.block(); b != nil && b.loop == i && b.again {
		again = b.word
	}
	for n, t := range seg.toks {
		if keyword(t, opens) && n > again && !coproc(seg, false) {
			loop := -1
			if loops[t.text] {
				loop = i
			}
			fl.push(false, loop, seg.before)
			b := fl.block()
			b.word, b.co = n, n == 0 && coproc(seg, true)
			if n == 0 && seg.before == "||" {
				b.kept = fl.kept
			}
		}
		if !keyword(t, leads) {
			break
		}
	}
	return at.clone()
}

// leads are the words with a command behind them, which may open a block too.
var leads = set("then", "do", "else", "elif", "if", "while", "until", "{", "!", "time")

// leave settles what the command at i left. again is the command the walk
// goes back to: a loop whose body changed the shell runs it once more.
func (fl *flow) leave(seg segment, pre *folders) (again int) {
	fl.sure, fl.last = trusted(seg), seg.after
	at, again := fl.at, -1
	exited := fl.exited
	b := fl.block()
	fl.exited = b != nil && b.kept != nil && exits(seg) && seg.before != "&&" && (seg.before != "||" || keyword(seg.toks[0], opens))
	switch {
	case seg.before == "||" && exits(seg) && !keyword(seg.toks[0], opens): // whoever goes on did not come this way
		at.set(fl.kept)
		fl.stops = nil
		return again
	case exited && len(seg.toks) == 1 && keyword(seg.toks[0], set("}")) && !pipes(seg.after) && seg.after != "&":
		at.set(b.kept)
		fl.stops, fl.begun = nil, b.begun
		fl.frames = fl.frames[:len(fl.frames)-1]
		return again
	}
	if keyword(seg.toks[0], set("!")) {
		at.settle() // the && behind it runs when the cd failed
	}
	if pipes(seg.before) || pipes(seg.after) || seg.before == "||" {
		at.merge(pre) // a part of a pipe has a shell of its own, in bash each of them
	}
	if coproc(seg, false) {
		at.set(pre)
	}
	first, last := seg.toks[0], seg.toks[len(seg.toks)-1]
	closed, inOne := keyword(first, closes), len(seg.toks) > 1 && keyword(last, closes)
	if b != nil && (closed || inOne) {
		at.merge(fl.stops)
		at.merge(b.saved) // the block may not have run
		if b.co {
			at.set(b.saved)
		}
		switch {
		case !closed && !keyword(first, opens): // a closing word among arguments: bash prints it
		case b.loop >= 0 && !b.again && !at.same(b.saved):
			b.again, b.saved = true, at.clone()
			fl.stops, fl.begun = nil, at.clone()
			again = b.loop
		default:
			fl.stops, fl.begun = b.stops, b.begun
			fl.frames = fl.frames[:len(fl.frames)-1]
		}
	}
	if again < 0 && fl.begun != nil && (seg.after == "&" || seg.after == "&!" || seg.after == "&|") {
		at.set(fl.begun) // the list ran in a subshell
		fl.stops = nil
	}
	return again
}

// finish leaves every subshell and block still open at the end of a command,
// so that a shell the command shares with its caller holds what stays.
func (fl *flow) finish() {
	at := fl.at
	for n := len(fl.frames) - 1; n >= 0; n-- {
		fr := fl.frames[n]
		if fr.sub {
			at.set(fr.saved)
		} else {
			at.merge(fl.stops)
			at.merge(fr.saved)
		}
		fl.stops = fr.stops
	}
	at.merge(fl.stops)
	fl.frames, fl.stops = nil, nil
}
