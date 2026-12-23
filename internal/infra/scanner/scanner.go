// Package scanner decides whether a short free-text field may be stored. It
// fails closed: anything that looks like a credential is replaced whole.
// A field passes a rule table of known key shapes, then an entropy check for
// random tokens no rule names.
//
// The threat model is an accidental leak into the local 0600 spool, not an
// adversary. Known gaps: Unicode lookalikes and zero-width or split tokens
// pass; a camel-case passphrase with digits can pass the entropy rule; a hit
// is not yet logged as a finding with a transcript pointer.
package scanner

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

const Quarantined = "[quarantined]"

type rule struct {
	name string
	re   *regexp.Regexp
	// skip, when set, exempts the match s[lo:hi] (the first group, if any).
	skip func(s string, lo, hi int) bool
}

func (r rule) match(s string) bool {
	if r.skip == nil {
		return r.re.MatchString(s)
	}
	for _, loc := range r.re.FindAllStringSubmatchIndex(s, -1) {
		lo, hi := loc[0], loc[1]
		if len(loc) >= 4 && loc[2] >= 0 {
			lo, hi = loc[2], loc[3]
		}
		if !r.skip(s, lo, hi) {
			return true
		}
	}
	return false
}

const assignment = `(?:pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret)\s*[:=]\s*\S{3,}`

// notAlnum stands in for a leading \b: RE2's \b counts "_" as a word
// character, so DB_PASSWORD= or x_<uuid> would hide the value.
const notAlnum = `(?:^|[^A-Za-z0-9])`

var rules = []rule{
	{name: "aws", re: regexp.MustCompile(notAlnum + `(?:AKIA|ASIA)[A-Za-z0-9_-]{4,}`)},
	{name: "github", re: regexp.MustCompile(notAlnum + `(?:gh[pousr]_|github_pat_)[A-Za-z0-9_-]{4,}`)},
	{name: "anthropic", re: regexp.MustCompile(notAlnum + `sk-ant-[A-Za-z0-9_-]{6,}`)},
	{name: "openai", re: regexp.MustCompile(notAlnum + `sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{6,}`)},
	{name: "stripe", re: regexp.MustCompile(notAlnum + `(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{6,}|` + notAlnum + `whsec_[A-Za-z0-9]{6,}`)},
	{name: "abacatepay", re: regexp.MustCompile(notAlnum + `abc_(?:dev|prod)_[A-Za-z0-9]{6,}`)},
	// Product sk- keys and any other sk/rk/pk prefix.
	{name: "sk-key", re: regexp.MustCompile(notAlnum + `(?:sk|rk|pk)[-_][A-Za-z0-9_-]{6,}`)},
	{name: "slack", re: regexp.MustCompile(notAlnum + `xox[abprse]-[A-Za-z0-9-]{4,}|hooks\.slack\.com/services/`)},
	{name: "resend", re: regexp.MustCompile(notAlnum + `re_[A-Za-z0-9]{6,}_[A-Za-z0-9]{12,}`)},
	{name: "google", re: regexp.MustCompile(notAlnum + `AIza[A-Za-z0-9_-]{4,}`)},
	{name: "gitlab", re: regexp.MustCompile(notAlnum + `glpat-[A-Za-z0-9_-]{4,}`)},
	{name: "ultron", re: regexp.MustCompile(notAlnum + `ult_(?:edge|agent|operator|owner)_[A-Za-z0-9_-]{4,}`)},
	{name: "jwt", re: regexp.MustCompile(notAlnum + `eyJ[A-Za-z0-9_-]{8,}\.`)},
	{name: "pem", re: regexp.MustCompile(`-----BEGIN`)},
	{name: "url-password", re: regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*:/+[^/\s:@]*:[^/\s@]+@`)},
	{name: "assignment", re: regexp.MustCompile(`(?i)` + notAlnum + assignment)},
	{name: "bearer", re: regexp.MustCompile(`(?i)` + notAlnum + `bearer\s+[A-Za-z0-9._~+/=-]{12,}`)},
	// Railway, Heroku and Postmark tokens are bare UUIDs. Claude session ids
	// are too, but they live in id fields, which are not scanned.
	{name: "uuid", re: regexp.MustCompile(notAlnum + `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}(?:$|[^A-Za-z0-9])`)},
	// 32+ hex digits (openssl rand -hex, Datadog, md5-like keys), except a
	// lowercase 40 nothing names as a key: a full git sha-1. Shorter hex is
	// an abbreviated sha. The trailing edge is checked in skipHex, since
	// consuming it would hide an adjacent match.
	hexRule,
}

var hexRule = rule{name: "hex", re: regexp.MustCompile(notAlnum + `([0-9a-fA-F]{32,})`), skip: skipHex}

func skipHex(s string, lo, hi int) bool {
	if hi < len(s) && class(s[hi]) != 0 {
		return true // part of a longer word
	}
	m := s[lo:hi]
	if hi < len(s) && s[hi] == '@' {
		return false // URL userinfo
	}
	return len(m) == 40 && strings.ToLower(m) == m && !keyed(s[:lo])
}

// keyWindow is how far before a value a credential keyword still names it
// (`"api_key", "<v>"`, `token, <v>`).
const keyWindow = 16

// keyed reports whether the text before a value assigns it or names it as
// a credential.
func keyed(pre string) bool {
	pre = strings.TrimRight(pre, " \t\"'`")
	if strings.HasSuffix(pre, "=") || strings.HasSuffix(pre, ":") || strings.HasSuffix(pre, "=>") {
		return true
	}
	return named(pre)
}

// named reports whether a credential keyword sits just before a value: in
// the last keyWindow bytes, or anywhere in the key token that ends there
// (HEROKU_API_KEY_PRODUCTION_APP, "Railway token (project prod)").
func named(pre string) bool {
	pre = strings.TrimRight(pre, " \t\"'`:=>")
	w := strings.ToLower(pre[max(0, len(pre)-keyWindow):] + " " + keyToken(pre))
	for _, k := range []string{"key", "token", "secret", "pass", "pwd", "auth", "cred"} {
		if strings.Contains(w, k) {
			return true
		}
	}
	return false
}

// keyToken returns the identifier run that ends pre, after one trailing
// parenthesized qualifier.
func keyToken(pre string) string {
	if strings.HasSuffix(pre, ")") {
		if i := strings.LastIndexByte(pre, '('); i >= 0 {
			pre = strings.TrimRight(pre[:i], " \t")
		}
	}
	i := len(pre)
	for i > 0 && (class(pre[i-1]) != 0 || strings.IndexByte("_.-", pre[i-1]) >= 0) {
		i--
	}
	return pre[i:]
}

// docUUID replaces the uuid rule in ScanDoc. In curated docs a bare UUID is
// a session or record id (memory frontmatter carries originSessionId), so
// only one a credential keyword names is flagged; an assigned one is the
// assignment rule's. The trailing edge is checked here, as in skipHex.
var docUUID = rule{
	name: "uuid",
	re:   regexp.MustCompile(notAlnum + `([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`),
	skip: func(s string, lo, hi int) bool {
		return hi < len(s) && class(s[hi]) != 0 || !named(s[:lo])
	},
}

// docAssignment replaces the assignment rule in ScanDoc. It skips one prose
// shape: a word, then "pass" labelling a list ("Truth pass: marketing, app
// and docs"), which titles plan items. A line-start or comma-led "pass:",
// a later key: pair in the line or table cell, a passphrase, a value with a digit or
// symbol, or any other keyword still matches.
var docAssignment = rule{
	name: "assignment",
	re:   regexp.MustCompile(`(?i)` + notAlnum + `(` + assignment + `)`),
	skip: func(s string, lo, _ int) bool {
		line, pre := s[lo:], s[:lo]
		if i := strings.IndexAny(line, "\n|"); i >= 0 {
			line = line[:i] // a table cell is its own field
		}
		if i := strings.LastIndexByte(pre, '\n'); i >= 0 {
			pre = pre[i+1:]
		}
		return passList.MatchString(line) && proseLead.MatchString(pre) &&
			!laterPair.MatchString(line[strings.IndexByte(line, ':')+1:])
	},
}

var (
	passList  = regexp.MustCompile(`^(?i:pass)\s*:\s*[A-Za-z]+,\s+\S`)
	proseLead = regexp.MustCompile(`[A-Za-z][ \t]+$`)
	laterPair = regexp.MustCompile(`[A-Za-z0-9_-]\s*[:=]`)
)

// off turns every check off. Only the canary negative control sets it, via
// export_test.go, to show which planted values reach the scanner at all.
var off atomic.Bool

// Scan names the first check that flags s, or returns "".
func Scan(s string) string { return first(s, false) }

// ScanDoc is Scan for the doc index (edge and brain): the same checks, with
// docUUID and docAssignment in place of the uuid and assignment rules.
func ScanDoc(s string) string { return first(s, true) }

// DocRules names every check of ScanDoc that flags s: whoever lets one pass
// must hear of the next.
func DocRules(s string) (names []string) {
	scan(s, true, func(name string) bool { names = append(names, name); return true })
	return names
}

func first(s string, doc bool) (name string) {
	scan(s, doc, func(n string) bool { name = n; return false })
	return name
}

// scan gives each check that flags s to found, until that wants no more.
func scan(s string, doc bool, found func(name string) bool) {
	if off.Load() {
		return
	}
	count(s)
	for _, r := range rules {
		if doc {
			switch r.name {
			case "uuid":
				r = docUUID
			case "assignment":
				r = docAssignment
			}
		}
		if r.match(s) && !found(r.name) {
			return
		}
	}
	if randomToken(s) {
		found("entropy")
	}
}

// Suspicious reports whether s looks like it holds a credential.
func Suspicious(s string) bool { return Scan(s) != "" }

func tokenRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("+/_=-", r)
}

// randomToken looks for a token of 20+ alphanumerics that reads as random
// rather than as words. Base64 separators stay inside a token so a key with
// a "/" is judged whole; hex parts are dropped first, since the hex rule owns
// them and a sha inside a URL or a Go pseudo-version is not a secret.
func randomToken(s string) bool {
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool { return !tokenRune(r) }) {
		if randomWord(tok) {
			return true
		}
	}
	return false
}

func randomWord(tok string) bool {
	tok = dropMemoryIDs(tok)
	return len(tok) >= 20 && random(dropHexParts(tok))
}

// memoryID is an Ultron memory id, mem_<ULID> as domain.NewMemoryID builds
// it: the first digit of a ULID is 0 until the year 3084. An id is a name,
// not a credential, and one in a heading would quarantine a whole file.
var memoryID = regexp.MustCompile(`^mem_0[0-9A-HJKMNP-TV-Z]{25}$`)

// dropMemoryIDs takes the ids out of a path or a key=value; whatever stands
// beside one is judged without it.
func dropMemoryIDs(tok string) string {
	if !strings.Contains(tok, "mem_0") {
		return tok
	}
	parts := strings.FieldsFunc(tok, func(r rune) bool { return r == '/' || r == '=' })
	return strings.Join(slices.DeleteFunc(parts, memoryID.MatchString), "/")
}

func dropHexParts(tok string) string {
	parts := strings.FieldsFunc(tok, func(r rune) bool { return strings.ContainsRune("+/_=-", r) })
	keep := parts[:0]
	for _, p := range parts {
		if !(len(p) >= 7 && strings.Trim(p, "0123456789abcdefABCDEF") == "" && strings.ContainsAny(p, "0123456789")) {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, "/")
}

const (
	minTokenLen = 20
	minEntropy  = 3.5 // bits per character
	maxSegLen   = 2.6 // mean word length below which a token is noise
	softSegLen  = 3.2 // word length a token may reach if it also lacks vowels or has scattered digits
	maxVowels   = 0.22
	minDigitRun = 3
)

// random scores a token on three signals calibrated against the
// repo, the internal docs and Go's net/http and go/* sources versus random
// base62/base36/base64: Shannon entropy, the mean length of its words
// (camelCase, acronyms, digit runs), the vowel share of its letters and the
// number of separate digit runs. Words are long and vowel-rich; keys are not.
func random(tok string) bool {
	var n, up, low, dig, vow, segs, digitRuns int
	var freq [128]int
	prev := 0
	for i := 0; i < len(tok); i++ {
		b := tok[i]
		c := class(b)
		if c == 0 {
			prev = 0
			continue
		}
		n++
		freq[b]++
		switch c {
		case clUpper:
			up++
		case clLower:
			low++
		case clDigit:
			dig++
		}
		if strings.IndexByte("aeiouAEIOU", b) >= 0 {
			vow++
		}
		switch {
		case prev == 0, (c == clDigit) != (prev == clDigit):
			segs++
			if c == clDigit {
				digitRuns++
			}
		case c == clUpper && prev == clLower:
			segs++
		case c == clLower && prev == clUpper && i >= 2 && class(tok[i-2]) == clUpper:
			segs++ // HTTPServer splits before the S
		}
		prev = c
	}
	if n < minTokenLen || dig == 0 || up+low == 0 {
		return false
	}
	var h float64
	for _, f := range freq {
		if f > 0 {
			p := float64(f) / float64(n)
			h -= p * math.Log2(p)
		}
	}
	if h < minEntropy {
		return false
	}
	seg := float64(n) / float64(segs)
	vowels := float64(vow) / float64(up+low)
	return seg < maxSegLen || seg < softSegLen && (vowels < maxVowels || digitRuns >= minDigitRun)
}

const (
	clUpper = 1 + iota
	clLower
	clDigit
)

func class(b byte) int {
	switch {
	case b >= 'A' && b <= 'Z':
		return clUpper
	case b >= 'a' && b <= 'z':
		return clLower
	case b >= '0' && b <= '9':
		return clDigit
	}
	return 0
}

// OneLine keeps the first non-empty line with each run of control
// characters made one space, trimmed to max bytes on a rune boundary, or
// Quarantined when it looks like a secret.
func OneLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if s = strings.TrimSpace(spaceControls(s)); s == "" {
		return ""
	}
	// Only the kept prefix is stored; the slack catches a key cut at max.
	if Suspicious(Truncate(s, max+512)) {
		return Quarantined
	}
	return Truncate(s, max)
}

// Field returns s, or Quarantined when it looks like a secret, or "" when
// it holds a control character. It is for single-token fields (paths,
// enums) that OneLine would reshape: a reshaped path names another file.
func Field(s string) string {
	switch {
	case s == "":
	case Suspicious(s):
		return Quarantined
	case HasControl(s):
		return ""
	}
	return s
}

// Control is a C0 or C1 control character or DEL: what the brain's text
// checks refuse and a terminal may act on (C1 CSI, U+009B, is ESC [).
func Control(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }

// Bidi is a bidirectional embedding, override or isolate control
// (U+202A-202E, U+2066-2069): invisible text that reorders what a terminal
// shows. It is not a Control, so ingest and validation keep their rules.
func Bidi(r rune) bool { return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 }

// HasControl reports whether s holds a Control rune.
func HasControl(s string) bool { return strings.IndexFunc(s, Control) >= 0 }

func spaceControls(s string) string {
	if !HasControl(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	in := false
	for _, r := range s {
		if Control(r) {
			if !in {
				b.WriteByte(' ')
			}
			in = true
			continue
		}
		in = false
		b.WriteRune(r)
	}
	return b.String()
}

// Truncate cuts s to at most max bytes without splitting a rune.
func Truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
