package scanner

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// maskOpen starts the mark a masked value leaves: the rule's name, never the
// value, its length or a part of it.
const maskOpen = "[hidden by "

// Mark is what stands where rule hid a value.
func Mark(rule string) string { return maskOpen + rule + "]" }

var marks = regexp.MustCompile(regexp.QuoteMeta(maskOpen) + `[a-z]+\]`)

// MarkRunes counts the characters of s that are marks, not text.
func MarkRunes(s string) (n int) {
	for _, m := range marks.FindAllString(s, -1) {
		n += len(m)
	}
	return n
}

// guesses are the rules that know no key by its form and are often wrong: a
// video id, a commit, a checksum. uuid is none of them, a keyword names it.
var guesses = []string{"hex", "entropy"}

// MaskDoc hides in s, a section or a piece of one, the values that only a
// guess flags and keeps the rest. rules are the guesses it hid a value for.
// whole is the rule that wants all of s hidden, "" for none: a sure one, or a
// guess whose value may go on past what a mask would cover, or that stands in
// a text that NamesCredential.
func MaskDoc(s string) (out string, rules []string, whole string) {
	if off.Load() {
		return s, nil, ""
	}
	if rule := ScanDoc(s); rule != "" && !slices.Contains(guesses, rule) {
		return "", nil, rule
	}
	runs := split(s)
	if rule := cmp.Or(flag(s, runs, ScanDoc), torn(s, runs, ScanDoc)); rule != "" {
		return "", nil, rule
	}
	for _, r := range runs {
		if r.half != "" {
			return "", nil, r.half
		}
	}
	if out, rules = render(s, runs); len(rules) == 0 {
		return out, nil, ""
	}
	if TellsSecret(s) {
		return "", nil, rules[0]
	}
	return out, rules, ScanDoc(out)
}

// credential is the name of what a person makes up or copies by hand, whose
// value no rule knows by its form. "token" and "key" are not here: they are
// everywhere in notes about software.
var credential = regexp.MustCompile(`(?:^|[^\p{L}])(?:senhas?|passwords?|passwd|pwd|pass(?:phrase|code)s?|credentials?|credencia(?:l|is)|secrets?|segredos?|pins?|t?otp|2fa|mnemonic(?:s|[oa]s?)?|` +
	`(?:recovery|backup|access|security)` + apartBy + `(?:codes?|phrases?|words?)|(?:seed|secret)` + apartBy + `(?:phrases?|words?)|` +
	`(?:codigo|frase|palavra)s?` + apartBy + `(?:de` + apartBy + `(?:acesso|recuperacao|backup|seguranca)|semente|secret[ao]s?|seed))(?:[^\p{L}]|$)`)

const apartBy = `[^\p{L}\p{N}]{1,8}`

// NamesCredential reports that s speaks of a password, a PIN, a recovery code
// or the like, in Portuguese or English. It is no finding on its own: it says
// that what stands beside a guess may be a secret no rule sees.
func NamesCredential(s string) bool {
	return credential.MatchString(fold(s)) || credential.MatchString(fold(plain(s)))
}

// TellsSecret reports that a turn names a credential or tells one in a
// sentence. A guess in it may be that value, with more of it in the words
// around, so its line is no line to mask.
func TellsSecret(s string) bool { return spoken(s) || NamesCredential(s) }

// fold is s in small letters, without accents and invisible characters.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		switch {
		case r < 0x80:
			return r
		case unicode.In(r, unicode.Cf, unicode.Mn):
			return -1
		case strings.ContainsRune("áàâãä", r):
			return 'a'
		case strings.ContainsRune("éèêë", r):
			return 'e'
		case strings.ContainsRune("íìîï", r):
			return 'i'
		case strings.ContainsRune("óòôõö", r):
			return 'o'
		case strings.ContainsRune("úùûü", r):
			return 'u'
		case r == 'ç':
			return 'c'
		}
		return r
	}, s)
}

// MaskLine hides in l, one line of what a person said, the values that only a
// guess flags. ok is false when the line has to go whole. Torn and TellsSecret
// judge what a line cannot show.
func MaskLine(l string) (out string, ok bool) {
	if !slices.Contains(guesses, ScanTalk(l)) {
		return "", false
	}
	runs := split(l)
	if flag(l, runs, Scan) != "" || torn(l, runs, Scan) != "" {
		return "", false
	}
	out, rules := render(l, runs)
	return out, len(rules) > 0 && ScanTalk(out) == ""
}

// Torn looks for a value cut in two by a line end or the wall of a table
// cell: no one line of s shows it. rule flags one that shows only when its
// parts are read together, or without the markup inside it. lines are those that hold a value a guess flagged
// and what may be the rest of it, by their place in s, each with the rule.
func Torn(s string) (rule string, lines map[int]string) {
	if off.Load() {
		return "", nil
	}
	runs := split(s)
	if rule := flag(s, runs, Scan); rule != "" {
		return rule, nil
	}
	was := slices.Clone(runs)
	if rule := torn(s, runs, Scan); rule != "" {
		return rule, nil
	}
	lines = map[int]string{}
	n, from := 0, 0
	for i := 1; i < len(runs); i++ {
		a, b := &runs[i-1], &runs[i]
		n += strings.Count(s[from:a.lo], "\n")
		from = a.lo
		ra, rb := cmp.Or(a.rule, a.half), cmp.Or(b.rule, b.half)
		if a.last && ra != "" && rb != "" && (was[i-1].rule == "" || was[i].rule == "") {
			lines[n], lines[n+strings.Count(s[a.lo:b.lo], "\n")] = ra, rb
		}
	}
	return "", lines
}

// run is an unbroken run of characters that are no space.
type run struct {
	lo, hi int
	// Where the first character that shows starts and the last one ends.
	from, to int
	text     string // without the marks of markdown and the quotes around it
	rule     string // the guess that hides it, "" for none
	half     string // the guess that hides its neighbour, when this may be the rest
	gap      gap    // what stands between the run before it and this one
	first    bool   // of its line
	last     bool
	// The value the guess hit opens or ends the run, so it may go on in the
	// run before or behind.
	opens, ends bool
}

// alone reports that r is all its line holds.
func (r *run) alone() bool { return r.first && r.last }

type gap int

const (
	apart gap = iota // the start, a blank line, a new list item
	space
	cell
	line
)

var (
	markup = strings.NewReplacer("*", "", "`", "", "~", "", `\`, "", "|", "", `"`, "", "'", "", "<br>", "", "<br/>", "")
	// hidden is what plain takes out, at either end of a run.
	hidden = regexp.MustCompile("^(?:[*`~\\\\|\"']|<br/?>|\\p{Cf})+")
	behind = regexp.MustCompile("(?:[*`~\\\\|\"']|<br/?>|\\p{Cf})+$")
	// lead opens a line and is no part of its text.
	lead   = regexp.MustCompile(`^(?:>+|#|//|\|+)$`)
	item   = regexp.MustCompile(`^(?:[-*+]|\d{1,3}[.)])$`)
	scheme = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)
	// word is one a sentence is made of, by its letters.
	word = regexp.MustCompile(`^[(\[_]*(?:\p{Lu}?\p{Ll}+|\p{Lu}+)[)\]_]*[.,;:!?]*[)\]_]*$`)
)

func split(s string) []run {
	var out []run
	g := apart
	for lo := 0; lo < len(s); {
		if n := strings.IndexFunc(s[lo:], notSpace); n != 0 {
			if n < 0 {
				n = len(s) - lo
			}
			if c := strings.Count(s[lo:lo+n], "\n"); c > 0 {
				if len(out) > 0 {
					out[len(out)-1].last = true
				}
				switch {
				case c > 1:
					g = apart
				case g == space:
					g = line
				}
			}
			lo += n
			continue
		}
		n := strings.IndexFunc(s[lo:], unicode.IsSpace)
		if n < 0 {
			n = len(s) - lo
		}
		raw := s[lo : lo+n]
		opens := len(out) == 0 || out[len(out)-1].last
		switch text := plain(raw); {
		case item.MatchString(raw) && opens:
			g = apart
		case strings.Trim(raw, "|") == "" && g != apart:
			g = cell
		case text == "" || opens && lead.MatchString(raw):
		default:
			from, to := shown(raw)
			out = append(out, run{lo: lo, hi: lo + n, from: lo + from, to: lo + to, text: text, gap: g, first: opens})
			g = space
		}
		lo += n
	}
	if len(out) > 0 {
		out[len(out)-1].last = true
	}
	return out
}

// plain is what a reader sees of a run: no markup, and nothing invisible.
func plain(raw string) string {
	count(raw)
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, markup.Replace(raw))
}

// shown is where the first character of raw that plain keeps starts and where
// the last one ends.
func shown(raw string) (from, to int) {
	to = len(raw)
	if m := hidden.FindStringIndex(raw); m != nil {
		from = m[1]
	}
	if m := behind.FindStringIndex(raw); m != nil {
		to = m[0]
	}
	return from, to
}

// meter, set by a test, counts the bytes that are read: a mask must stay
// linear in its text.
var meter func(n int)

func count(s string) {
	if meter != nil {
		meter(len(s))
	}
}

func notSpace(r rune) bool { return !unicode.IsSpace(r) }

// flag names the guess that hits each run, in its place in s and as a reader
// sees it, without the markup inside it. It returns the sure rule that only
// the second reading shows, or "".
func flag(s string, runs []run, scan func(string) string) string {
	at := func(lo, hi int, rule string) {
		i, ok := slices.BinarySearchFunc(runs, lo, func(r run, lo int) int {
			switch {
			case r.hi <= lo:
				return -1
			case r.lo > lo:
				return 1
			}
			return 0
		})
		if !ok {
			return
		}
		r := &runs[i]
		r.rule = cmp.Or(r.rule, rule)
		r.opens = r.opens || lo <= r.from
		r.ends = r.ends || hi >= r.to
	}
	for _, loc := range hexRule.re.FindAllStringSubmatchIndex(s, -1) {
		if !hexRule.skip(s, loc[2], loc[3]) {
			at(loc[2], loc[3], "hex")
		}
	}
	for lo := 0; lo < len(s); {
		n := strings.IndexFunc(s[lo:], notToken)
		if n < 0 {
			n = len(s) - lo
		}
		if randomWord(s[lo : lo+n]) {
			at(lo, lo+n, "entropy")
		}
		lo += max(n, 1)
	}
	for i, r := range runs {
		if r.rule == "" && len(r.text) != r.hi-r.lo {
			switch rule := cmp.Or(scan(r.text), namedID(s[:r.lo], r.text)); {
			case rule == "" || rule == scan(s[r.lo:r.hi]):
			case !slices.Contains(guesses, rule):
				return rule
			default:
				runs[i].rule, runs[i].opens, runs[i].ends = rule, true, true
			}
		}
	}
	return ""
}

// namedID is the rule for an id that passes on its own, a UUID or a git
// sha, when a keyword before it names it as a credential.
func namedID(before, s string) string {
	for _, r := range []rule{docUUID, hexRule} {
		if r.re.MatchString(s) && named(before) {
			return r.name
		}
	}
	return ""
}

func notToken(r rune) bool { return !tokenRune(r) }

// torn looks for a value cut in two by a line end or the wall of a table
// cell, where a mask would cover one half. It hides the neighbour of a hidden
// run that reads like a piece of a token, notes the half behind a line end
// that cannot be told from a word, and returns the rule of two halves that
// make a secret only together. Over a blank line or from one list item to the
// next it hides both halves instead.
func torn(s string, runs []run, scan func(string) string) string {
	for i := 1; i < len(runs); i++ {
		grow(runs, i-1, i)
	}
	for i := len(runs) - 1; i > 0; i-- {
		grow(runs, i, i-1)
	}
	joined, parts, before := "", 0, ""
	for i := 1; i < len(runs); i++ {
		a, b := &runs[i-1], &runs[i]
		if !meet(a, b) || b.gap == space || a.rule != "" && b.rule != "" {
			if parts = 0; b.rule != "" && i+1 < len(runs) {
				grow(runs, i, i+1) // b may have been hidden just now
			}
			continue
		}
		if a.rule != "" || b.rule != "" {
			parts = 0
			if a.ends {
				halve(runs, i-1, 1)
			}
			if b.opens {
				halve(runs, i, -1)
			}
			continue
		}
		// A run alone on its line may be the middle of three.
		if parts == 0 || b.gap != line || !a.alone() {
			joined, parts, before = a.text, 1, s[:a.lo]
		}
		joined, parts = strings.TrimRight(joined[max(0, len(joined)-joinMax):], "_")+strings.TrimLeft(b.text, "_"), parts+1
		if len(joined) < minTokenLen {
			continue
		}
		if rule := namedID(before, joined); rule != "" {
			return rule
		}
		rule := scan(joined)
		if rule == "" || rule == scan(a.text) || rule == scan(b.text) {
			continue
		}
		if slices.Contains(guesses, rule) && !(piece(a.text) && piece(b.text) && (b.gap == line || min(len(a.text), len(b.text)) >= cellPiece)) {
			continue
		}
		if slices.Contains(guesses, rule) && b.gap == apart { // more often two ids of a list than one value: they go, the rest stays
			a.rule, b.rule, a.opens, a.ends, b.opens, b.ends = rule, rule, true, true, true, true
			parts = 0
			if i+1 < len(runs) {
				grow(runs, i, i+1)
			}
			continue
		}
		return rule
	}
	return ""
}

// halve notes, from the hidden run at i on, each free run that may hold more
// of its value: the one over the line end, and the next while each is alone
// on its line.
func halve(runs []run, i, step int) {
	rule := runs[i].rule
	for j := i + step; j >= 0 && j < len(runs); i, j = j, j+step {
		b, r := &runs[max(i, j)], &runs[j]
		part := head(r.text)
		if step < 0 {
			part = tail(r.text)
		}
		if b.gap != line || !meet(&runs[min(i, j)], b) || r.rule != "" || r.half != "" || !goesOn(r, part) {
			return
		}
		if r.half = rule; !r.alone() {
			return
		}
	}
}

// joinMax is how much of the lines before one is read together with it.
const joinMax = 256

// cellPiece is the least that two table cells or list items hold each to be
// read as one value: rows and lists are full of short ids.
const cellPiece = 8

// meet reports that a value could go on from a into b. Over a blank line, or
// from one list item or line of a diff to the next, only when each stands
// alone on its line.
func meet(a, b *run) bool {
	return (b.gap != apart || a.alone() && b.alone()) && !strings.ContainsAny(a.text[len(a.text)-1:], ".,;:!?)]}>") &&
		!strings.ContainsAny(b.text[:1], ".,;:!?([{<") && !scheme.MatchString(b.text)
}

func grow(runs []run, from, to int) {
	a, b := &runs[min(from, to)], &runs[max(from, to)]
	src, dst := &runs[from], &runs[to]
	if src.rule == "" || dst.rule != "" || !meet(a, b) || !piece(dst.text) && !solid.MatchString(dst.text) || (b.gap == space || b.gap == cell) && len(dst.text) < 4 {
		return
	}
	dst.rule, dst.opens, dst.ends = src.rule, true, true
}

// goesOn reports that part, the end of the free run r that touches a hidden
// value over a line end, may belong to it. A word in a line of words does not,
// nor does a label ("metadata:").
func goesOn(r *run, part string) bool {
	return strings.IndexFunc(part, func(c rune) bool { return c < unicode.MaxASCII && class(byte(c)) != 0 }) >= 0 &&
		!(word.MatchString(part) && (!r.alone() || strings.HasSuffix(r.text, ":"))) && !ticket.MatchString(part)
}

func head(s string) string {
	if i := strings.IndexFunc(s, notToken); i >= 0 {
		return s[:i]
	}
	return s
}

func tail(s string) string { return s[strings.LastIndexFunc(s, notToken)+1:] }

// ticket is the id of a plan item: DEMO-050d, DEMO-A1.
var ticket = regexp.MustCompile(`^[A-Z]{2,8}-[A-Z]{0,3}[0-9]{1,4}[a-z]?[0-9]?$`)

// solid is a piece of digits or capitals alone. Only beside a hidden value: on
// its own it is a date, a count or a word said loud.
var solid = regexp.MustCompile(`^(?:[0-9]{8,}|[A-Z]{8,})[)\]}>.,;:!?]*$`)

// piece reports a word that reads like a part of a random token: letters and
// digits mixed, or a capital behind the first letter.
func piece(s string) bool {
	s = strings.Trim(s, "()[]{}<>.,;:!?")
	if len(s) < 3 || strings.IndexFunc(s, notToken) >= 0 || word.MatchString(s) || ticket.MatchString(s) {
		return false
	}
	var letter, low, dig, inner bool
	for i := 0; i < len(s); i++ {
		c := class(s[i])
		letter = letter || c == clUpper || c == clLower
		low = low || c == clLower
		dig = dig || c == clDigit
		inner = inner || c == clUpper && i > 0
	}
	return letter && dig || inner && low
}

func render(s string, runs []run) (out string, rules []string) {
	var b strings.Builder
	from := 0
	for _, r := range runs {
		if r.rule == "" {
			continue
		}
		b.WriteString(s[from:r.lo])
		b.WriteString(Mark(r.rule))
		from = r.hi
		if !slices.Contains(rules, r.rule) {
			rules = append(rules, r.rule)
		}
	}
	b.WriteString(s[from:])
	return b.String(), rules
}
