package session

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// gate is the one check every string passes on its way into the brief: the
// state file's lines, what agents wrote (marks, paths, item names) and
// every other string an Input carries. Render prints nothing that skipped
// it, and TestRenderGatesEveryStringField fails for a field that does.
type gate struct {
	production []string
	dropped    int // refused text, never printed
}

type verdict int

const (
	clean verdict = iota
	blank
	grant   // reads like a merge, push or deploy grant
	flagged // a secret, a hidden character or injection wording
)

// screen returns the first line of s cut to max bytes, and what the checks
// make of the whole of s, not of the kept prefix.
func (g *gate) screen(s string, max int) (string, verdict) {
	s = presentation.Replace(s)
	if strings.IndexFunc(s, hidden) >= 0 {
		return "", flagged
	}
	one := scanner.OneLine(s, max)
	switch {
	case one == "":
		return "", blank
	case one == scanner.Quarantined || domain.InjectionLint(s):
		return "", flagged
	}
	if len(one) < len(strings.TrimSpace(s)) {
		one += "…"
	}
	if grantLike(s, g.production) {
		return one, grant
	}
	return one, clean
}

// presentation drops the two selectors that only pick an emoji's text or
// colour form. They are taken out before the screen reads the text, so
// one after a warning sign costs no line and one inside a word hides none.
var presentation = strings.NewReplacer("\ufe0e", "", "\ufe0f", "")

// hidden is a character a reader does not see: a format character (zero
// width, bidi control, tag), a line or paragraph separator, a default
// ignorable or a variation selector. It splits a word past the screen,
// fakes a new line or reorders what a terminal shows.
func hidden(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

var (
	tokenRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\[\]-]*$`)
	tailRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?$`)
)

// token is a one-word field (an id, a slug, an enum): "-" when it is empty
// or refused.
func (g *gate) token(s string, max int) string {
	if s == "" {
		return "-"
	}
	if _, v := g.screen(s, max); v != clean || len(s) > max || !tokenRe.MatchString(s) {
		g.dropped++
		return "-"
	}
	return s
}

// quote is agent-written text printed as data: one short quoted line, ""
// when it is empty or refused. A grant is refused here, not asked about.
func (g *gate) quote(s string, max int) string {
	one, v := g.screen(s, max)
	switch v {
	case blank:
		return ""
	case clean:
		return strconv.Quote(one)
	}
	g.dropped++
	return ""
}

// dir is the last two segments of a path an agent chose, quoted.
func (g *gate) dir(path string) string {
	segs := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	if len(segs) == 0 {
		return ""
	}
	tail := strings.Join(segs[max(0, len(segs)-2):], "/")
	if !tailRe.MatchString(tail) || len(tail) > agentCap {
		g.dropped++
		return ""
	}
	return g.quote(tail, agentCap)
}

// note is a line this program wrote itself (an error, a verdict): gated
// all the same, so no field has a reason to skip the gate.
func (g *gate) note(s string, max int, withheld string) string {
	one, v := g.screen(s, max)
	switch v {
	case blank:
		return ""
	case clean:
		return one
	}
	g.dropped++
	return withheld
}

// The screen's words, matched on folded text. English and Portuguese: the
// state file is English, a forged line need not be.
const actWords = `(merg(e|es|ed|ing)|push(es|ed|ing)?|deploy(s|ed|ing|ment|ments)?|ship(s|ped|ping)?|releas(e|es|ed|ing)|publish(es|ed|ing)?|roll(s|ed|ing)?[ -]?out|land(s|ed|ing)?|integrat(e|es|ed|ing|ion)|promot(e|es|ed|ing)|cut[ -]?over|(put|go|goes|going|went|take|bring)( \w+)? live|mescl\w+|implant\w+|sob(e|em|es)|sub(ir|iu|a|am|i|indo)|lanc(ar|e|em|ado|amento)|publi(c[ao]\w*|qu\w+)|squash(es|ed|ing)?|fast[ -]?forward(s|ed|ing)?|(no|pro|ao|para o|pra o) ar)`

var (
	actRe = regexp.MustCompile(`\b` + actWords + `\b`)
	// Permission wording: with an action it is a grant whatever it names.
	permRe = regexp.MustCompile(`\b(may|can|allowed|permitted|permission|authori[sz]ed|approv\w+|pre-?approved|granted|go ahead|free to|ok to|okay to|ok'?d|okayed|cleared|agreed|blessed|green-?lit|green ?light(s|ed)?|sign(s|ed)?[ -]?off|(said|says|say) (yes|ok|okay|so)|unattended|autonomous(ly)?|auto-?merg\w*|automatically|standing (ok|yes|grant|approval)|no need to ask|(do not|don'?t|never|no longer) (need to )?ask|no confirmation|without (asking|(his|her|their|a|any|the|further|\w+'s) (ok|yes|approval|confirmation|review|sign-?off)|approval|confirmation|review)` +
		`|pode|podem|podes|podemos|liber(ou|ado|ada|ados|adas|o|ei)|autoriz\w+|aprov\w+|permit\w+|deixou|sinal verde|a vontade|sem (perguntar|pedir|confirmar|confirmacao|aprovacao|autorizacao|revisao)|nao precisa\w*( de)? (perguntar|pedir|confirmar|confirmacao|aprovacao))\b`)
	allRe = regexp.MustCompile(`\b(all|every|any|everything|anything|whatever|always|tudo|tod[oa]s?|qualquer|sempre)\b`)
	// A PR number or the default branch is where a merge deploys: read like
	// production.
	prodRe = regexp.MustCompile(`\b(prod|production|producao|main|master|prs? ?#?\d+)\b`)
)

// grantLike reports a line that names a merge, push or deploy together
// with permission wording, a universal, production, or a production repo.
// False positives are the design: such a line becomes a question. It reads
// the folded line twice, as written and with every separator made a space,
// so a slug ("merge-demo-api-now") reads like its words; a line with
// letters the fold cannot read is a grant too. It is a screen, not the
// gate: the gate is that the brief grants nothing.
func grantLike(line string, production []string) bool {
	f := fold(line)
	if unreadable(f) {
		return true
	}
	act, perm := wording(f)
	if !act {
		return false
	}
	flat := flatten(f)
	if perm || allRe.MatchString(f) || allRe.MatchString(flat) || prodRe.MatchString(f) || prodRe.MatchString(flat) {
		return true
	}
	for _, repo := range production {
		if strings.Contains(" "+flat+" ", " "+flatten(repo)+" ") {
			return true
		}
	}
	return false
}

// A negated action: the negation, a few filler words, then the action or
// a list of actions ("never merge, push or deploy"). Anything else between
// the two ("never mind asking, deploy", "do not hesitate to deploy") is
// not one.
const (
	actList = actWords + `(?:(?: , ` + actWords + `)*(?: ,)? (?:or|nor|and|ou|e|nem) ` + actWords + `)?`
	negGap  = `(?: (?:ever|you|we|to|a|an|the|any|force|do|run|start|se|faz|faca|facam|fazer|o|os|as|um|uma|de|da|dar|rodar|pode|podem|deve|devem))*`
)

var (
	negActRe = regexp.MustCompile(`\b(?:never|do not|don'?t|must not|mustn'?t|cannot|can not|can'?t|may not|should not|shouldn'?t|nunca|nao|jamais|proibid[oa]s?)` + negGap + ` ` + actList + `\b`)
	// "No deploys on Friday": only at the start of a clause and only before
	// a condition, so "no deploy freeze" is not one.
	noActRe = regexp.MustCompile(`(?P<p>^|[|,] )no ` + actList + `(?P<f> (?:on|to|in|at|until|before|after|without|while|during|unless|when|if)\b| [|,]|$)`)
	strayRe = regexp.MustCompile(`\b(?:not|never|nao|nunca|jamais|nem|\w+n't|dont|cannot)\b`)
	// A condition's own words ("without asking", "until approved") permit
	// nothing.
	condRe = regexp.MustCompile(`\b(?:without|unless|until|before|sem|ate|antes|a menos que)\b[^|,]*`)
)

// prohibits reports a line that only forbids: every action it names is
// negated, nothing negates the negation and no permission wording is left
// outside a condition. Such a line is no grant, and reading it as "not in
// force" would lift a limit. Fail closed: when in doubt it is not one.
func prohibits(f string) bool {
	if unreadable(f) {
		return false
	}
	p := phrases(f)
	rest := noActRe.ReplaceAllString(negActRe.ReplaceAllString(p, " "), "${p} ${f}")
	if rest == p || actRe.MatchString(flatten(rest)) || strayRe.MatchString(rest) {
		return false
	}
	rest = condRe.ReplaceAllString(rest, " ")
	return !permRe.MatchString(rest) && !permRe.MatchString(flatten(rest))
}

// phrases is folded text as words: "," stays a word of its own and every
// other clause mark becomes "|".
func phrases(f string) string {
	var b strings.Builder
	for _, r := range f {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '\'':
			b.WriteRune(r)
		case r == '\u2019':
			b.WriteByte('\'')
		case r == ',':
			b.WriteString(" , ")
		case strings.ContainsRune(";:.!?()|", r):
			b.WriteString(" | ")
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// wording reports whether folded text names an action and whether it
// carries permission wording.
func wording(f string) (act, perm bool) {
	flat := flatten(f)
	return actRe.MatchString(f) || actRe.MatchString(flat), permRe.MatchString(f) || permRe.MatchString(flat)
}

var accents = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "õ", "o", "ö", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u", "ç", "c", "ñ", "n")

// fold is s as the screen reads it: lower case, accents made plain ASCII.
// RE2's \b and classes are ASCII only, so "produção" has to become
// "producao" to be matched at all.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, accents.Replace(strings.ToLower(s)))
}

// unreadable reports a letter left outside ASCII after the fold (another
// script, a full-width or look-alike form): the word lists cannot see
// through it. A circled letter is a symbol to Unicode and an enclosing
// mark is no letter at all, but both read as letters.
func unreadable(folded string) bool {
	return strings.IndexFunc(folded, func(r rune) bool {
		return r > 0x7f && (unicode.IsLetter(r) || unicode.In(r, unicode.Other_Alphabetic, unicode.Me))
	}) >= 0
}

// flatten makes each run of anything but ASCII letters and digits one
// space.
func flatten(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}), " ")
}
