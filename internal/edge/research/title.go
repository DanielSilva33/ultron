package research

import (
	"bytes"
	"html"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/unicode/norm"
)

// What TitleCheck says. A link whose title differs stays: the writer sees
// both titles, and the page's own is the one to print.
const (
	TitleMatches = "matches"
	TitleDiffers = "differs"
)

var metaCharsetRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)<meta\s[^>]{0,300}?charset\s*=\s*["']?\s*([a-z0-9_:.-]+)`)
})

// pageTitle is the page's title as one line of plain text, "" when it has
// none. The charset is the BOM's, the header's, the page's own, in that
// order, and a guess between UTF-8 and Windows-1252 last.
func pageTitle(body []byte, charset string) string {
	switch {
	case bytes.HasPrefix(body, []byte("\xef\xbb\xbf")):
		charset = "utf-8"
	case bytes.HasPrefix(body, []byte("\xff\xfe")):
		charset = "utf-16le"
	case bytes.HasPrefix(body, []byte("\xfe\xff")):
		charset = "utf-16be"
	case charset == "":
		if m := metaCharsetRE().FindSubmatch(body[:min(len(body), 4096)]); m != nil {
			charset = string(m[1])
			if strings.HasPrefix(strings.ToLower(charset), "utf-16") {
				charset = "utf-8" // it was read as ASCII, so it is not UTF-16
			}
		}
	}
	if enc, err := htmlindex.Get(charset); err == nil {
		if out, err := enc.NewDecoder().Bytes(body); err == nil {
			body = out
		}
	}
	t := rawTitle(body)
	if !utf8.Valid(t) {
		t, _ = charmap.Windows1252.NewDecoder().Bytes(t)
	}
	return plain(html.UnescapeString(string(t)), titleMost)
}

// rawTitle finds the first title element, past comments and the elements
// whose content is not the page's own markup: an svg has titles too.
func rawTitle(page []byte) []byte {
	low := lowerASCII(page)                  // the same length, whatever the bytes are
	skip := func(from int, end string) int { // the index after end, or the page's
		if i := bytes.Index(low[from:], []byte(end)); i >= 0 {
			return from + i + len(end)
		}
		return len(low)
	}
	for i := 0; i < len(low); {
		n := bytes.IndexByte(low[i:], '<')
		if n < 0 {
			return nil
		}
		i += n
		if bytes.HasPrefix(low[i:], []byte("<!--")) {
			i = skip(i+4, "-->")
			continue
		}
		end := i + 1
		for end < len(low) && (low[end] >= 'a' && low[end] <= 'z' || low[end] >= '0' && low[end] <= '9' || low[end] == '-') {
			end++
		}
		name := string(low[i+1 : end])
		i = tagEnd(low, end)
		switch name {
		case "title":
			to := bytes.Index(low[i:], []byte("</title"))
			if to < 0 {
				return nil
			}
			return page[i : i+to]
		case "script", "style", "noscript", "template", "textarea", "iframe", "svg", "math":
			i = skip(i, "</"+name)
		}
	}
	return nil
}

func lowerASCII(b []byte) []byte {
	out := bytes.Clone(b)
	for i, c := range out {
		if c >= 'A' && c <= 'Z' {
			out[i] = c + 'a' - 'A'
		}
	}
	return out
}

// tagEnd is the index after the '>' that closes the tag, past quoted values.
func tagEnd(b []byte, i int) int {
	for ; i < len(b); i++ {
		switch b[i] {
		case '>':
			return i + 1
		case '=':
			for i+1 < len(b) && (b[i+1] == ' ' || b[i+1] == '\n' || b[i+1] == '\t' || b[i+1] == '\r') {
				i++
			}
			if i+1 < len(b) && (b[i+1] == '"' || b[i+1] == '\'') {
				n := bytes.IndexByte(b[i+2:], b[i+1])
				if n < 0 {
					return len(b)
				}
				i += 2 + n
			}
		}
	}
	return len(b)
}

// plain makes a page's text pass the rule of the answer's own fields, at
// most characters long.
func plain(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case unicode.IsSpace(r):
			return ' '
		case unsafeRune(r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > most {
		s = strings.TrimSpace(string([]rune(s)[:most-1])) + "…"
	}
	return s
}

var titlePartRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\s+[-–—·•/:]\s+|\s*[|»«\]\[]\s*|:\s+`)
})

// siteSepRE is what sets a site's name apart at the end of a title.
var siteSepRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\s+[-–—·•/]\s+|\s*[|»«\\]\s*`)
})

// claimSepRE is what sets a name apart in a claim: people use more marks than
// sites do.
var claimSepRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\s+[-–—·•/]\s+|\s*[|»«\\]\s*|[:,]\s+`)
})

func titleCheck(claim, page, host string) string {
	if sameTitle(claim, page, host) {
		return TitleMatches
	}
	return TitleDiffers
}

// sameTitle is false on a clear mismatch only. A site puts its name, an id
// or a section around a title, and people shorten one: the claim is held
// against every run of the page title's parts. The site's own name is no
// evidence, on either side: a front page or a wall carries it too.
func sameTitle(claim, page, host string) bool {
	claim, page = dropSiteName(claim, page, host)
	claim, page = dropSharedEnd(claim, page)
	c, p := words(claim), words(page)
	site := siteWords(host)
	if cc, pp := unnamed(c, site), unnamed(p, site); len(cc) > 0 && len(pp) > 0 {
		c = cc
	} else {
		// One of them is the site's name and nothing else: right for a front
		// page, whose title opens with that name.
		return strings.HasPrefix(strings.Join(p, " ")+" ", strings.Join(c, " ")+" ")
	}
	// "Lecture 2" is another page than "Lecture 1", however alike.
	if numbersDiffer(c, p) {
		return false
	}
	if hasRun(p, c) {
		return true
	}
	// A course page often has its code and a year for a title.
	if codeAlone(c, unnamed(p, site)) {
		return true
	}
	parts := titlePartRE().Split(page, -1)
	parts = parts[:min(len(parts), 12)]
	for i := range parts {
		var run []string
		for _, part := range parts[i:] {
			run = append(run, unnamed(words(part), site)...)
			if alike(c, run) >= 0.6 {
				return true
			}
		}
	}
	return false
}

// dropSiteName takes off both titles a name the host spells only in part, as
// "MIT OpenCourseWare" for ocw.mit.edu, when the claim sets it apart, in any
// position, beside something else. A name is short: more words are a title.
func dropSiteName(claim, page, host string) (string, string) {
	said := claimSepRE().Split(claim, -1)
	if len(said) < 2 {
		return claim, page
	}
	labels := siteWords(host)
	labels = labels[:max(len(labels)-1, 0)] // the "ai" or "io" at its end names no site
	parts := siteSepRE().Split(page, -1)
	for _, part := range siteSepRE().Split(page, -1) {
		name := words(part)
		if left := len(unnamed(name, labels)); len(name) > 3 || left == 0 || left == len(name) {
			continue // unnamed takes a name spelled whole
		}
		same := func(s string) bool { return slices.Equal(words(s), name) }
		if slices.ContainsFunc(said, same) {
			said, parts = slices.DeleteFunc(said, same), slices.DeleteFunc(parts, same)
		}
	}
	return strings.Join(said, ", "), strings.Join(parts, " | ")
}

// dropSharedEnd takes the claim's last part off both titles when the page has
// it as a part too: that is where a site signs, under a name its host may not
// spell.
func dropSharedEnd(claim, page string) (string, string) {
	c := siteSepRE().Split(claim, -1)
	if len(c) < 2 {
		return claim, page
	}
	end := strings.Join(words(c[len(c)-1]), " ")
	p := siteSepRE().Split(page, -1)
	rest := slices.DeleteFunc(slices.Clone(p), func(part string) bool { return strings.Join(words(part), " ") == end })
	if len(rest) == len(p) {
		return claim, page
	}
	return strings.Join(c[:len(c)-1], " | "), strings.Join(rest, " | ")
}

// hasRun reports whether ws holds run, word after word.
func hasRun(ws, run []string) bool {
	return strings.Contains(" "+strings.Join(ws, " ")+" ", " "+strings.Join(run, " ")+" ")
}

// alike is the share of the letters of a and b that are in shared words, 0 to 1.
func alike(a, b []string) float64 {
	have := map[string]int{}
	total, shared := 0, 0
	for _, w := range a {
		have[w]++
		total += utf8.RuneCountInString(w)
	}
	for _, w := range b {
		n := utf8.RuneCountInString(w)
		total += n
		if have[w] > 0 {
			have[w]--
			shared += 2 * n
		}
	}
	if total == 0 {
		return 0
	}
	return float64(shared) / float64(total)
}

// numbersDiffer reports a word both titles number, with no number in common.
func numbersDiffer(a, b []string) bool {
	numbered := func(ws []string) map[string]map[string]bool {
		m := map[string]map[string]bool{}
		for i := 1; i < len(ws); i++ {
			if isNumber(ws[i]) && !isNumber(ws[i-1]) {
				if m[ws[i-1]] == nil {
					m[ws[i-1]] = map[string]bool{}
				}
				m[ws[i-1]][strings.TrimLeft(ws[i], "0")] = true
			}
		}
		return m
	}
	other := numbered(b)
	for w, ns := range numbered(a) {
		if len(other[w]) == 0 {
			continue
		}
		common := false
		for n := range ns {
			common = common || other[w][n]
		}
		if !common {
			return true
		}
	}
	return false
}

// codeAlone reports a page title that is a claimed code and numbers, no more:
// beside other words, as in "CS50x: Sign up", the code says nothing.
func codeAlone(claim, page []string) bool {
	found := false
	for _, w := range page {
		switch {
		case isCode(w) && slices.Contains(claim, w):
			found = true
		case !isNumber(w):
			return false
		}
	}
	return found
}

// isCode is a word like cs50x or cs231n.
func isCode(w string) bool {
	return len(w) >= 4 && strings.ContainsAny(w, "0123456789") && strings.ContainsFunc(w, unicode.IsLetter)
}

func isNumber(w string) bool {
	return strings.IndexFunc(w, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

// words folds case, accents and punctuation away.
func words(s string) []string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// siteWords are the labels of a host, which its titles often repeat.
func siteWords(host string) []string {
	return strings.FieldsFunc(strings.ToLower(host), func(r rune) bool { return r == '.' || r == '-' })
}

// unnamed is ws without the site's name: a label of its host, or the words
// that spell one, as "Khan Academy" does for khanacademy.org.
func unnamed(ws, labels []string) []string {
	var out []string
	for i := 0; i < len(ws); {
		if n := nameLen(ws[i:], labels); n > 0 {
			i += n
			continue
		}
		out = append(out, ws[i])
		i++
	}
	return out
}

// nameLen is how many words at the start of ws spell one of the labels.
func nameLen(ws, labels []string) int {
	for _, rest := range labels {
		for n, w := range ws {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, w); !ok {
				break
			}
			if rest == "" {
				return n + 1
			}
		}
	}
	return 0
}
