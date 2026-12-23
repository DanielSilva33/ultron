package lane

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// crediting are the lines that name another author, a tool or a session as
// the one behind a commit: a name of this list with any mark behind it, or a
// tool's own sentence or address. A mark that goes on with a sentence, or that
// ends a quoted key, is none: a quote, a bracket or a semicolon counts with a
// colon or a name behind it. Any other word and colon is a paragraph, though git
// reads the last one as a trailer. The first group is what may be quoted
// whatever the rest is.
var crediting = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(` +
	`co[\p{Pd}_\s]*author(?:s|ed)?(?:[\p{Pd}_\s]*by)?` +
	`|(?:authored|co-?committed|co-?developed|signed[\p{Pd}_]off|co-?written|implemented|coded|developed|built|reviewed|acked|approved|tested|reported|requested|suggested|helped|assisted|ai[\p{Pd}_]assisted|mentored|generated|created|written|made)[\p{Pd}_]by` +
	`|(?:generated|assisted|made|paired|pair[\p{Pd}_]programmed)[\p{Pd}_]with|on[\p{Pd}_]behalf[\p{Pd}_]of|thanks[\p{Pd}_]to` +
	`|(?:claude|claude[\p{Pd}_]code|codex|copilot|cursor|gemini|chatgpt|agent|ai)[\p{Pd}_]session(?:[\p{Pd}_](?:id|url|link))?` +
	`)(?:[\s\p{Z}]+\p{Pd}|[\s\p{Z}]*[^\p{L}\p{N}\s\p{Z}_\x{2010}\x{2011}'\x{2019}.,\x60");-]|[\s\p{Z}]*[");](?:[^\p{L}\p{N}]*[:=]|[^\p{L}\p{N}]*(?-i:\p{Lu})))` +
	`|^[^\p{L}\p{N}]*(?:(?:co[\p{Pd}_\s]*authored|co-?written|generated|built|made|written|created|implemented|coded|developed)[\p{Pd}_\s]+(?:with|by|using)\b|authors?[\s\p{Z}]*[:=]).{0,40}\b` + tools + `\b` +
	`|\bno-?reply@(?:anthropic|openai)\.com` +
	`|generated with .{0,40}claude|claude\.ai/code/session`)

const tools = `(?:claude|codex|copilot|chatgpt|gemini|aider|devin|windsurf|anthropic|openai)`

// wrapped is the rest of a sentence that names a tool, on a line of its own: a
// small letter first, and an article before the tool.
var wrapped = regexp.MustCompile(`^\s*[a-z]+ (?:with|by|using) (?:the|an?) (?i:` + tools + `)\b`)

// alike writes the letters of other alphabets that a reader takes for ours as
// ours: Cyrillic, then Greek and two of Latin's own.
var alike = strings.NewReplacer(pairs(
	"\u0430\u0435\u043e\u0440\u0441\u0443\u0445\u0456\u0455\u0501\u04bb\u0458\u051d\u0410\u0412\u0415\u041e\u0420\u0421\u0422\u041d\u041c\u041a\u0425\u0423\u0406\u0405"+
		"\u03bf\u03b1\u03c5\u03bd\u03b9\u03c1\u0391\u0392\u0395\u0397\u0399\u039f\u03a1\u03a4\u03a5\u0131\u0261",
	"aeopcyxisdhjwABEOPCTHMKXYIS"+"oauvipABEHIOPTYig")...)

func pairs(from, to string) (out []string) {
	for i, r := range []rune(from) {
		out = append(out, string(r), to[i:i+1])
	}
	return out
}

const creditRefused = "commit %.12s carries a trailer or an attribution line: %s"

// credit is the first line of a message that credits somebody or something
// else, quoted, and "" when none does.
func credit(message string) string {
	for l := range strings.FieldsFuncSeq(message, func(r rune) bool { return strings.ContainsRune("\n\r\v\f\u0085\u2028\u2029", r) }) {
		// What shows nothing hides no name.
		l = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, l)
		m := crediting.FindStringSubmatch(wrapped.ReplaceAllLiteralString(alike.Replace(norm.NFKC.String(l)), ""))
		switch {
		case m == nil:
			continue
		case !scanner.Suspicious(l): // the whole line, before it is cut
			return strconv.Quote(oneLine(l, 120))
		case m[1] != "":
			return m[1] + ": [not shown]"
		}
		return "[not shown]"
	}
	return ""
}
