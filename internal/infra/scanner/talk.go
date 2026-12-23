package scanner

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ScanTalk is Scan for what a person typed or dictated: it also flags a
// password given in a Portuguese or English sentence ("a senha é ..."). It
// is not part of Scan: "chave: x" is ordinary prose in docs and memories.
//
// Known gaps: a value of letters alone after a preposition or after no word at
// all ("muda a senha pra gato", "senha gato"), the value first ("X é a
// senha"), and a value that is a common word with more words after it.
func ScanTalk(s string) string {
	if r := Scan(s); r != "" || off.Load() {
		return r
	}
	if spoken(s) {
		return "spoken"
	}
	return ""
}

// ScanTalkAfter is ScanTalk of b, said right after a: a password may come in
// two halves ("the password is", then the value) or be the answer to who asked
// for it. A secret that a holds whole is a's own and not reported.
//
// Known gap: a value of letters alone after a sentence that asks nothing, or in
// an answer of more than three words.
func ScanTalkAfter(a, b string) string {
	rule, _ := after(a, b)
	return rule
}

// after is ScanTalkAfter with the values that b gives.
func after(a, b string) (rule string, vals []string) {
	a = strings.TrimRight(a, " \t\r\n")
	a = a[strings.LastIndexByte(a, '\n')+1:]
	if a == "" || ScanTalk(a) != "" {
		return "", nil
	}
	if both := a + "\n" + b; ScanTalk(both) != "" {
		return ScanTalk(both), found(both)
	}
	word := lastKey(a)
	f := strings.Fields(b)
	for len(f) > 0 && talkAnswer[strings.ToLower(strings.Trim(f[0], ".,;:!?"))] {
		f = f[1:]
	}
	if word == "" || len(f) == 0 {
		return "", nil
	}
	first := strings.TrimRight(f[0], ".,;:!?*")
	if hashName.MatchString(first) {
		return "", nil // the answer to "which hash for the password?"
	}
	asked := strings.HasSuffix(a, "?")
	if !asked && plainName(first) {
		return "", nil
	}
	// Letters alone are a value only as a short answer to a question.
	if !strings.ContainsAny(first, "0123456789!@#$%^&*") && (len(f) > 3 || !asked) {
		return "", nil
	}
	said := word + " is " + strings.Join(f, " ")
	if rule = ScanTalk(said); rule != "" {
		vals = found(said)
	}
	return rule, vals
}

// lastKey is the credential word of the last sentence of a line, first one
// that has no second meaning.
func lastKey(line string) (word string) {
	line = strings.TrimRight(line, " \t.!?:;,\"'*_)`")
	if at := talkStop.FindAllStringIndex(line, -1); at != nil {
		line = line[at[len(at)-1][1]:]
	}
	for _, k := range talkKey.FindAllStringSubmatchIndex(line, -1) {
		if r, _ := utf8.DecodeRuneInString(line[k[1]:]); unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		if k[2] >= 0 {
			return line[k[2]:k[3]]
		}
		word = line[k[4]:k[5]]
	}
	return word
}

var (
	// 1: words that name nothing but a credential. 2: words with a second
	// meaning ("o segredo é ...", a map's key), whose value must look like one.
	talkKey = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:(senhas?|password|passwd|passphrase|passcode|c(?:ó|o\x{301}|o)digos?\s+de\s+acesso)|(segredos?|chaves?|token|secret|key))((?:[_-][A-Za-z0-9_-]*)?)`)
	// What ties a value to the keyword: a sign, or between spaces 1: a verb, or
	// 2: a weak word, which ties only a value that looks like one.
	talkLink = regexp.MustCompile(`(?i)=>|[:=]|[ \t"'*)](?:((?:é|e\x{301}|eh|is|são|era|será|foi|ficou|fica|virou)(?:[ \t]+igual)?|igual(?:[ \t]+a)?|dois[ \t]+pontos)|(pra|para|como|to|as|ser|seja))(?:[ \t]*[:=]|\s|$)`)
	talkStop = regexp.MustCompile(`[.!?;,](?:\s|$)|\n`)

	talkFiller = set(`a o as os à ao um uma essa esta esse este isso isto aqui assim agora seguinte só apenas tipo the this now just igual`)
	talkUnit   = set(`caractere caracteres char chars characters dígitos digitos digits letras letters números bits bytes kb mb vezes times dias days horas hours minutos minutes segundos seconds por per`)
	talkAnd    = set(`e and mas but`)
	// How an answer opens before the value, if it gives one.
	talkAnswer = set(`yes yep yeah no sure ok okay go right exactly please sim não nao pode isso claro beleza blz manda vai bora perfeito certo exato confirmo
		it it's its is é eh use usa uses usar a o the to pra para
		ahead later now not yet both neither none skip leave wait hold on do done thanks depois agora ainda seguir segue continua deixa espera peraí pera
		calma nenhuma nenhum valeu obrigado vault cofre keychain bitwarden 1password`)
	// Words that say something about a password rather than give one.
	talkProse = set(`obrigatória obrigatoria obrigatório opcional necessária necessaria inválida invalida inválido válida valida válido correta correto
		incorreta certa certo errada errado fraca fraco forte segura seguro insegura curta curto longa longo pequena grande simples difícil dificil fácil facil
		complexa mesma mesmo outra outro nova novo antiga antigo velha igual diferente única unica único temporária temporaria padrão padrao fixa vazia vazio nula
		nulo null nil privada pública secreta secreto boa bom ruim ótima feia salva salvo aceita aceito expressa hash texto string segredo importante sensível
		sensivel pessoal essa esta isso aqui assim ela ele minha sua dele nossa tudo nada não nao sim sempre nunca também tambem aleatória aleatoria
		wrong right correct incorrect valid invalid weak strong required optional empty missing short long safe unsafe secure insecure fine good bad ok
		same different new old unique random secret private public hashed stored sent set reset known unknown temporary plaintext needed there here`)
	talkProseEnd = regexp.MustCompile(`(?i)(?:ad[ao]s?|id[ao]s?|mente|[áa]ve(?:l|is)|[íi]ve(?:l|is)|ed|ly)$`)

	// Characters spelled aloud. The first set is also ordinary words, and
	// proves nothing alone.
	spellWeak = set(`a e o é um uma i u one`)
	spelled   = set(`á bê be cê dê de efe éfe gê ge agá aga jota cá ká ele éle eme ene ó pê pe quê erre esse éssi tê te vê dáblio dablio xis ípsilon ipsilon zê
		zero dois duas três tres quatro cinco seis meia sete oito nove two three four five six seven eight nine
		maiúscula maiuscula maiúsculo maiusculo minúscula minuscula minúsculo minusculo ponto traço traco hífen hifen barra dot dash slash uppercase lowercase capital`)
	spelledSign = set(`arroba hashtag cifrão cifrao underline underscore asterisco exclamação exclamacao sustenido`)
)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

const (
	talkWindow = 240 // bytes after a keyword that are read
	talkWords  = 6   // words between a keyword and the link
)

func spoken(s string) bool {
	hit, _ := told(s, false)
	return hit
}

// told reports a credential given in a sentence and, asked for all, each
// value; one that is spelled out has none.
func told(s string, all bool) (hit bool, vals []string) {
	give := func(after string, named, direct, sign, weak bool) (stop bool) {
		v, ok := gives(after, named, direct, sign, weak)
		hit = hit || ok
		if ok && v != "" {
			vals = append(vals, v)
		}
		return hit && !all
	}
	for _, k := range talkKey.FindAllStringSubmatchIndex(s, -1) {
		rest := s[k[1]:]
		if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue // the start of a longer word
		}
		rest = Truncate(rest, talkWindow)
		clause := len(rest)
		if m := talkStop.FindStringIndex(rest); m != nil {
			clause = m[0] + 1
		}
		if k[2] >= 0 && rest != "" && (rest[0] == ' ' || rest[0] == '\t') { // "senha ab12": no link at all
			if l, _, _ := strings.Cut(rest, "\n"); give(l, true, true, false, true) {
				return hit, vals
			}
		}
		for at := 0; at < clause; {
			l := talkLink.FindStringSubmatchIndex(rest[at:])
			if l == nil || at+l[0] >= clause {
				break
			}
			between := strings.Trim(rest[:at+l[0]], " \t\"'`*)")
			if len(strings.Fields(between)) > talkWords {
				break
			}
			end := at + l[1]
			weak := l[4] >= 0
			sign := l[2] < 0 && !weak
			// "segredo: x" has one reading, "o segredo é x" has two.
			named := k[2] >= 0 || sign && k[4] >= 0 && strings.HasPrefix(strings.ToLower(s[k[4]:k[5]]), "segredo")
			ref := sign && between != "" && (strings.HasPrefix(rest[end:], "//") || fileRef.MatchString(rest[:end]) && digit(rest[end:]))
			if !ref && give(rest[end:], named, between == "", sign, weak) {
				return hit, vals
			}
			at = end
			if !sign { // the space may open the next link
				at--
			}
		}
	}
	return hit, vals
}

// fileRef: the colon of "auth.go:120" ties a line to a file.
var fileRef = regexp.MustCompile(`\.[a-z]{1,5}:$`)

func digit(s string) bool { return s != "" && class(s[0]) == clDigit }

// gives reports that the text after a link starts with a credential. named:
// the keyword has no second meaning. direct: nothing stands between it and
// the link. sign: the link is a colon or an equals sign. weak: the link is a
// preposition or missing, so a value of letters alone is taken for prose. v is
// the credential, "" for one that is spelled out.
func gives(after string, named, direct, sign, weak bool) (v string, ok bool) {
	line := after
	if i := strings.IndexByte(after, '\n'); i >= 0 {
		line = after[:i]
	}
	sameLine := strings.TrimSpace(line) != ""
	if !sameLine {
		line, _, _ = strings.Cut(strings.TrimLeft(after, " \t\r\n"), "\n")
	}
	f := strings.Fields(line)
	if isSpelled(f) {
		return "", true
	}
	for len(f) > 1 && talkFiller[strings.ToLower(strings.Trim(f[0], ":*"))] {
		f = f[1:]
	}
	if len(f) == 0 {
		return "", false
	}
	raw := strings.Trim(f[0], "*_()[]{}<>")
	v = strings.TrimRight(strings.Trim(raw, "\"'`“”‘’"), "\"'`“”‘’.,;:!?")
	next := ""
	if len(f) > 1 {
		next = strings.ToLower(strings.TrimRight(f[1], ".,;:!?"))
	}
	n := utf8.RuneCountInString(v)
	alone := len(f) == 1 || strings.ContainsAny(f[0][len(f[0])-1:], ".,;!?") || talkAnd[next]
	if named && !weak && n >= 3 && onlyLetters(v) && pairNumber.MatchString(next) && !talkProse[strings.ToLower(v)] && !plainName(v+"-"+next) &&
		(len(f) == 2 || !talkUnit[strings.ToLower(strings.TrimRight(f[2], ".,;:!?"))]) {
		return v + " " + next, true // dictation writes "gato1234" so
	}
	switch {
	case n < 3:
		return v, false
	case weak && (talkTech.MatchString(v) || quantity.MatchString(v) && !alone):
		return v, false // "para argon2", "para 100 usuários"
	case strings.ContainsAny(v, "0123456789"):
		return v, !talkUnit[next] && (named || !quantity.MatchString(v))
	case strings.ContainsAny(v[1:], "!@#$%^&*"):
		return v, true
	case !named || weak:
		return v, false
	case sign && direct && sameLine:
		return v, true
	case raw != "" && strings.ContainsAny(raw[:1], "\"'`") || strings.HasPrefix(raw, "“"):
		return v, true
	}
	low := strings.ToLower(v)
	return v, alone && !talkProse[low] && !talkProseEnd.MatchString(low)
}

var pairNumber = regexp.MustCompile(`^\d{2,8}$`)

// quantity: a count or an amount, which "token" and "key" often have.
var quantity = regexp.MustCompile(`(?i)^[~$]?(?:\d{1,3}|\d+[.,]\d+|\d+(?:[.,]\d+)?(?:k|m|%|x|ms|s))$`)

// talkTech: names with a digit that a password is hashed, encoded or moved to.
var talkTech = regexp.MustCompile(`(?i)^(?:argon2(?:id?|d)?|pbkdf2|sha-?\d{1,3}|md5|base(?:32|64)|oauth2|2fa|utf-?8)$`)

// hashName: what an answer names when asked how a password is kept.
var hashName = regexp.MustCompile(`(?i)^(?:argon2(?:id?|d)?|pbkdf2|sha-?\d{1,3}|bcrypt|scrypt)$`)

// isSpelled reports characters said one by one: three in a row, two of them
// no ordinary word, or a sign by its name.
func isSpelled(f []string) bool {
	run, sure := 0, 0
	for i, w := range f[:min(len(f), 12)] {
		w = strings.ToLower(strings.Trim(w, ".,;:-\"'"))
		switch {
		case spelledSign[w]:
			if i < 5 {
				return true
			}
			run, sure = run+1, sure+1
		case spellWeak[w]:
			run++
		case spelled[w], utf8.RuneCountInString(w) == 1 && class(w[0]) != 0:
			run, sure = run+1, sure+1
		default:
			run, sure = 0, 0
		}
		if run >= 3 && sure >= 2 {
			return true
		}
	}
	return false
}
