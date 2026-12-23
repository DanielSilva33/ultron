package guard

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// mark stands around the number of a heredoc whose body was taken out.
const mark = "\x01"

var marker = regexp.MustCompile("\x01([0-9]+)\x01")

type heredoc struct {
	delim        string
	dash, quoted bool
	text         string
}

// scanner finds where quotes, comments, substitutions and heredocs end, the
// way a shell nests them. With docs set it also takes the heredoc bodies
// out of the text.
type scanner struct {
	s       string
	docs    *[]*heredoc
	pending []*heredoc
	out     strings.Builder
	copied  int
	unended bool   // a heredoc has no end
	odd     bool   // a heredoc delimiter is no plain word
	why     string // what else the shells read differently
	open    bool   // a quote has no end
	subs    int    // the $( ) around what is read
}

func (sc *scanner) at(i int, prefix string) bool {
	return i <= len(sc.s) && strings.HasPrefix(sc.s[i:], prefix)
}

// after returns the index after the next c, or the end of the text.
func (sc *scanner) after(c byte, i int) int {
	if i <= len(sc.s) {
		if j := strings.IndexByte(sc.s[i:], c); j >= 0 {
			return i + j + 1
		}
	}
	sc.open = true
	return len(sc.s)
}

// escaped returns the index after the next c that no backslash escapes.
func (sc *scanner) escaped(c byte, i int) int {
	for i < len(sc.s) && sc.s[i] != c {
		if sc.s[i] == '\\' {
			i++
		}
		i++
	}
	if i >= len(sc.s) {
		sc.open = true
		return len(sc.s)
	}
	return i + 1
}

func blank(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// joined notes a backslash-newline at i that glues two parts of one word: a
// shell reads the word they spell, a reader the parts.
func (sc *scanner) joined(i int) {
	if sc.at(i, "\\\n") && i > 0 && i+2 < len(sc.s) && !blank(sc.s[i-1]) && !blank(sc.s[i+2]) {
		sc.why = "a line that goes on (backslash, newline) in the middle of a word hides what the word spells. Put a space before the backslash, or write the word on one line."
	}
}

// dollar reads what a $ at i starts. body is the command of a $(...).
func (sc *scanner) dollar(i int, inQuotes bool) (end int, body string, command bool) {
	switch {
	case sc.at(i, "$(("):
		if j := sc.arith(i + 3); j > 0 {
			return j, "", false
		}
		fallthrough
	case sc.at(i, "$("):
		sc.subs++
		j := sc.code(i+2, ')')
		sc.subs--
		return min(j+1, len(sc.s)), sc.s[min(i+2, j):j], true
	case sc.at(i, "$["):
		return sc.square(i + 2), "", false
	case sc.at(i, "${"):
		return sc.brace(i+2, inQuotes), "", false
	case sc.at(i, "$'") && !inQuotes:
		return sc.escaped('\'', i+2), "", false
	}
	return i + 1, "", false
}

// arith returns the index after the )) of an arithmetic, 0 when what starts
// there is a subshell. A parenthesis in a quote or a substitution is none
// of its own.
func (sc *scanner) arith(i int) int {
	for depth := 2; i < len(sc.s); i++ {
		if j := sc.passed(i); j > i {
			i = j - 1
			continue
		}
		switch sc.s[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 1 {
				if sc.at(i, "))") {
					return i + 2
				}
				return 0
			}
		}
	}
	return 0
}

// passed returns the index after the quote, escape or substitution that
// starts at i, and i itself when none does.
func (sc *scanner) passed(i int) int {
	switch sc.s[i] {
	case '\\':
		sc.joined(i)
		return min(i+2, len(sc.s))
	case '\'':
		return sc.after('\'', i+1)
	case '"':
		return sc.quoted(i + 1)
	case '$':
		j, _, _ := sc.dollar(i, false)
		return j
	case '`':
		j, _ := sc.tick(i + 1)
		return j
	}
	return i
}

// square returns the index after the ] of a $[...], the arithmetic of old.
func (sc *scanner) square(i int) int {
	for depth := 1; i < len(sc.s); {
		if j := sc.passed(i); j > i {
			i = j
			continue
		}
		switch sc.s[i] {
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
		i++
	}
	sc.open = true
	return len(sc.s)
}

// tickEscape is what loses one backslash inside a `...`.
var tickEscape = regexp.MustCompile("\\\\([\\\\`$])")

// tick reads a `...` whose first byte is at i.
func (sc *scanner) tick(i int) (end int, body string) {
	end = sc.escaped('`', i)
	return end, tickEscape.ReplaceAllString(strings.TrimSuffix(sc.s[min(i, end):end], "`"), "$1")
}

func (sc *scanner) brace(i int, inQuotes bool) int {
	for i < len(sc.s) {
		switch c := sc.s[i]; {
		case c == '}':
			return i + 1
		case c == '\\':
			sc.joined(i)
			i += 2
		case c == '"':
			i = sc.quoted(i + 1)
		case c == '\'' && !inQuotes:
			i = sc.after('\'', i+1)
		case c == '$':
			i, _, _ = sc.dollar(i, inQuotes)
		case c == '`':
			i, _ = sc.tick(i + 1)
		default:
			i++
		}
	}
	sc.open = true
	return len(sc.s)
}

// quoted returns the index after the " that closes the one before i.
func (sc *scanner) quoted(i int) int {
	for i < len(sc.s) {
		switch sc.s[i] {
		case '"':
			return i + 1
		case '\\':
			sc.joined(i)
			i += 2
		case '$':
			i, _, _ = sc.dollar(i, true)
		case '`':
			i, _ = sc.tick(i + 1)
		default:
			i++
		}
	}
	sc.open = true
	return len(sc.s)
}

// code reads commands up to closer (0 for none) and returns its index, or
// the end of the text.
func (sc *scanner) code(i int, closer byte) int {
	s := sc.s
	start, word, cases := i, true, 0 // start of the simple command; may a word start here
	for i < len(s) {
		c := s[i]
		if closer != 0 && c == closer && !(c == ')' && cases > 0) {
			return i
		}
		switch {
		case c == '\n':
			i++
			if len(sc.pending) > 0 {
				i = sc.bodies(i)
			}
			start, word = i, true
		case c == ' ' || c == '\t' || c == '\r':
			i, word = i+1, true
		case c == '#' && word:
			j := len(s)
			if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
				j = i + n
			}
			if sc.subs > 0 && strings.ContainsAny(s[i:j], ")'\"`") {
				sc.why = "a comment inside $( ) that holds a bracket or a quote ends where each shell likes. Take the comment out of the $( )."
			}
			i = j
		case c == '\\' && sc.at(i+1, "\n"): // the line goes on: a # after it still starts a comment
			sc.joined(i)
			i += 2
		case c == '\\':
			i, word = i+2, false
		case c == '\'':
			i, word = sc.after('\'', i+1), false
		case c == '"':
			i, word = sc.quoted(i+1), false
		case c == '$':
			i, _, _ = sc.dollar(i, false)
			word = false
		case c == '`':
			i, _ = sc.tick(i + 1)
			word = false
		case c == '(':
			j := 0
			if sc.at(i, "((") {
				j = sc.arith(i + 2)
				if j > 0 && !arithmeticAfter(s[min(start, i):i]) {
					if strings.Contains(s[i:j], "<<") {
						sc.why = "a (( )) behind a word is an arithmetic to one shell and brackets to another, and the << in it a shift or a heredoc. Put it on a line of its own."
					}
					j = 0
				}
			}
			if j == 0 {
				j = sc.code(i+1, ')') + 1
			}
			i = j
			start, word = i, true
		case c == ')' || c == ';' || c == '|' || c == '&':
			i++
			start, word = i, true
		case sc.at(i, "<<<"):
			i, word = i+3, true
		case sc.at(i, "<<") && sc.docs != nil:
			if openIndex.MatchString(s[min(start, i):i]) {
				sc.why = "a << inside an open [ is a shift to bash and a heredoc to zsh. Close the bracket, or split the command."
			}
			i, word = sc.heredoc(i), true
		case c == '<' || c == '>':
			i, word = i+1, true
		default:
			j := i
			for j < len(s) && strings.IndexByte(" \t\r\n\\'\"$`();|&<>", s[j]) < 0 {
				j++
			}
			// {fd}> and {a,b} are words; a { with no } in its word opens a block in zsh
			if c == '{' && word && j < len(s) && !(j == i+1 && (blank(s[j]) || s[j] == ';')) && !strings.Contains(s[i:j], "}") && onlyKeywords(s[min(start, i):i]) {
				sc.why = "zsh reads a { glued to a word as the start of a block. Put a space after the {."
			}
			if w := s[i:j]; word && (w == "case" || w == "esac") && onlyKeywords(s[min(start, i):i]) {
				if m := caseHead.FindStringSubmatch(s[i:]); w == "case" && closer == ')' && (m == nil || m[1] != "") {
					sc.why = "a case inside brackets that is not written 'case WORD in PATTERN) ... esac' ends where each shell likes. Take it out of the brackets."
				}
				if w == "case" {
					cases++
				} else {
					cases = max(0, cases-1)
				}
			}
			i, word = max(j, i+1), false
		}
	}
	return len(s)
}

// arithmeticAfter says that a (( after these words is an arithmetic: at the
// start of a command, or as the head of a for loop.
func arithmeticAfter(s string) bool {
	s = strings.TrimSuffix(strings.TrimRight(s, " \t"), "for")
	return !slices.ContainsFunc(strings.Fields(s), func(w string) bool {
		_, wraps := wrapperWords[w] // time (( )) is one too; after another wrapper no shell takes a subshell
		return !keywords[w] && !wraps && !strings.HasPrefix(w, "-")
	})
}

var (
	// caseHead is the start of a case as both shells read it; its group is an
	// esac in the place of the first pattern, where only bash ends the case.
	caseHead = regexp.MustCompile(`^case[ \t]+[^ \t\n;|&()<>]+[ \t\n]+in([ \t\n]+esac)?[ \t\n;)]`)
	// openIndex: the command so far ends inside the [ ] of name[...
	openIndex = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*\[[^\]]*$`)
)

// plainDelimiter is a heredoc delimiter that zsh and bash read alike.
var plainDelimiter = regexp.MustCompile(`^(\\?[A-Za-z0-9_.+:@%,/^-]+|'[A-Za-z0-9_.+:@%,/^ -]+'|"[A-Za-z0-9_.+:@%,/^ -]+")$`)

// onlyKeywords: a reserved word may stand behind these words. Which wrapper
// lets one, and with which option, each shell says; here every one does.
func onlyKeywords(s string) bool {
	last := ""
	return !slices.ContainsFunc(strings.Fields(s), func(w string) bool {
		_, wraps := wrapperWords[w]
		ok := keywords[w] || wraps || w == "repeat" || last == "repeat" || last != "" && w[0] == '-'
		last = w
		return !ok
	})
}

// heredoc reads a << at i and its delimiter, and puts a marker in the place
// of the delimiter.
func (sc *scanner) heredoc(i int) int {
	s, j := sc.s, i+2
	if sc.at(j, mark) {
		return j
	}
	h := &heredoc{dash: sc.at(j, "-")}
	if h.dash {
		j++
	}
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	first := j
	for j < len(s) && strings.IndexByte(" \t\r\n;&|<>()`", s[j]) < 0 {
		switch c := s[j]; c {
		case '\'', '"':
			k := sc.after(c, j+1)
			h.delim += strings.TrimSuffix(s[j+1:k], string(c))
			j, h.quoted = k, true
		case '\\':
			h.delim += s[j+1 : min(j+2, len(s))]
			j, h.quoted = j+2, true
		default:
			h.delim += string(c)
			j++
		}
	}
	if j == first {
		return i + 2
	}
	j = min(j, len(s))
	sc.odd = sc.odd || !plainDelimiter.MatchString(s[first:j])
	sc.out.WriteString(s[sc.copied:i+2] + mark + strconv.Itoa(len(*sc.docs)) + mark)
	sc.copied = j
	sc.pending = append(sc.pending, h)
	*sc.docs = append(*sc.docs, h)
	return j
}

// bodies takes the bodies of the pending heredocs, whose first line is at i.
func (sc *scanner) bodies(i int) int {
	s := sc.s
	sc.out.WriteString(s[sc.copied:i])
	for _, h := range sc.pending {
		start, ended := i, false
		for i < len(s) && !ended {
			j := len(s)
			if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
				j = i + n
			}
			line := s[i:j]
			if h.dash {
				line = strings.TrimLeft(line, "\t")
			}
			if ended = line == h.delim; ended {
				h.text = s[start:i]
			}
			for k := i; !h.quoted && k < j; k++ { // the shell joins the lines of the body before it looks for the end
				if s[k] == '\\' {
					sc.joined(k)
					k++
				}
			}
			i = min(j+1, len(s))
		}
		if !ended {
			h.text, sc.unended = s[start:], true
		}
	}
	sc.pending, sc.copied = nil, i
	return i
}

// splitHeredocs takes the heredoc bodies out of a command into docs. hidden
// is why what follows one cannot be read: it does not end, or the shells do
// not agree on where.
func splitHeredocs(command string, docs *[]*heredoc) (code, hidden string) {
	sc := &scanner{s: command, docs: docs}
	sc.code(0, 0)
	switch {
	case sc.why != "":
		return "", sc.why
	case sc.odd:
		return "", "a heredoc delimiter that is not a plain word hides where it ends. Use a plain one: <<'EOF'"
	case sc.unended || len(sc.pending) > 0:
		return "", "a heredoc that does not end hides what follows it. End it on a line of its own."
	}
	return sc.out.String() + command[sc.copied:], ""
}

// substitutions are the commands that a heredoc with an unquoted delimiter,
// a ${...} or a $((...)) runs, however deep: quotes and # are plain text
// there.
func substitutions(text string) (out []string) {
	sc := &scanner{s: text}
	for i := 0; i < len(text); {
		switch text[i] {
		case '\\':
			i += 2
		case '$':
			end, body, command := sc.dollar(i, true)
			if command {
				out = append(out, body)
			} else {
				out = append(out, within(text[i:end])...)
			}
			i = end
		case '`':
			var body string
			i, body = sc.tick(i + 1)
			out = append(out, body)
		default:
			i++
		}
	}
	return out
}

// within are the substitutions inside a ${...} or a $((...)).
func within(text string) []string {
	if strings.HasPrefix(text, "${") || strings.HasPrefix(text, "$((") || strings.HasPrefix(text, "$[") {
		return substitutions(text[2:])
	}
	return nil
}
