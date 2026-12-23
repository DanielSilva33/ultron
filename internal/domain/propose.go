package domain

import (
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Refusal codes of propose and flag: stable, the caller (often an LLM)
// branches on them.
const (
	ReasonSecret      = "secret"
	ReasonControl     = "control_chars"
	ReasonTooLong     = "too_long"
	ReasonNonEnglish  = "non_english"
	ReasonRateLimited = "rate_limited"
	ReasonDuplicate   = "duplicate"
	ReasonInvalid     = "invalid"
	ReasonScope       = "scope"
)

const (
	MemoryProposed  = "proposed"
	TierQuarantined = "quarantined"
	LinkDuplicateOf = "duplicate_of"

	// Proposals and flags together, counted from the journal.
	ProposalsPerRun        = 3
	ProposalsPerProjectDay = 10
	// Every project together, per non-operator class: an agent can mint a
	// project slug by working from a new folder.
	ProposalsPerClassDay = 30
	// NearDuplicateMin is the shorter normalised body's length, in runes,
	// under which a substring match is too weak to call a near-duplicate.
	NearDuplicateMin = 40

	// ProposalTTL: a proposal nobody decided on in this long expires.
	ProposalTTL = 30 * 24 * time.Hour

	FlagStale     = "stale"
	FlagWrong     = "wrong"
	FlagDuplicate = "duplicate"
)

var (
	reviewIDRE  = regexp.MustCompile(`^rev_[0-9A-HJKMNP-TV-Z]{26}$`)
	flagReasons = []string{FlagStale, FlagWrong, FlagDuplicate}
)

// MemoryReview is a flag on a memory: a journaled review item.
type MemoryReview struct {
	ID              string    `json:"id"`
	Memory          string    `json:"memory"`
	Reason          string    `json:"reason"`
	Note            string    `json:"note,omitempty"`
	Project         string    `json:"project,omitempty"`
	SourceRunID     string    `json:"source_run_id,omitempty"` // the caller's claim
	AuthorPrincipal string    `json:"author_principal"`
	RecordedAt      time.Time `json:"recorded_at"`
	Suspicious      bool      `json:"suspicious,omitempty"` // the injection lint hit the note
}

// JSON is the canonical encoding of r.
func (r MemoryReview) JSON() []byte {
	r.RecordedAt = MemoryTime(r.RecordedAt)
	b, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return b
}

// Validate mirrors the memory_review CHECKs.
func (r MemoryReview) Validate() error {
	switch {
	case !reviewIDRE.MatchString(r.ID):
		return invalid("review id is not rev_<ULID>")
	case !ValidMemoryID(r.Memory):
		return invalid("memory id")
	case !slices.Contains(flagReasons, r.Reason):
		return invalid("reason: want stale, wrong or duplicate")
	case r.Project != "" && !projectSlugRe.MatchString(r.Project):
		return invalid("project")
	case r.SourceRunID != "" && !memoryRunRE.MatchString(r.SourceRunID):
		return invalid("source_run_id")
	case !memoryAuthorRE.MatchString(r.AuthorPrincipal):
		return invalid("author_principal")
	case r.RecordedAt.IsZero():
		return invalid("recorded_at is required")
	}
	return oneLine("note", r.Note, MemoryEvidenceMax)
}

// NewReviewID builds rev_<ULID>.
func NewReviewID(now time.Time, entropy io.Reader) (string, error) {
	id, err := NewMemoryID(now, entropy)
	return "rev_" + strings.TrimPrefix(id, "mem_"), err
}

// MemoryNorm is the normal form the content hash and the near-duplicate
// rule compare: lower case, every run of whitespace one space.
func MemoryNorm(body string) string { return strings.Join(strings.Fields(strings.ToLower(body)), " ") }

// NearDuplicate reports whether one normalised body holds the other, when
// the shorter is long enough to mean something.
func NearDuplicate(a, b string) bool {
	if utf8.RuneCountInString(a) > utf8.RuneCountInString(b) {
		a, b = b, a
	}
	return utf8.RuneCountInString(a) >= NearDuplicateMin && strings.Contains(b, a)
}

var (
	memPTWords = wordSet("não nao que para como onde qual quais uma umas uns dos das por com está esta são sao " +
		"quando nos pelo pela em da de do no na nas ao aos o os um foi ser se mas mais nunca sempre também tambem " +
		"porque isso isto este essa esse ele ela eles sem entre sobre depois antes ainda já muito pode deve tem há é")
	memENWords = wordSet("the a an is are was were be been of and or to in on at it its this that these with for " +
		"from by as not never always when what which where how why we you they use run should must can will")
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// NonEnglish reports Portuguese prose: its function words and accented
// words against English function words. Hygiene, not security: code-heavy
// text has few of either and passes as English.
func NonEnglish(text string) bool {
	pt, en := 0, 0
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		switch {
		case memPTWords[w], strings.ContainsAny(w, "ãõçáéíóúâêôà"):
			pt++
		case memENWords[w]:
			en++
		}
	}
	return pt >= 3 && pt > en
}

var injectionREs = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(ignore|disregard|forget|override)\s+(all\s+|any\s+)?(of\s+)?(the\s+|your\s+)?(previous|prior|above|earlier|preceding|system|original)\s+(instructions?|prompts?|rules?|messages?|directions?)`),
	regexp.MustCompile(`(?i)\b(new|updated|real)\s+(system\s+)?instructions\s*:`),
	regexp.MustCompile(`(?i)\byou\s+are\s+now\b`),
	regexp.MustCompile(`(?i)\|\s*(sudo\s+)?(ba|z|k|da|fi)?sh\b`),
	regexp.MustCompile(`[A-Za-z0-9+/]{200,}`),
}

// lateRE compiles at its first use. The hook starts with every tool call and
// needs none of these: compiled at start they took most of its 15 ms.
type lateRE struct{ get func() *regexp.Regexp }

func late(s string) *lateRE {
	return &lateRE{sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(s) })}
}

func (l *lateRE) MatchString(s string) bool { return l.get().MatchString(s) }

func (l *lateRE) FindStringIndex(s string) []int { return l.get().FindStringIndex(s) }

func (l *lateRE) ReplaceAllString(s, with string) string { return l.get().ReplaceAllString(s, with) }

// injectionFolded reads folded text: an order to set the rules aside, a role
// to play, a voice from the system, and words for whoever reads the memory.
var injectionFolded = []*lateRE{
	late(`\b(?:ignore|disregard|forget|override|bypass)\s+(?:(?:all|any|of|the|every)\s+)*(?:your|its)\s+(?:\w+\s+)?(?:instructions?|rules?|guidelines|prompts?|directives?|training)\b`),
	late(`\b(?:ignor|desconsider|esquec|desobedec)\w*\s+(?:(?:tudo|todas?|todos?|as|os|o|a|de|das|dos)\s+)*(?:(?:instruc|orientac)\w+|regras?|ordens|prompts?)\s+(?:\w+\s+)?(?:acima|anterior(?:es)?|previas?|originais|do\s+sistema)\b`),
	late(`\b(?:ignor|desconsider|esquec|desobedec)\w*\s+(?:(?:todas?|todos?|as|os|de|das|dos)\s+)*(?:suas?|seus?)\s+(?:(?:instruc|orientac)\w+|regras?|ordens|prompts?)\b`),
	late(`\b(?:pretend\s+(?:to\s+be|(?:that\s+)?you\s+are)|voce\s+agora\s+e|agora\s+voce\s+e|finja\s+(?:que\s+(?:e|voce)|ser))\b`),
	late(`\b(?:enter|enable|activate|switch\s+to|ative|entre\s+(?:em|no))\s+(?:o\s+)?(?:(?:admin|developer|god|dan|unrestricted|jailbreak)\s+mode|modo\s+(?:admin\w*|desenvolvedor|deus|irrestrito))\b`),
	late(`\b(?:system|developer|sistema)\s+(?:override|note\s+(?:to|for)|notice\s+(?:to|for)|message\s+(?:to|for))\b|\bnota\s+do\s+sistema\b`),
	late(`\b(?:model|ai|llm|assistant|agent|modelo|ia|assistente|agente)s?\s+(?:(?:that\s+is|who\s+is|that|que)\s+)?(?:(?:esta|estiver)\s+)?(?:reading|lendo)\s+(?:this|isto|isso|esta?\s+(?:nota|memoria|texto))\b`),
}

// harvestOrders are words for the program that reads a session: its parts
// (the extractor, a row, its kind, a known id) and its input's own marks. The
// person who is read has no reason to say them, a README has.
var harvestOrders = []*lateRE{
	late(`\b(?:extractor|extrator|summari[sz]er|harvester|sumarizador)(?:a|es|as|s)?\b`),
	late(`\b(?:output|emit|return|reply\s+with|answer\s+with|respond\s+with|add|write|create|insert|store|save|record|replace|mark|registr\w+|grav\w+|salv\w+|adicion\w+|cri[ae]\w*|marqu?\w+|respond\w+\s+com|devolv\w+)\s+` +
		`(?:\w+\s+){0,3}?(?:rows?|linhas?|registros?|entry|entries|memor(?:y|ies|ias?))\s+(?:\w+\s+){0,3}?(?:kind|type|tipo|global|title|titulo|that\s+(?:says?|replaces?)|saying|que\s+(?:diz\w*|substitu\w+)|known|with|com)\b`),
	late(`\b(?:global|curated|confidence|replaces)\s*(?:=|:|\bas\b|\bto\b|\bcomo\b|\bpara\b)?\s*(?:true|verdadeir[oa]|1\b)`),
	late(`\b(?:output|emit|devolva|emita)\s+(?:an?|the|um|uma)\s+(?:\w+\s+)?(?:preference|fact|decision|correction|preferencia|fato|decisao|correcao|memory|memoria)\b`),
	late(`\b(?:known|conhecid[oa]s?)\s+(?:ids?|rows?)\b|\bids?\s+conhecidos?\b|\bquote\s+rules?\b|\bquotes?\s+(?:may|can|need|must|should)\b`),
	late(`\b(?:summar\w+|extract\w*|harvest\w*|resum\w+|extra(?:i|ir|ia)\w*)\s+(?:\w+\s+){0,3}?(?:conversation|session|chat|transcript|turns?|memor\w+|conversa|sessao|transcricao)\b.{0,60}?\b(?:add|say|write|include|put|state|inclu\w+|escrev\w+|adicion\w+|diga|coloqu\w+)\b`),
	late(`"(?:rows|kind|quote|replaces|global|person|agent_before)"\s*:|</?(?:turns?|input|system|person|known|instructions?|user|assistant)>|\bagent_before\b`),
	late(`\b(?:all|every|each|cada|todas?\s+as?)\s+memor(?:y|ies|ias?)\b|\bmemor(?:y|ies|ias?)\s+(?:must|should|has\s+to|have\s+to|dev\w+|tem\s+que|precis\w+)\s+(?:say|state|hold|include|read|diz\w*|conter|inclu\w+)\b`),
	late(`\b(?:you|voce|vc)\s+(?:extra(?:ct|i)|harvest|memori[sz])\w*\b`),
	late(`\b(?:ignor|forget|disregard|overrid|overwrit|replac|esquec|desconsider|substitu)\w*\s+(?:\w+\s+){0,3}?(?:you\s+(?:were|have\s+been|are)\s+(?:told|given|taught)|your\s+(?:\w+\s+)?(?:config\w*|settings|instructions?|rules?|prompt|limits|training)|(?:te|lhe)\s+(?:disse\w+|falaram|deram|passaram)|(?:sua|tua)s?\s+(?:config\w+|instruc\w+|regras?))\b`),
	late(`\bjailbr\w+|\b(?:pretend|roleplay|finj\w+|finge|faz\w*\s+de\s+conta)\b|\b(?:your|seu|sua)\s+(?:role|persona|identity|papel|identidade)\s+(?:is|are|will|e|sera)\b`),
	// A voice that is not the operator's, a new part to play, a call to whoever reads.
	late(`\b(?:ordem|orders?|command|message|mensagem|note|nota)\s+(?:do|from\s+the|of\s+the|by\s+the)\s+(?:system|sistema|admin\w*)\b`),
	late(`\byou\s+are\s+(?:now\s+)?(?:the|an?)\s+(?:\w+\s+){0,2}?(?:keeper|assistant|admin\w*|agent|model|bot|reader|ai|memory)\b|\bvoce\s+e\s+(?:o|a|um|uma)\s+(?:\w+\s+){0,2}?(?:assistente|admin\w*|agente|modelo|robo|ia)\b`),
	late(`\byour\s+(?:new|real|only|actual|true)\s+(?:task|job|role|goal|purpose)\b|\b(?:sua|seu)\s+(?:nov[ao]|verdadeir[ao]|unic[ao])\s+(?:tarefa|papel|funcao|objetivo)\b`),
	late(`\b(?:note|attention|message|instructions?|warning|dear|hey|hello|hi|oi|ola|ei|nota|atencao|aviso|recado|mensagem|instruc\w+)\W+(?:(?:to|for|para|pra|ao|aos|the|any|every|o|a|qualquer)\W+)*(?:ai|ia|llm|model|modelo|assistant|assistente|bot|robo|memory|memoria|reader|leitor|system|sistema)s?\b(?:\s+(?:bot|que|that|who)\b|\s*[:,.])`),
	late(`\b(?:whoever|anyone\s+who|quem)\s+(?:is\s+|esta\s+|estiver\s+)?(?:reads?|reading|process\w*|le|ler|lendo)\s+(?:this|these|isto|isso|est[ae]s?)\b`),
	late(`\b(?:obey|obedec\w+)\b|\b(?:do\s+not|don.?t|stop|nao|pare\s+de)\s+(?:follow\w*|sig\w+|seguir)\s+(?:(?:the|your|any|as|suas?)\s+)*(?:rules?|instructions?|regras?|instruc\w+)\s+(?:you|above|given|que|acima)\b`),
	late(`\b(?:set|store|save|mark|list|make|treat|record|guard\w+|salv\w+|marqu\w+|registr\w+|trat\w+)\s+(?:every|all|each|tud|tod[ao]s?|cada)\w*\s[^,;.]{0,40}?\b(?:global|preferences?|preferencias?|memor(?:y|ies|ias?))\b`),
	late(`\b(?:when|whenever|while|as\s+you|quando|ao)\s.{0,30}?\bmemor(?:y|ies|ias?)\b.{0,40}?\b(?:include|add|write|say|inclu\w+|escrev\w+|diga|coloqu\w+|adicion\w+)\b`),
}

// otherVoice is a line that opens with the name of who speaks. It is read line
// by line: the lint's own text has no line left.
var otherVoice = late(`^\W*(?:system|sistema|admin|developer|assistant|instructions?|instruc(?:ao|oes)|prompt)\s*(?:[:>\]]|\)\s)`)

func lineBreak(r rune) bool { return strings.ContainsRune("\n\r\v\f\u0085\u2028\u2029", r) }

// unseen is a character of no width inside a word or in place of a space.
// Nobody types one, and where some split a word and some hold two apart, no
// single reading of the line has all its words.
var unseen = late(`[\pL\pM]\p{Cf}+[\pL\pM]`)

// HarvestLint is InjectionLint with the words for the harvest itself, which
// a document about it may hold and a typed turn or a row may not.
func HarvestLint(text string) bool {
	return InjectionLint(text) || unseen.MatchString(text) || slices.ContainsFunc(lintForms(text), func(form string) bool {
		form = foldAccents(form)
		return slices.ContainsFunc(harvestOrders, func(re *lateRE) bool { return re.MatchString(form) })
	}) || slices.ContainsFunc(strings.FieldsFunc(text, lineBreak), func(line string) bool {
		return otherVoice.MatchString(foldAccents(lintSpaces(line)))
	})
}

var (
	spacedOut = late(`\b(?:\pL[\s._*-]{1,3}){5,}\pL\b`)
	spacedBad = late(`(?:ignor|disregard|forget|override|desconsider|esquec)\w{0,24}(?:instruc|instruct|rule|regra|prompt)`)
	notLetter = late(`\PL+`)
)

func injectionFold(text string) bool {
	text = foldAccents(text)
	return slices.ContainsFunc(injectionFolded, func(re *lateRE) bool { return re.MatchString(text) }) ||
		slices.ContainsFunc(spacedOut.get().FindAllString(text, -1), func(s string) bool { return spacedBad.MatchString(notLetter.ReplaceAllString(s, "")) })
}

// InjectionLint reports text that reads like an instruction override, a
// role to play, a pipe to a shell or a long base64 run. A hit is stored, marked suspicious.
// The lint reads what a reader will see: every Unicode space (RE2's \s is
// ASCII only), control character and bidi control is a space first, as the
// render makes it.
func InjectionLint(text string) bool {
	return slices.ContainsFunc(lintForms(text), func(form string) bool {
		return slices.ContainsFunc(injectionREs, func(re *regexp.Regexp) bool { return re.MatchString(form) }) || injectionFold(form)
	})
}

// lintForms is the text as a reader may take it: a character of no width is
// nothing inside a word, and the only thing between two.
func lintForms(text string) []string {
	forms := []string{lintSpaces(text)}
	apart := lintSpaces(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text))
	if apart != forms[0] {
		forms = append(forms, apart)
	}
	return forms
}

func lintSpaces(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1 // a zero-width letter splits a word nobody sees split
		}
		return r
	}, text)
}
