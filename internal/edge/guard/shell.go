package guard

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// token is a word, or an operator that no quote produced. subs are the
// commands of its $(...) and `...`, which are cut out of the text: the shell
// runs them even inside double quotes.
type token struct {
	text   string
	op     bool
	quoted bool // some of it stood in quotes
	feeds  bool // it holds a >( ): the command in it reads what this one prints
	glued  bool // an operator right behind a word
	bare   bool // a { stands in it outside of quotes, where a shell reads a list
	subs   []string
}

// segment is one simple command and how many subshells are around it. fed:
// another command may read what it prints. array: its words are elements of
// a=(...). pattern: a ) without a ( closed it, as after the pattern of a case.
type segment struct {
	toks       []token
	depth      int
	line       int // the shell reads a command line by line
	fed, array bool
	pattern    bool
	code       bool // a shell reads what it prints
	group      bool // a ( of zsh cuts it, one that chooses between names
	head       bool // name ( ): a function begins
	// before and after are the operators around it, "" at either end: they
	// say whether it surely runs, and in which shell.
	before, after string
}

// opens and closes are the words a block of commands starts and ends with;
// between says that another part of one begins.
var (
	opens   = set("if", "while", "until", "for", "select", "case", "{", "function", "repeat", "foreach", "coproc")
	closes  = set("fi", "done", "esac", "}", "end")
	between = set("then", "else", "elif", "do", "always")
)

// groupEnd closes a group of commands; a pipe behind one reads all of it.
var groupEnd = set("}", "done", "fi", "esac")

// printers stand behind a pipe to print or count the names they read, and
// open none of them.
var printers = set("head", "tail", "wc", "sort", "uniq", "grep", "egrep", "fgrep", "cat", "tr", "cut", "nl", "column")

func (s segment) prints() bool {
	return printers[path.Base(s.toks[0].text)] &&
		!slices.ContainsFunc(s.toks, func(t token) bool { return strings.HasPrefix(t.text, "--fi") || len(t.subs) > 0 })
}

// readers are programs whose words are data: none of them runs a shell or
// an eval it finds among its arguments.
var readers = set("grep", "egrep", "fgrep", "ggrep", "rg", "ls", "cat", "head", "tail", "wc", "echo", "printf", "sort", "uniq", "cut", "tr", "nl",
	"column", "diff", "file", "stat", "jq", "sed", "awk", "man", "which", "type", "gofmt", "tree", "git", "gh", "test", "[", "[[")

// outside are the programs that run beside the shell and can set no name of it.
var outside = set("grep", "egrep", "fgrep", "ggrep", "rg", "ls", "cat", "head", "tail", "wc", "echo", "sort", "uniq", "cut", "tr", "nl", "column", "diff",
	"file", "stat", "jq", "sed", "awk", "man", "tree", "git", "gh", "make", "go", "npm", "docker", "test", "[", "[[")

var shells = set("sh", "bash", "zsh", "dash", "ksh", "fish")

// keywords may stand before a command: without them the first command of a
// loop or an if body is never checked.
var keywords = set("do", "then", "else", "elif", "if", "while", "until", "!", "{", "}", "coproc", "-", "always", "end")

// wrapperWords run the command that follows them. The value lists their
// options that take one.
var wrapperWords = map[string]string{
	"timeout": "ks", "gtimeout": "ks", "time": "of", "nice": "n", "nohup": "", "command": "", "builtin": "", "noglob": "", "nocorrect": "",
	"stdbuf": "ioe", "sudo": "ughpCTURDrt", "exec": "a", "setsid": "", "caffeinate": "tw", "env": "uPCS", "xargs": "nIJPLsERSda",
}

var longWithValue = set("--kill-after", "--signal", "--adjustment", "--user", "--group", "--host", "--prompt", "--chdir", "--unset",
	"--max-args", "--max-procs", "--max-lines", "--max-chars", "--delimiter", "--arg-file", "--replace-str", "--split-string",
	"--input", "--output", "--error")

// The operators of zshmisc(1) and bash(1): the shell is zsh, where >! and >|
// clobber and &! disowns. operators holds them longest first: a run such as
// `);` is two of them.
var redirectOps, operators = shellOperators()

func shellOperators() (redirects map[string]bool, all []string) {
	redirects = set("<<<", "<<", "<&", "<>", "<")
	for _, a := range []string{"&>>", ">>&", "&>", ">&", ">>", ">"} {
		for _, b := range []string{"|", "!", ""} {
			redirects[a+b] = true
		}
	}
	all = []string{"&&", "||", ";", "|", "|&", "&", "&!", "&|", "(", ")", ";;", ";&", ";|", "\n"}
	for op := range redirects {
		all = append(all, op)
	}
	slices.SortFunc(all, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	return redirects, all
}

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

var ansiEscape = regexp.MustCompile(`(?s)\\(x[0-9A-Fa-f]{1,2}|u[0-9A-Fa-f]{1,4}|U[0-9A-Fa-f]{1,8}|[0-7]{1,3}|.)`)

var ansiLetters = map[byte]string{'n': "\n", 't': "\t", 'r': "\r", 'a': "\a", 'b': "\b", 'f': "\f", 'v': "\v", 'e': "\x1b", 'E': "\x1b"}

// unescape is the text of a $'...' string.
func unescape(s string) string {
	return ansiEscape.ReplaceAllStringFunc(s, func(m string) string {
		if strings.IndexByte("xuU", m[1]) >= 0 {
			if n, err := strconv.ParseUint(m[2:], 16, 32); err == nil && n <= unicode.MaxRune {
				return string(rune(n))
			}
		} else if n, err := strconv.ParseUint(m[1:], 8, 32); err == nil {
			return string(rune(n & 0xff))
		}
		if l, ok := ansiLetters[m[1]]; ok {
			return l
		}
		return m[1:]
	})
}

// shown is a substitution in the text of its word: a plain mktemp -d stays
// readable (made), all else is a value nobody can read.
func shown(body string) string {
	if call := "$(" + strings.TrimSpace(body) + ")"; tempCall.FindString(call) == call {
		return call
	}
	return "$()"
}

// tokenize reads words and operators the way a POSIX shell does. ok is
// false when a quote or an escape does not end.
func tokenize(s string) (out []token, ok bool) {
	var word strings.Builder
	var subs []string
	inWord, quoted, feeds, bare := false, false, false, false
	sc := &scanner{s: s}
	closed := 0 // the index after a plain } that may end the word
	flush := func() {
		if w := word.String(); inWord && closed > 0 && s[closed-1] == '}' && len(w) > 1 && !strings.Contains(w, "{") && strings.HasSuffix(w, "}") {
			// zsh ends a block at a } glued to the end of a word
			out = append(out, token{text: w[:len(w)-1], quoted: quoted, feeds: feeds, subs: subs}, token{text: "}"})
		} else if inWord {
			out = append(out, token{text: w, quoted: quoted, feeds: feeds, bare: bare, subs: subs})
		}
		closed = 0
		word.Reset()
		subs, inWord, quoted, feeds, bare = nil, false, false, false, false
	}
	dollar := func(i int, inQuotes bool) int {
		end, body, command := sc.dollar(i, inQuotes)
		if command {
			subs = append(subs, body)
			word.WriteString(shown(body))
			return end
		}
		subs = append(subs, within(s[i:end])...)
		word.WriteString(s[i:end])
		return end
	}
	tick := func(i int) int {
		end, body := sc.tick(i + 1)
		subs = append(subs, body)
		word.WriteString(shown(body))
		return end
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			flush()
			i++
		case c == '#' && !inWord: // a comment ends before its newline, which still separates
			n := strings.IndexByte(s[i:], '\n')
			if n < 0 {
				n = len(s) - i
			}
			i += n
		case c == '\\':
			if i+1 == len(s) {
				return nil, false
			}
			if s[i+1] != '\n' { // backslash-newline continues the line
				word.WriteByte(s[i+1])
				inWord, quoted = true, true
			}
			i += 2
		case c == '\'':
			n := strings.IndexByte(s[i+1:], '\'')
			if n < 0 {
				return nil, false
			}
			word.WriteString(s[i+1 : i+1+n])
			inWord, quoted = true, true
			i += n + 2
		case sc.at(i, "$'"):
			end := sc.escaped('\'', i+2)
			if sc.open {
				return nil, false
			}
			word.WriteString(unescape(s[i+2 : end-1]))
			inWord, quoted = true, true
			i = end
		case c == '"' || sc.at(i, `$"`):
			if c == '$' {
				i++
			}
			inWord, quoted = true, true
			for i++; ; {
				if i >= len(s) {
					return nil, false
				}
				if s[i] == '"' {
					i++
					break
				}
				switch {
				case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
					if s[i+1] != '\n' {
						word.WriteByte(s[i+1])
					}
					i += 2
				case s[i] == '$':
					i = dollar(i, true)
				case s[i] == '`':
					i = tick(i)
				default:
					word.WriteByte(s[i])
					i++
				}
			}
		case c == '$':
			i, inWord = dollar(i, false), true
		case c == '`':
			i, inWord = tick(i), true
		case (c == '<' || c == '>') && sc.at(i+1, "(") || c == '=' && !inWord && sc.at(i+1, "("):
			// <( ), >( ) and =( ) are a word of the command around them
			end := sc.code(i+2, ')')
			sc.open = sc.open || end >= len(s)
			subs = append(subs, s[min(i+2, end):end])
			word.WriteString("$()")
			inWord, feeds = true, feeds || c == '>'
			i = min(end+1, len(s))
		case strings.IndexByte("();<>|&\n", c) >= 0:
			if (c == '<' || c == '>') && inWord && !quoted && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset() // the number of a redirected stream
				inWord = false
			}
			glued := inWord
			flush()
			for _, op := range operators {
				if sc.at(i, op) {
					out = append(out, token{text: op, op: true, glued: glued})
					i += len(op)
					break
				}
			}
		default:
			word.WriteByte(c)
			inWord, bare = true, bare || c == '{'
			i++
			closed = 0
			if c == '}' {
				closed = i
			}
			continue
		}
		if inWord {
			closed = 0 // something else stands behind the }
		}
	}
	flush()
	return out, !sc.open
}

// segments splits a command without heredoc bodies into its simple commands.
// ok is false when a quote or a substitution does not end: where its words
// stop is then a guess, and a guess hides a command.
func segments(code string) (out []segment, ok bool) {
	toks, ok := tokenize(code)
	if !ok {
		return nil, false
	}
	chunks := [][]token{toks}
	depth, line := 0, 0
	type pipe struct{ first, reader, depth int }
	var pipes []pipe
	prev, test := "", -1 // test: how deep the [[ ]] stands that is open, where a ( groups or belongs to a pattern; -1 for none
	for _, toks := range chunks {
		var cur []token
		array := false
		flush := func() (some bool) {
			if some = len(cur) > 0; some {
				fed := slices.ContainsFunc(cur, func(t token) bool { return t.feeds })
				out = append(out, segment{toks: cur, depth: depth, line: line, fed: fed, array: array, before: prev})
				prev = ""
			}
			cur = nil
			return some
		}
		for i, t := range toks {
			if !t.op || redirectOps[t.text] {
				if test < 0 && keyword(t, set("[[")) && len(behindKeywords(cur)) == 0 { // as a word of a command it is a word
					test = depth
				}
				cur = append(cur, t)
				if t.text == "]]" && !t.op && !t.quoted { // zsh: if [[ x ]] { command }
					flush()
					test = -1
				}
				continue
			}
			group := strings.HasPrefix(t.text, "(") && test < 0 && (i+1 == len(toks) || !toks[i+1].op || toks[i+1].text != ")") && choosesNames(cur, t.glued)
			whole := len(cur) == 0 || cur[0].op || groupEnd[cur[0].text]
			var last token
			if len(cur) > 0 {
				last = cur[len(cur)-1]
			}
			some := flush()
			if prev = t.text; some {
				out[len(out)-1].after, out[len(out)-1].group = t.text, group
				out[len(out)-1].head = t.text == "(" && i+1 < len(toks) && toks[i+1].op && toks[i+1].text == ")" && !last.op && !strings.HasSuffix(last.text, "=")
			}
			switch t.text {
			case "\n":
				line++
			case "(":
				array = !last.op && strings.HasSuffix(last.text, "=")
				depth++
			case ")":
				if some && depth == 0 {
					out[len(out)-1].pattern = true
				}
				array = false
				if depth <= test { // it was a word of the list that ends here
					test = -1
				}
				depth = max(0, depth-1)
			case "|", "|&":
				p := pipe{len(out) - 1, len(out), depth}
				if whole {
					p.first = 0
				}
				pipes = append(pipes, p)
			}
		}
		flush()
	}
	for _, p := range slices.Backward(pipes) {
		if p.reader == len(out) || out[p.reader].fed || out[p.reader].depth != p.depth || !out[p.reader].prints() {
			for i := p.first; i < p.reader; i++ {
				out[i].fed = true
			}
		}
		// code passes on through every pipe that leads to a shell
		if p.reader < len(out) && (out[p.reader].code || slices.ContainsFunc(out[p.reader].toks, runsShell)) {
			for i := p.first; i < p.reader; i++ {
				out[i].code = true
			}
		}
	}
	return out, true
}

// behindKeywords is what a command holds behind the words that only lead to
// one; where nothing is left, a command begins. A program that starts another
// leads to none here: behind it [[ is a word.
func behindKeywords(toks []token) []token {
	for i := len(toks) - 1; i >= 0; i-- { // a command begins behind a {
		if keyword(toks[i], set("{")) {
			toks = toks[i+1:]
			break
		}
	}
	for len(toks) > 0 {
		switch {
		case keyword(toks[0], keywords), keyword(toks[0], set("nocorrect")):
			toks = toks[1:]
		case keyword(toks[0], set("time")):
			if toks = toks[1:]; len(toks) > 0 && keyword(toks[0], set("-p")) {
				toks = toks[1:]
			}
		case keyword(toks[0], set("repeat", "function")) && len(toks) > 1: // repeat N command, function name ( )
			toks = toks[2:]
		default:
			return toks
		}
	}
	return nil
}

// takesGroup: behind these words a ( begins commands, a list of values or
// the pattern of a case. It is read as a word of them: an option that takes
// it for its value leaves none.
func takesGroup(before []token) bool {
	var toks []string
	for _, t := range before {
		if keyword(t, set("{")) { // a command begins behind it
			toks = nil
		} else if toks = append(toks, t.text); t.quoted {
			toks[len(toks)-1] = "'" + t.text
		}
	}
	rest := unwrap(append(toks, "(")).toks
	if len(rest) == 0 {
		return false
	}
	switch rest[0] {
	case "(":
		return true
	case "for", "foreach", "select": // for (( ; for name (list); for name in (a|b) chooses
		return !slices.Contains(rest, "in")
	}
	return rest[0] == "case" && len(rest) == 4 && rest[2] == "in"
}

// choosesNames: the ( behind these words is no subshell but a group of zsh,
// and what the word stands for is on the disk.
func choosesNames(before []token, glued bool) bool {
	if len(before) == 0 {
		return false
	}
	last := before[len(before)-1]
	switch {
	case last.op: // a redirect: its file
		return true
	case strings.HasSuffix(last.text, "=") && glued: // a=( )
		return false
	case glued:
		return true
	}
	return !takesGroup(before)
}

// runsShell: the word is a shell, or a >( ) that feeds one.
func runsShell(t token) bool {
	return shells[path.Base(t.text)] || t.feeds && slices.ContainsFunc(t.subs, func(s string) bool {
		return slices.ContainsFunc(strings.Fields(s), func(w string) bool { return shells[path.Base(w)] })
	})
}

func words(seg []token) []string {
	out := make([]string, len(seg))
	for i, t := range seg {
		out[i] = t.text
	}
	return out
}

type redirect struct{ op, target string }

// takeRedirects parts the words of a command from its redirects, wherever
// they stand.
func takeRedirects(seg []token) (toks []string, redirects []redirect) {
	for i := 0; i < len(seg); i++ {
		if !seg[i].op {
			toks = append(toks, seg[i].text)
			continue
		}
		r := redirect{op: seg[i].text}
		if i+1 < len(seg) && !seg[i+1].op {
			i++
			r.target = seg[i].text
		}
		redirects = append(redirects, r)
	}
	return toks, redirects
}

var (
	assignment = regexp.MustCompile(`(?s)^([A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?)(\+?)=(.*)$`)
	duration   = regexp.MustCompile(`(?s)^([0-9]+(\.[0-9]+)?[smhd]?|infinity|\$.*)$`)
	leftover   = regexp.MustCompile(`^(-|[0-9]+(\.[0-9]+)?$)`)
)

type assign struct{ name, value string }

// assigned reads a VAR=value word. What += adds to is left for expand to
// fill in.
func assigned(word string) (a assign, ok bool) {
	m := assignment.FindStringSubmatch(word)
	if m == nil {
		return a, false
	}
	if m[2] != "" {
		m[3] = "${" + m[1] + "}" + m[3]
	}
	return assign{m[1], m[3]}, true
}

// unwrapped is a command without the leading keywords, VAR=value words and
// wrappers. chdir are the folders env -C enters. lost: an option was not
// understood, so the program may stand further on. values are what the
// options of the wrappers named, writes the files among them that a wrapper
// writes. reads: xargs is one of them, so what the command reads is a list
// of arguments.
type unwrapped struct {
	toks           []string
	assigns        []assign
	chdir          []string
	values, writes []string
	lost, reads    bool
}

// handedOver stands for what xargs reads: a value nobody can read here.
const handedOver = "$XARGS_READ"

// then unwraps what is left of the command once more, and keeps what was
// found so far.
func (u unwrapped) then(toks []string) unwrapped {
	n := unwrap(toks)
	n.assigns = append(u.assigns, n.assigns...)
	n.values, n.writes = append(u.values, n.values...), append(u.writes, n.writes...)
	n.lost, n.reads, n.chdir = u.lost || n.lost, u.reads || n.reads, append(u.chdir, n.chdir...)
	return n
}

func unwrap(toks []string) (u unwrapped) {
	assigns := func() bool {
		a, ok := assigned(toks[0])
		if ok {
			u.assigns = append(u.assigns, a)
			toks = toks[1:]
		}
		return ok
	}
	pop := func() (first string) {
		if len(toks) > 0 {
			first, toks = toks[0], toks[1:]
		}
		return first
	}
	for changed := true; changed && len(toks) > 0; {
		before := len(toks)
		for len(toks) > 0 && (keywords[toks[0]] && pop() != "" || assigns()) {
		}
		if len(toks) == 0 {
			break
		}
		if len(toks) > 1 && (toks[0] == "repeat" || toks[0] == "function") { // zsh: repeat N command, function name { command
			toks = toks[2:]
			continue
		}
		if len(toks[0]) > 1 && toks[0][0] == '=' { // zsh: =name is the path of the program
			toks = append([]string{toks[0][1:]}, toks[1:]...)
		}
		name := path.Base(toks[0])
		values, wraps := wrapperWords[name]
		holder := "" // xargs -I: the word it puts what it reads in the place of
		if wraps {
			pop()
			u.reads = u.reads || name == "xargs"
		}
		for wraps && len(toks) > 0 {
			if (name == "env" || name == "sudo") && assigns() {
				continue
			}
			t := toks[0]
			if t == "--" {
				pop()
				break
			}
			if len(t) < 2 || t[0] != '-' {
				break
			}
			pop()
			var flag byte
			value := ""
			if key, v, ok := strings.Cut(t, "="); strings.HasPrefix(t, "--") {
				if value = v; !ok && longWithValue[key] {
					value = pop()
				}
				flag = map[string]byte{"--chdir": 'C', "--split-string": 'S', "--output": 'o'}[key]
			} else if i := strings.IndexAny(t[1:], values); i >= 0 {
				flag, value = t[i+1], t[i+2:]
				if value == "" && !(name == "timeout" && len(toks) < 2) {
					value = pop()
				}
			}
			if value != "" {
				u.values = append(u.values, value)
			}
			if name == "time" && flag == 'o' && value != "" {
				u.writes = append(u.writes, value)
			}
			if name == "xargs" && (flag == 'I' || flag == 'J') {
				holder = value
			}
			if name == "env" && value != "" {
				switch flag {
				case 'S':
					toks = append(strings.Fields(value), toks...)
				case 'C':
					u.chdir = append(u.chdir, value)
				}
			}
		}
		if holder != "" {
			toks = slices.Clone(toks)
			for i := range toks {
				toks[i] = strings.ReplaceAll(toks[i], holder, handedOver)
			}
		}
		if (name == "timeout" || name == "gtimeout") && len(toks) > 0 && duration.MatchString(toks[0]) {
			pop()
		}
		if wraps && len(toks) > 0 && leftover.MatchString(toks[0]) {
			u.lost = true
		}
		changed = len(toks) != before
	}
	u.toks = toks
	return u
}

var variable = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})`)

// expand fills in the variables a command set itself; one it does not know
// stays as it is.
func expand(text string, vars map[string]string) string {
	if !strings.Contains(text, "$") {
		return text
	}
	var b strings.Builder
	last := 0
	for _, at := range variable.FindAllStringIndex(text, -1) {
		v, ok := vars[strings.Trim(text[at[0]:at[1]], "${}")]
		if !ok || strings.HasPrefix(text[at[1]:], "[") { // zsh: $name[2,-1] is a piece of the value
			continue
		}
		b.WriteString(text[last:at[0]] + v)
		last = at[1]
	}
	return b.String() + text[last:]
}

// fillWords expands every word of a command; the shell splits one that stood
// outside quotes.
func fillWords(seg []token, vars map[string]string) (out []token, changed bool) {
	for _, t := range seg {
		v := expand(t.text, vars)
		if v == t.text {
			out = append(out, t)
			continue
		}
		changed = true
		_, assigns := assigned(t.text)
		if t.quoted || assigns || len(out) > 0 && out[len(out)-1].op {
			out = append(out, token{text: v})
			continue
		}
		for _, f := range strings.Fields(v) {
			out = append(out, token{text: f})
		}
	}
	return out, changed
}

var parameter = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-=+?])([^}]*)|[^}]*)\}`)

// spelled is the text a ${name...} most likely stands for: its value, else
// the default written in it.
func spelled(text string, vars map[string]string) string {
	for range 3 {
		if !strings.Contains(text, "${") {
			break
		}
		text = parameter.ReplaceAllStringFunc(text, func(p string) string {
			m := parameter.FindStringSubmatch(p)
			switch v := vars[m[1]]; {
			case v != "":
				return v
			case m[2] != "":
				return m[3]
			}
			return p
		})
	}
	return text
}

var (
	edited = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)(?:[%#/\[]|:[0-9 ($])`) // a value with a part cut off or replaced
	used   = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
)

// spellings are the texts a word may stand for: as written, with its ${...}
// filled, and each word written inside one.
func spellings(text string, vars map[string]string) []string {
	if !strings.Contains(text, "${") {
		return []string{text}
	}
	out := []string{text, spelled(text, vars)}
	for _, m := range parameter.FindAllStringSubmatch(text, -1) {
		if m[3] != "" {
			out = append(out, m[3])
		}
	}
	return out
}

// shellCall returns the command a shell is started with (-c), if it is.
func shellCall(toks []string) (command string, inline bool) {
	i := 1
	// a word with a space is the command, not an option
	for i < len(toks) && len(toks[i]) > 1 && (toks[i][0] == '-' || toks[i][0] == '+') && !strings.ContainsAny(toks[i], " \t\n") {
		t := toks[i]
		i++
		if t == "--" {
			break
		}
		long := strings.HasPrefix(t, "--")
		if t == "--rcfile" || t == "--init-file" || !long && strings.IndexByte("oO", t[len(t)-1]) >= 0 {
			i++ // an option with a value: -o pipefail, -euo pipefail
		}
		if !long {
			inline = inline || strings.Contains(t, "c")
		}
	}
	if inline && i < len(toks) {
		command = toks[i]
	}
	return command, inline
}
