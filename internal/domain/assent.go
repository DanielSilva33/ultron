package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// assentWords are the words a yes is made of, in English and Portuguese and
// without accents: the yes, what points at the other's words ("that", "the
// plan"), the act the operator lets go on, "tell me when", and the words between. None
// says what was settled. A "never" or an "always" does, and is not here; nor is
// a word of strictYes, which no quote that counts can hold.
var assentWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`
sure fine great good perfect nice cool right correct exactly agree approve please thanks thank
no not don doesn didn isn problem worries absolutely definitely certainly awesome claude ultron
go goes going ahead do does did done doing continue proceed keep start finish finished ready move forward carry follow following resume again
merge merged merging deploy deployed deploying push pushed pushing publish release ship pr prs
tell let lets know inform notify update ping report show say said see look send back
it its that this those these they them there then the an and or but so as at by for from in into of off on out to up with
when while until once after before if is are was were am be been being will would can could should may might must
me my mine we us our you your yours he his she her
just also too now next here all any both each everything anything something some way same one ones two three first second third last
plan plans idea option options choice suggestion suggestions suggested suggest recommendation recommendations recommended recommend
proposal proposed propose approach thing things stuff step steps task tasks work works working
think want like need sounds sound looks seems make makes get got have has had ve re ll

claro certo certa perfeito perfeita otimo otima bom boa bem isso isto esse essa este esta aquilo aquele aquela
nesse nessa neste nesta desse dessa deste desta disso disto nisso ai aqui la ali nao problema favor obrigado obrigada valeu chat certeza maravilha
pode podem poder podemos vai vao vamos vou va ir ser eh foi era sao estar estou estao ta tem ter tenho
seguir segue siga seguindo continuar continua prosseguir prossiga prossegue fazer faz faca fazendo feito tocar toca toque frente bora
comecar comeca comece iniciar inicia terminar termina terminou termine acabar acaba acabou pronto pronta concluir concluiu
aprova autorizo autorizado confirmo confirmado mergear publicar subir sobe novo
de da do das dos em na nas nos um uma uns umas ao aos pra pro pras pros para por pelo pela com sem ate que quem qual quais quando
quanto como onde se mas ou os lhe ele ela eles elas eu mim meu minha meus minhas te tu voce voces vc vcs seu sua seus suas nosso nossa gente
tudo todo toda todos todas cada qualquer coisa coisas algo mesmo mesma ja agora entao depois antes somente tambem tbm tb mais
avisa avise avisar fala fale falo falar falou falei diz diga dizer disse conta manda mande mandar mostra mostrar volta ver vejo veja olha
acha acho achou quero quer queria
plano planos ideia opcao opcoes sugestao sugestoes sugeriu recomendacao recomendacoes recomendou recomendado recomendada
proposta propos abordagem caminho jeito forma primeira primeiro segunda segundo terceira terceiro ultima ultimo
passo passos etapa etapas tarefa tarefas trabalho resto outra outro outras outros`) {
		m[w] = true
	}
	return m
}()

// saying counts the different words of s that say something of their own. A
// name does not (a number, an item, a branch, a path): it is what the operator said yes
// to. Words a hyphen joins are one.
func saying(s string) int {
	own := map[string]bool{}
	for t := range strings.FieldsSeq(s) {
		if strings.ContainsFunc(t, unicode.IsDigit) || strings.ContainsAny(t, "/_#@") ||
			strings.Contains(t, "-") && !strings.ContainsFunc(t, unicode.IsLower) {
			continue
		}
		word := ""
		for w := range strings.FieldsFuncSeq(foldAccents(t), func(r rune) bool { return !wordRune(r) }) {
			if !assentWords[w] && len(w) > 1 {
				word += w
			}
		}
		if word != "" {
			own[word] = true
		}
	}
	return len(own)
}

func foldAccents(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(s))
}

// strictYes is a word that is a yes wherever it stands, on folded text. Words
// that also open or fill a real rule (can, good, done, first, pode) are left
// to yesRE; the last group is a yes, or a choice, only before a mark. A space
// in it is any run of marks and spaces.
var strictYes = regexp.MustCompile(strings.ReplaceAll(`[\x{1F44D}\x{1F44C}\x{2705}]|(?:^|[^\pL\pN])(?:(?:`+
	`y+e+s+|ye+a+h*|ye+p+|yup|o+k+|o+k+a+y+|agreed|i agree|approved|lgtm|go ahead|(?:sounds?|looks?) good|never ?mind|`+
	`s+i+m+|beleza|blz|combinado|fechado|concordo|aprovad[oa]|aprovo|pode (?:seguir|continuar|prosseguir)`+
	`)(?:[^\pL\pN]|$)|(?:`+
	`sure|claro|(?:the|a|o) (?:first|second|third|last|latter|former|other|primeir[oa]|segund[oa]|terceir[oa]|ultim[oa]|outr[oa])(?: (?:one|option|opcao))?|`+
	`(?:option|opcao) (?:\d+|[a-e])`+
	`)[\t\x20]*(?:\n|[^\s\pL\pN]|$))`, " ", `\W+`))

// yesRE is a sentence that opens with a yes strictYes leaves out, on folded
// text: words that lead to one, then the yes. A space in it is any run of marks and spaces.
var yesRE = regexp.MustCompile(strings.ReplaceAll(`^\W*(?:(?:`+
	`well|so|then|and|now|just|please|pls|hey|hi|hello|oh|ah|h+m+|claude|ultron|no,|i|m|s|am|is|are|re|we|it|that|this|these|those|all|both|everything|you|d|say|`+
	`looks?|sounds?|seems?|think|guess|very|really|quite|pretty|(?:the|my) answer is|`+
	`oi|ola|bom dia|e|eh|entao|nao,|por favor|por mim|eu|acho que|voces?|vcs?|tu|ta|esta|tudo|parece|muito|(?:a|minha) resposta e`+
	`) )*(?:`+
	`ya|aye|okey|k|sure|fine|great|good|perfect|perfectly|nice|cool|right|correct|exactly|precisely|agree|approve|accept|accepted|`+
	`absolutely|definitely|certainly|totally|indeed|affirmative|roger|alright|awesome|excellent|amazing|wonderful|fantastic|brilliant|lovely|deal|done|confirm|confirmed|`+
	`works|thanks|thank|thx|cheers|proceed|continue|resume|carry on|ship it|(?:like|love) (?:it|that|this)|don t mind|`+
	`go (?:on|for|with|forward|and|do)|do (?:it|that|this|so|both|all|as|what|option|the (?:first|second|third|last|other))|`+
	`let s? ?(?:go|do|proceed|continue|start|ship|merge|run|move|try)|lets (?:go|do|proceed|continue|start|ship|merge|run|move|try)|(?:can|may)|`+
	`of course|for sure|by all means|with pleasure|why not|on it|(?:no|not a) (?:problems?|worries|objections?|doubt|issues?)|(?:as|what|whatever|if) you|`+
	`options?|the (?:first|second|third|last|latter|former|other) (?:one|option|choice|idea|plan|approach|suggestion)|`+
	`ss|claro|cert[oa]|corret[oa]|exato|isso|perfeit[oa]|otim[oa]|bom|boa|bem|legal|show|top|massa|maravilha|excelente|tranquilo|positivo|uhum|aham|valeu|obrigad[oa]|`+
	`de acordo|autoriz(?:o|ad[oa])|liber(?:o|ad[oa])|confirm(?:o|ad[oa])|com certeza|com prazer|gostei|`+
	`pode|podem|podemos|vai|vamos|va em frente|bora|manda|segue|siga|seguir|continua|continue|continuar|prossiga|prossegue|toca|fa(?:z|ca) (?:isso|assim|tudo|os|as|o|a)|`+
	`sem (?:problemas?|duvida)|nao (?:tem|ha) problema|se (?:voce )?(?:quiser|achar|preferir)|(?:como|o que|do jeito que) (?:voce|vc)|`+
	`opc(?:ao|oes)|a (?:primeira|segunda|terceira|ultima|outra) (?:opcao|ideia|proposta|sugestao|alternativa)`+
	`)(?:\W|$)`, " ", `\W+`))

var (
	sentenceEnd  = regexp.MustCompile(`[.!?]+\s|\n`)
	sentenceStop = regexp.MustCompile(`[.!?\x{2026}]+(?:\s|$)`)
	// A greeting is no yes: "bom dia" opens with a word that is one elsewhere.
	greeting  = regexp.MustCompile(`^\W*(?:bom dia|boa (?:tarde|noite)|good (?:morning|afternoon|evening))(?:\W+|$)`)
	clauseEnd = regexp.MustCompile(`[,.!?;:)\x{2026}]+(?:\s|$)|\s[->\x{2013}\x{2014}]+\s|\x{2014}|\n`)
)

// ruleOpeners start a short clause that is no yes: "no, the port is 5441". A
// word that can lead to a yes ("but", "also") is not here.
var ruleOpeners = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`
no not never always remember note important btw obs ps warning correction use using prefer i keep write avoid stop don
for in on at when if with from before after by to without instead wait every each only today
nao nunca sempre lembra lembre nota importante atencao correcao usa use usar prefiro eu evita evite
para pra em na nos nas quando se com antes depois ao aos de sem cada so somente apenas hoje`) {
		m[w] = true
	}
	return m
}()

// openingWords: a clause this short before the first mark reads as an answer.
const openingWords = 3

// answers reports a run of lines that opens with a yes, or one with a later
// sentence that does. No list holds every yes, so a short opening clause is
// one too ("splendid, ...", "2, ...") unless its first word is known to start
// a rule or a colon ends it: a word missing there costs a row its trust,
// never the other way.
func answers(run string) bool {
	s := foldAccents(run)
	s = s[len(greeting.FindString(s)):]
	if r, _ := utf8.DecodeRuneInString(strings.TrimSpace(s)); unicode.Is(unicode.So, r) {
		return true // a thumbs up
	}
	for _, sentence := range sentenceEnd.Split(s, -1) {
		if yesRE.MatchString(sentence) {
			return true
		}
	}
	s = strings.TrimLeftFunc(s, func(r rune) bool { return !wordRune(r) })
	end := clauseEnd.FindStringIndex(s)
	if end == nil || s[end[0]] == ':' {
		return false // a colon announces the operator's own words: "decided: ..."
	}
	words := strings.FieldsFunc(s[:end[0]], func(r rune) bool { return !wordRune(r) })
	return len(words) > 0 && len(words) <= openingWords && !ruleOpeners[words[0]]
}

// standingRE: the adverbs that say how often (always, never, every time) or
// from when (from now on), in English and Portuguese, a default, a preference
// and a replacement. Filled from those closed classes, not from cases.
var standingRE = regexp.MustCompile(`(?:^|[^\pL\pN])(?:always|never|prefer|whenever|(?:every|each)\s+time|from\s+(?:now|here|today)\s+on|going\s+forward|henceforth|` +
	`by\s+default|no\s+longer|instead\s+of|sempre|nunca|jamais|prefiro|toda\s+vez|todas\s+as\s+vezes|a\s+partir\s+de\s+(?:agora|hoje)|` +
	`de\s+(?:agora|hoje)\s+em\s+diante|daqui\s+(?:pra|para|por|em)\s+(?:a\s+)?(?:frente|diante)|doravante|por\s+padrao|em\s+vez\s+de)(?:[^\pL\pN]|$)`)

// onceRE is a word for this once: an adverb of the present moment, or "this"
// before a word for the occasion. A sentence with one is an order for now.
var onceRE = regexp.MustCompile(`(?:^|[^\pL\pN])(?:now|today|tonight|this\s+(?:time|once|run|round|pass|turn|session|task)|` +
	`agora|hoje|(?:d?es[st]a|nes[st]a)\s+(?:vez|rodada|sessao|tarefa)|por\s+(?:enquanto|ora))(?:[^\pL\pN]|$)`)

var (
	// leadWords may stand between a clause's start and a quote: conjunctions
	// and calls for attention. Any other word there is one the quote left out.
	leadWords = wordSet("and but so then also now well please look listen hey oh ah however except though " +
		"e mas entao tambem olha olhe escuta ai dai porem contudo por favor chat claude ultron")
	// A few words that open with one of these say where or for what: "in
	// this repo", "nos testes". They may lead in too, with no "not" and no
	// "that" among them.
	leadPreps = wordSet("in on at for with within inside during under across after before since from by depois apos desde antes em no na nos nas para pra com durante dentro sobre neste nesta nesse nessa")
	leadStops = wordSet("not no never that if whether nao nunca nem sem que se")
	joinWords = wordSet("and or e ou")
	butWords  = wordSet("but however except though mas porem contudo")
	// After one of these a standing word compares: "as always".
	comparing = wordSet("as like than como feito")
)

// Standing reports a quote with a word that makes it a rule for later, not
// an order for now.
func Standing(quote string) bool {
	s := foldAccents(quote)
	for _, m := range standingRE.FindAllStringIndex(s, -1) {
		before := strings.FieldsFunc(s[:m[0]], func(r rune) bool { return !wordRune(r) })
		if len(before) == 0 || !comparing[before[len(before)-1]] {
			return true
		}
	}
	return false
}

// leadsIn reports words that may stand before a quote in its clause.
func leadsIn(words []string) bool {
	if len(words) > 0 && len(words) <= 5 && leadPreps[words[0]] && !slices.ContainsFunc(words, func(w string) bool { return leadStops[w] }) {
		return true
	}
	// "X and Y": Y starts a clause of its own, unless a "not" or a "that"
	// before the "and" may reach over it.
	if n := len(words) - 1; n > 0 && joinWords[words[n]] && !slices.ContainsFunc(words, func(w string) bool { return leadStops[w] }) {
		return true
	}
	return !slices.ContainsFunc(words, func(w string) bool { return !leadWords[w] })
}
