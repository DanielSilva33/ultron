package scanner

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Talk hears the fields of one talk in their order and learns the values they
// give away, so that no other field takes one along. A value is what a rule
// finds, or a word that looks like one (looksGiven) near a credential word: in
// the field that names it, or in the next.
//
// It works by pattern. Known gaps: a passphrase of plain words, a number, and
// a name with digits (wave-2) told in other words than a rule knows. The other
// way, a word with digits that plainName does not know is taken for a value.
type Talk struct {
	near []heard         // the last fields, oldest first
	held map[string]bool // each value, and whether it is one to keep: Told
}

type heard struct {
	text     string
	key      bool // names a credential, or holds one
	named    bool // names a credential
	password bool // by a word that means nothing else
	short    bool // says so little that the next field still follows the one before
	answered bool // gives the value that an earlier field spoke of
}

// Hear takes the next field and reports that it holds a secret by itself or
// after what was said before it. Ask Holds once all of the talk was heard.
func (t *Talk) Hear(s string) bool {
	rule := ScanTalk(s)
	h := heard{text: s, named: namesKey(s), password: password(s), short: len(strings.Fields(s)) <= 3}
	h.key = h.named || rule != ""
	t.learn(h.named || assigns(s), found(s)...)
	secret := rule != ""
	key, named, pass, asked, chain, open := h.key, h.named, h.password, h.password, true, true
	for i := len(t.near) - 1; i >= 0; i-- {
		n := t.near[i]
		if chain {
			key, named, pass = key || n.key, named || n.named, pass || n.password
			asked = asked || n.password && strings.ContainsAny(n.text[max(0, len(n.text)-1):], "?:")
		}
		open = open && !n.answered
		if open && (chain || i == len(t.near)-2) {
			r, vals := after(n.text, s)
			secret = secret || r != ""
			h.answered = t.learn(true, vals...) || h.answered // "wait" is no answer
		}
		chain = chain && n.short
	}
	if key {
		t.learn(named, looksGiven(s, pass, asked)...)
	}
	t.near = append(t.near, h)
	if len(t.near) > 6 {
		t.near = t.near[1:]
	}
	return secret
}

// Title takes a field that stands alone, outside the order of the talk.
func (t *Talk) Title(s string) bool { return (&Talk{held: t.values()}).Hear(s) }

func (t *Talk) values() map[string]bool {
	if t.held == nil {
		t.held = map[string]bool{}
	}
	return t.held
}

// Holds reports that s has one of the values as a word of its own.
func (t *Talk) Holds(s string) bool {
	low := strings.ToLower(s)
	for v := range t.held {
		for at := 0; ; {
			i := strings.Index(low[at:], v)
			if i < 0 {
				break
			}
			i += at
			before, _ := utf8.DecodeLastRuneInString(low[:i])
			next, _ := utf8.DecodeRuneInString(low[i+len(v):])
			if !letterOrDigit(before) && !letterOrDigit(next) {
				return true
			}
			at = i + len(v)
		}
	}
	return false
}

// Know takes values told before this talk.
func (t *Talk) Know(vals ...string) {
	for _, v := range vals {
		t.values()[v] = false
	}
}

// Told is the values of this talk that are worth keeping out of a later one. A
// word taken by mistake would cost the turns of all that time, so these are
// fewer: told near a credential word, no name plainName knows, and with a digit
// or a sign among letters. A key that is known by its form needs no keeping.
func (t *Talk) Told() (vals []string) {
	for v, keep := range t.held {
		if keep {
			vals = append(vals, v)
		}
	}
	return vals
}

// learn leaves out words that every talk has: a rule may flag "token: string".
// named: a credential word is near.
func (t *Talk) learn(named bool, vals ...string) (some bool) {
	for _, v := range vals {
		raw := strings.Trim(v, " \t\r\n\"'`“”‘’.,;:!?*_()[]{}<>")
		v = strings.ToLower(raw)
		if utf8.RuneCountInString(v) < 3 || strings.IndexFunc(v, letterOrDigit) < 0 ||
			talkProse[v] || talkFiller[v] || talkAnswer[v] || valueNone[v] || onlyLetters(v) && talkProseEnd.MatchString(v) {
			continue
		}
		t.values()[v] = t.held[v] || named && !plainName(raw) && mixed(v)
		some = true
	}
	return some
}

var valueNone = set(`all any none true false string number value object undefined todo que who what which when where how with from and but com por uma não you your`)

func letterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func onlyLetters(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }) < 0
}

// found is what the rules of ScanTalk take for a value in s.
func found(s string) (vals []string) {
	if off.Load() {
		return nil
	}
	for _, r := range rules {
		for _, loc := range r.re.FindAllStringSubmatchIndex(s, -1) {
			lo, hi := loc[0], loc[1]
			if len(loc) >= 4 && loc[2] >= 0 {
				lo, hi = loc[2], loc[3]
			}
			if r.skip != nil && r.skip(s, lo, hi) {
				continue
			}
			v := strings.TrimLeftFunc(s[lo:hi], func(r rune) bool { return !letterOrDigit(r) })
			switch r.name {
			case "assignment":
				v = v[strings.IndexAny(v, ":=")+1:]
			case "url-password":
				v = strings.TrimSuffix(v[strings.LastIndexByte(v[:len(v)-1], ':')+1:], "@")
			case "bearer":
				v = v[len("bearer"):]
			}
			vals = append(vals, v)
		}
	}
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool { return !tokenRune(r) }) {
		if randomWord(tok) {
			vals = append(vals, tok)
		}
	}
	_, said := told(s, true)
	return append(vals, said...)
}

// namesKey: the scanner's words for a credential, and the forms of them that
// it leaves out for a line alone ("the api keys", PGPASSWORD, "the pass is").
func namesKey(s string) bool {
	return NamesCredential(s) || len(keyWords(s)) > 0 || moreKeys.MatchString(s)
}

var moreKeys = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:keys|tokens|pass\s+(?:is|was|é|era))(?:[^\p{L}\p{N}]|$)|(?:password|passwd|pwd)s?(?:[^\p{L}\p{N}]|$)`)

// assigns: "pass=x" and a URL with a password name what they give by their form.
func assigns(s string) bool {
	return slices.ContainsFunc(rules, func(r rule) bool { return (r.name == "assignment" || r.name == "url-password") && r.match(s) })
}

func password(s string) bool {
	for _, k := range keyWords(s) {
		if k[2] >= 0 {
			return true
		}
	}
	return false
}

// keyWords is each match of talkKey that is no start of a longer word.
func keyWords(s string) (at [][]int) {
	for _, k := range talkKey.FindAllStringSubmatchIndex(s, -1) {
		if r, _ := utf8.DecodeRuneInString(s[k[1]:]); !letterOrDigit(r) {
			at = append(at, k)
		}
	}
	return at
}

// looksGiven is the words of s that look like a value: six characters or more
// with a digit or a sign among letters. Near a password also what stands in
// quotes, letters alone too; one word in backticks is a name in the code there,
// unless this field or a question before it speaks of the password. What is
// plainly something else is none.
func looksGiven(s string, password, asked bool) (vals []string) {
	if password {
		for _, m := range quotes.FindAllStringSubmatch(s, -1) {
			for i, q := range m[1:] {
				if i == 1 && !asked && len(strings.Fields(q)) == 1 && !strings.ContainsAny(q, "0123456789!@#$%^&*") {
					continue
				}
				if f := strings.Fields(q); len(f) > 0 && len(f) <= quoteWords && !namesKey(q) && !identifier.MatchString(q) &&
					(len(f) == 1 || !shellWord[f[0]]) && !plainName(q) && strings.IndexFunc(q, unicode.IsLetter) >= 0 {
					vals = append(vals, q)
				}
			}
		}
	}
	prev := ""
	for _, w := range strings.Fields(s) {
		named := prev // "commit 9a4e5775", "ssh alice@mac-1"
		prev = strings.ToLower(w)
		if w = strings.Trim(w, "\"'`“”‘’()[]{}<>.,;:!?*"); strings.Contains(w, "://") || filePath.MatchString(w) {
			continue
		}
		for _, p := range strings.FieldsFunc(w, func(r rune) bool { return strings.ContainsRune("/:=|,;\"'`“”‘’()[]{}<>", r) }) {
			p = strings.Trim(p, ".!?*_#$%&^@-~+")
			if addressed[named] && (strings.Contains(p, "@") || commitID.MatchString(p)) {
				continue
			}
			if mixed(p) && utf8.RuneCountInString(p) >= 6 && !plainName(p) {
				vals = append(vals, p)
			}
		}
	}
	return vals
}

// mixed: a digit among letters, or a sign.
func mixed(s string) bool {
	return strings.IndexFunc(s, unicode.IsLetter) >= 0 && strings.ContainsAny(s, "0123456789") || strings.ContainsAny(s, "!@#$%^&*")
}

const quoteWords = 6

var (
	addressed = set(`commit sha head ssh scp rsync`)
	commitID  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

var (
	quotes     = regexp.MustCompile("\"([^\"\n]{3,80})\"|`([^`\n]{3,80})`|“([^”\n]{3,80})”|‘([^’\n]{3,80})’" + `|(?:^|[\s(\[:=,])'([^'\n]{3,80})'(?:$|[\s)\].,;:!?])`)
	identifier = regexp.MustCompile(`^(?:[A-Z]+|[A-Za-z]+(?:[_.][A-Za-z]+)+|[a-z]+(?:[A-Z][a-z]*)+)(?:\([^)]*\))?$|/|::`)
	shellWord  = set(`git gh go npm npx pnpm yarn node make docker curl psql ssh cd ls cat grep sed rm cp mv ultron claude brew python python3 railway vercel kubectl terraform openssl`)
	filePath   = regexp.MustCompile(`(?i)^(?:~|\.{1,2})?/|^@[\w-]+/|/.*/|` + fileEnd + `(?::[\d:,-]+)?(?:#[\w-]+)?$`)
)

const (
	fileEnd = `\.(?:go|mod|sum|sql|[cm]?[jt]sx?|json[lc]?|ya?ml|toml|md|txt|csv|log|sh|py|rb|rs|java|kt|php|css|html?|svg|png|jpe?g|pdf|env|example|lock|conf|pem|crt|zip|gz|db)`
	domains = `\.(?:com|br|org|net|io|dev|app|ai|co|me|local|internal|example|test)`
	units   = `(?:k|m|b|x|ms|s|secs?|min|h|hr|d|[kmgt]i?b|(?:bit|byte|char|character|digit|hour|day|week|month|year|minute|second|token|core|dia|hora|minuto|segundo|ano|caractere|letra|vez|time)s?|meses|mês|vezes|px|rem|st|nd|rd|th|fold)`
	// Names that carry a number: what a password is hashed or sealed with, and
	// what runs. The number is short, or "redis12345" would be one.
	hashes  = `(?:hmac|pbkdf2|b?crypt\d{0,2}|scrypt|argon2(?:id?|d)?|aes|sha\d?|rsa|md|blake\d?[bs]?|base|utf|uuidv?|pkcs|tls|ssl|http|ipv|oauth|oidc|hs|rs|es|ps|crc|gcm|cbc|ctr|[cx]?chacha|poly|curve|totp|jwt)(?:v?\d{1,3}|2048|3072|4096|8192|1305|25519)?(?:url|sum|hex)?|x25519|ed25519|secp256[kr]1|k8s|web3|auth0|1password|2fa`
	runs    = `(?:postgres(?:ql)?|pg|psql|mysql|mariadb|sqlite|mongo(?:db)?|redis|valkey|node(?:js)?|npm|go|golang|python|java|jdk|php|ruby|react|next(?:js)?|vue|angular|tailwind|typescript|ubuntu|debian|alpine|macos|ios|android|docker|claude|sonnet|opus|haiku|fable|gpt|gemini|llama|qwen)`
	counted = `(?:waves?|steps?|items?|phases?|parts?|versions?|slots?|sprints?|rounds?|levels?|sections?|days?|weeks?|tests?|issues?|pr|port|fase|etapa|onda|passo|rodada|nível|nivel|dia|semana|teste|porta|parte|versão|versao)`
)

var plainWhole = regexp.MustCompile(`(?i)^(?:` + strings.Join([]string{
	`\d{4}-?\d\d-?\d\d(?:t\d[\d.]*z?)?`, `\d{1,2}h(?:\d\d)?(?:m|min)?`, // days and times
	`[~$]?\d+(?:[.,]\d+)*[ -]?` + units, `(?:r|us)?\$\d[\d.,]*[kmb]?`, // amounts
	`v\d+(?:(?:alpha|beta|rc)\d*)?(?:[.-][a-z0-9]+)*`, `\d+(?:\.\d+)+(?:[-+][a-z0-9.-]+)?`, // versions
	runs + `[-@]?v?\d{1,2}(?:\.\d+)*(?:-[a-z]+)*`, `[a-z][a-z-]*@?\d+(?:\.\d+)+`,
	`(?:claude|sonnet|opus|haiku|fable|gpt|gemini|llama|qwen)(?:-[a-z]+|-?\d[\d.]*[a-z]?)*`,
	counted + `(?:[-_#]\d{1,5}|\d{1,2})[a-z]?`, `mem_\w+`, `rfc-?\d{4}`, `[a-z]+(?:_[a-z]+)+=\d+`, `\d{3,4}(?:_[a-z]+)+`,
	`[\w.+-]+@[\w.-]+` + domains, `[\w.-]+` + domains, // addresses
}, "|") + `)$`)

var (
	plainPart = regexp.MustCompile(`(?i)^(?:\p{L}+|` + hashes + `|v\d{1,2}|s3|` + counted + `\d{1,2})$`)
	issueID   = regexp.MustCompile(`^[A-Z]{2,10}-[A-Z]{0,4}\d{1,4}[a-z]?\d?$`)
	testName  = regexp.MustCompile(`^(?:Test|Benchmark|Fuzz)\p{Lu}\w*$`)
	envName   = regexp.MustCompile(`^(?:[A-Z]+\d?|[A-Z]\d)(?:_(?:[A-Z]+\d?|[A-Z]\d|\d))+$`)
	camel     = regexp.MustCompile(`([\p{Ll}\d])(\p{Lu})`)
)

// plainName reports what has a digit or a sign and is plainly no password: a day,
// an amount, a version, an issue, an address, or a name made of words and of
// the few that carry a number.
func plainName(w string) bool {
	if plainWhole.MatchString(w) || issueID.MatchString(w) || envName.MatchString(w) || testName.MatchString(w) || filePath.MatchString(w) {
		return true
	}
	if onlyLetters(w) {
		return false
	}
	if plainPart.MatchString(w) {
		return true
	}
	parts := strings.FieldsFunc(camel.ReplaceAllString(w, "$1-$2"), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	numbered := false
	for _, p := range parts {
		if !plainPart.MatchString(p) && !hashNumber[p] {
			return false
		}
		numbered = numbered || !onlyLetters(p)
	}
	return numbered && len(parts) > 1
}

var hashNumber = set(`128 192 256 384 512`)
