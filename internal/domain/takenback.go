package domain

import "strings"

// A rule taken back in the same breath. The form is read, not a list of
// cases: a refusal of what was just said, after it. The refusal points back
// ("forget it", "deixa pra la") or says that all stays as it was, and it ends
// there: "never mind the time it takes" and "nao esquece disso" go on to
// something else and take nothing back. Text is folded, and a mark is a comma
// of its own.
const (
	backTurn = `(?:no|nah|nope|hm+|wait|hold on|actually|sorry|on second thoughts?|nao|espera|pera|perai|pera ai|na verdade|pensando bem|melhor|ou melhor|quer dizer|ah|opa)`
	backEnd  = `(?: ,|$| (?:no|nao|leave|keep|forget|scratch|never ?mind|it is|let it|deixa|esquece|melhor|fica|ta bom|continua)\b)`
	backGoes = `(?: ,|$| (?:no|it|it's|that|that's|this|let|let's|leave|keep|forget|ignore|do|use|we|i|the|make|never ?mind|go|undo|revert|scratch|stay|put|wait|actually)\b)`
	backWhat = `(?:(?:that|this|the|ess[ea]|est[ea]|a|o) (?:part|one|idea|rule|last \w+|parte|ideia|regra)|it|that|this|all (?:of )?(?:it|that|this)|(?:what|everything) i (?:just )?(?:said|told you)|isso|isto|tudo isso|(?:o|tudo) que (?:eu )?(?:acabei de )?(?:falei|disse|falar|dizer))`
)

var (
	// Said of the words before it, whatever leads in.
	backSaid = late(`\b(?:(?:(?:forget|scratch|strike)(?: about)? it|(?:scratch|strike) that|esquec[ea] (?:isso|isto))\b|(?:forget|esquec[ea]|scratch|strike|risca|risque)(?: about)? ` + backWhat + backEnd +
		`|never ?mind(?: (?:it|that|about (?:it|that)))?` + backEnd +
		`|deix[ae] (?:isso |quieto |tudo )?(?:pra|para|p) la\b|changed my mind\b|misspoke\b|falei errado\b|me enganei\b|mudei de ideia\b|take (?:it|that|this) back\b|(?:retiro|retirando) (?:isso|o que)\b)`)
	// The sounds of a mind that changes. Alone they are enough: nobody goes on
	// with a rule through a "hold on" or a "nao, nao".
	backStop = late(`\b(?:nah|nope|on second thoughts?|(?:oh|hm+|wait|hold on|hang on)(?: ,)? (?:no|nah)\b|(?:oh|ah|well|hm+|actually|no)(?: ,)? (?:no|nah|never ?mind)` + backGoes +
		`|actually(?: ,)? (?:keep|leave|forget|stay|skip)\b|(?:na verdade|quer dizer|ah|hum+|opa|perai?)(?: ,)? (?:nao|melhor nao|deix[ae]r?|mantem|volta|fica|esquece)\b` +
		`|(?:hold|hang) on` + backGoes + `|no(?: ,)? (?:wait|keep|leave|let|forget|ignore|undo|revert|go back|stay|(?:that|it|this)(?: is| was|'s))\b` +
		`|(?:ah|oh|hum+|ih|opa|pera|perai|espera|nao)(?: ,)? nao\b|nao(?: ,)? (?:espera|pera|perai)\b|perai?\b|pensando (?:bem|melhor)\b|melhor (?:deixar|manter|voltar)\b|melhor nao` + backEnd +
		`|deix[ae] quieto\b)`)
	// A turn against what was just said, then a no or "as it was".
	backTo = late(`(?: ,|\b` + backTurn + `(?: ,)?) (?:esquec[ea]|cancel[ae]?|deix[ae]|forget it)` + backEnd +
		`|\b` + backTurn + `(?: ,)? (?:(?:just|so|then|entao|so) )?(?:` +
		`(?:leave|keep|let) (?:\w+ ){1,4}(?:as|the way|like|how) (?:\w+ ){1,2}(?:is|are|was|were)\b|(?:ignore|disregard|ignor[ea]|desconsider[ea]) (?:me|` + backWhat[3:] + backEnd + `|(?:leave|drop|skip|cancel) (?:it|that|this)(?: (?:alone|be|out))?` + backEnd +
		`|(?:let(?:'s| us|s)|do)? ?not(?: (?:do|bother|change|touch)(?: with)?(?: (?:it|that|this|anything))?)?` + backEnd +
		`|(?:deix[ae]|fica) (?:\w+ ){0,4}(?:como|do jeito que|assim|quiet[oa])\b|(?:nao )?precisa(?: mais)?(?: disso)?` + backEnd +
		`|nao (?:faz|faca|mud[ae]|mex[ea])(?: mais)?(?: (?:isso|nada|nisso))?` + backEnd + `)` +
		`|\b(?:wait|hm+|actually|sorry|on second thoughts?|espera|pera|perai|pera ai|na verdade|pensando bem|melhor|ah)(?: ,)? (?:no|nah|nope|nao)` + backEnd +
		`|\b(?:no|nao)(?: ,)? (?:wait|espera|pera|perai)\b`)
	// One of these before it governs it: "never forget that", "there is no wait".
	backHeld = wordSet("never not to and or nor will would must should if is are was be has have with need nunca nem e ou que se pra para")
	// "No" that counts or shrugs refuses nothing.
	backNone = late(`\bno (longer|more|less|fewer|later|earlier|matter|one|need|other)\b`)
	markRun  = late(`[^\pL\pN\s'’]+(?:\s|$)|\s[^\pL\pN\s]+\s`)
)

// backNext is how many words may stand between the end of a sentence and a
// taking back in the next one: "Ah, quer saber, esquece isso."
const backNext = 3

// takenBack reports that what the operator said right after the quote, or in the later
// part of the quote itself, takes it back. after is the rest of its sentence,
// next what he typed behind that.
func takenBack(quote, after, next string) bool {
	flat := func(s string) string {
		return backNone.ReplaceAllString(foldSpace(contract.Replace(markRun.ReplaceAllString(strings.ReplaceAll(foldAccents(s), "’", "'"), " , ")+" ")), "none $1")
	}
	count := func(s string) []string { return strings.FieldsFunc(s, func(r rune) bool { return !wordRune(r) }) }
	own := flat(quote + " " + after)
	text := foldSpace(own + " , " + flat(next))
	for _, re := range []*lateRE{backSaid, backStop, backTo} {
		for from := 0; from < len(text); {
			at := re.FindStringIndex(text[from:])
			if at == nil {
				break
			}
			start := from + at[0]
			from = start + max(at[1]-at[0], 1)
			before := count(text[:start])
			if len(before) < quoteWords || backHeld[before[len(before)-1]] {
				continue
			}
			if start > len(own) && len(count(text[len(own):start])) > backNext {
				continue
			}
			return true
		}
	}
	return false
}
