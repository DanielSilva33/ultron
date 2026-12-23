package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Harvest: memory rows a model read out of what a person typed. No human
// passes them, so code bounds what they may be.
const (
	OriginHarvester = "harvester"
	LinkContradicts = "contradicts"
	SourceHarvested = "harvested" // what a reader is shown as the row's source

	// KindCorrection is a harvest kind only: it is stored as a fact,
	// under the tag of the same name.
	KindCorrection = "correction"

	// TagProven marks a harvested row whose quote is the person's own words,
	// whole (QuoteIn). It lends the row no trust.
	TagProven = "proven"

	HarvestRowsPerPass    = 8
	HarvestPerProjectDay  = 30
	HarvestTurnsPerPass   = 200
	harvestBatchTagPrefix = "batch-"
	quoteWords            = 4 // a replay has its own floor, QuoteShaped
	quoteRunes            = 20
	quoteSaying           = 2   // different words that are more than a yes
	pasteRun              = 3   // lines
	typedRunes            = 600 // of a run: more reads as a pasted paragraph

	ReasonAuthority  = "authority"
	ReasonLint       = "injection"
	ReasonInDocs     = "in_docs"
	ReasonNoQuote    = "no_quote"
	ReasonOverBudget = "over_budget"
)

// CutMark is the line the edge leaves where it took out what nobody typed.
// It is plain words: the edge's own rules must not read it as code.
const CutMark = "[cut] text nobody typed"

var (
	HarvestKinds   = []string{KindDecision, KindPreference, KindCorrection, KindFact, KindEpisode}
	harvestBatchRE = regexp.MustCompile(`^[0-9a-f]{12}$`)
	blankLine      = regexp.MustCompile(`\n\s*\n`)
)

// Harvested reports a memory a model wrote, or an import of one.
func (m Memory) Harvested() bool {
	return m.Origin == OriginHarvester || m.ClaimedOrigin == OriginHarvester
}

func ValidHarvestBatch(id string) bool { return harvestBatchRE.MatchString(id) }

// HarvestTag is the tag every row of a batch carries: what undo finds it by.
func HarvestTag(batch string) string { return harvestBatchTagPrefix + batch }

// QuoteProves reports a quote that is long enough and says something. A yes
// ("pode seguir", "go ahead with that and tell me when it is done") stands in
// what the operator typed and would anchor any body.
func QuoteProves(quote string) bool {
	words, runes := quoteSize(quote)
	return QuoteShaped(quote) && words >= quoteWords && runes >= quoteRunes && saying(quote) >= quoteSaying
}

// QuoteShaped is all a replay asks of a journaled quote. Its numbers are
// frozen: raised, they would refuse lines the journal already holds, and a
// rebuild from zero would stop there.
func QuoteShaped(quote string) bool {
	words, runes := quoteSize(quote)
	return words >= 4 && runes >= 20
}

func quoteSize(quote string) (words, runes int) {
	q := foldSpace(quote)
	for _, w := range strings.Fields(q) {
		if strings.ContainsFunc(w, wordRune) {
			words++
		}
	}
	return words, utf8.RuneCountInString(q)
}

// QuoteIn reports whether quote proves something and stands word for word in
// what the operator typed, in a sentence that is his own. Only the whitespace may
// differ. The sentence it stands in is read too: a quote that leaves out the
// words before it in its clause, or stands in a question, proves nothing. In
// a turn with a yes, only a rule for later or what he says after a "but"
// proves: the rest may be what he said yes to, once. What he takes back in
// the same breath proves nothing.
func QuoteIn(quote string, said []string) bool {
	q := foldSpace(quote)
	if fq := foldAccents(q); !QuoteProves(q) || yesRE.MatchString(fq) || strictYes.MatchString(fq) {
		return false
	}
	for _, s := range said {
		runs, yes := typedRuns(s)
		for n, run := range runs {
			i := stands(q, run)
			if i < 0 {
				continue
			}
			left, right := foldAccents(run[:i]), foldAccents(run[i+len(q):])
			after, next := right, ""
			if end := sentenceStop.FindStringIndex(right); end != nil {
				after, next = right[:end[0]], right[end[1]:]
			}
			if n+1 < len(runs) {
				next += "\n" + runs[n+1]
			}
			if takenBack(q, after, next) {
				continue
			}
			if ends := sentenceStop.FindAllStringIndex(left, -1); ends != nil {
				left = left[ends[len(ends)-1][1]:]
			}
			asks := strings.HasSuffix(q, "?")
			if end := sentenceStop.FindStringIndex(right); end != nil {
				asks, right = asks || strings.Contains(right[end[0]:end[1]], "?"), right[:end[0]]
			}
			lead := left
			if ends := clauseEnd.FindAllStringIndex(left, -1); ends != nil {
				lead = left[ends[len(ends)-1][1]:]
			}
			words := strings.FieldsFunc(lead, func(r rune) bool { return !wordRune(r) })
			if asks || !leadsIn(words) {
				continue
			}
			rule := Standing(q) && !onceRE.MatchString(standingRE.ReplaceAllString(left+" "+foldAccents(q)+" "+right, " "))
			but := slices.ContainsFunc(words, func(w string) bool { return butWords[w] })
			if !yes || rule || but {
				return true
			}
		}
	}
	return false
}

// QuotedSentences is every whole sentence of what the operator typed that the quote
// stands in, one a line and each once: what a quote cut short would leave out.
func QuotedSentences(quote string, said []string) string {
	var out strings.Builder
	q := foldSpace(quote)
	if q == "" {
		return ""
	}
	for _, s := range said {
		for _, run := range blankLine.Split(s, -1) {
			run = foldSpace(run)
			stops := append(sentenceStop.FindAllStringIndex(run, -1), []int{len(run), len(run)})
			from, given, k := 0, 0, 0 // the sentence's start, the end of what is written, the stop it ends on
			for at := 0; ; {
				i := stands(q, run[at:])
				if i < 0 {
					break
				}
				i += at
				at = i + len(q)
				for ; stops[k][1] <= i && k < len(stops)-1; k++ {
					from = stops[k][1]
				}
				end := k
				for stops[end][0] < at && end < len(stops)-1 {
					end++
				}
				if stops[end][0] > given {
					given = stops[end][0]
					out.WriteString(run[from:given] + "\n")
				}
			}
		}
	}
	return out.String()
}

// typedRuns is each run of non-blank lines, on one line, and whether the turn
// holds a yes. A run of pasteRun or more reads as a short paste and is left
// out, and so is one the edge cut something out of, one of more than
// typedRunes, and what a line that ends on a colon announces: the rest of its
// run and the run after it. A list the operator typed by hand and a long dictated
// prompt go with them.
func typedRuns(s string) (runs []string, yes bool) {
	yes = strictYes.MatchString(foldAccents(s))
	told := func(l string) bool { return strings.HasSuffix(l, ":") }
	var run []string
	cut, announced := false, false
	for _, l := range append(strings.Split(s, "\n"), "") {
		if l = foldSpace(l); l != "" {
			run, cut = append(run, l), cut || strings.Contains(l, CutMark)
			continue
		}
		if len(run) == 0 {
			continue
		}
		last := len(run) - 1
		r, pasted := strings.Join(run, " "), announced || slices.ContainsFunc(run[:last], told)
		if yes = yes || answers(strings.Join(run, "\n")); len(run) < pasteRun && !cut && !pasted && utf8.RuneCountInString(r) <= typedRunes {
			runs = append(runs, r)
		}
		run, cut, announced = nil, false, told(run[last])
	}
	return runs, yes
}

// stands is where q stands in s on a word's edge at both ends, or -1.
func stands(q, s string) int {
	for from := 0; ; {
		i := strings.Index(s[from:], q)
		if i < 0 {
			return -1
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(s[:i])
		after, _ := utf8.DecodeRuneInString(s[i+len(q):])
		first, size := utf8.DecodeRuneInString(q)
		last, _ := utf8.DecodeLastRuneInString(q)
		if !(wordRune(before) && wordRune(first)) && !(wordRune(after) && wordRune(last)) {
			return i
		}
		from = i + size
	}
}

// FoldQuote is a quote as a row's evidence holds it: one line.
func FoldQuote(q string) string { return foldSpace(q) }

func foldSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
