// Package research turns what a research session answered into a file of
// links a writer may use. The session reads the web and its word is not
// taken: the answer is read against a strict schema, every link is opened
// again here, and the page's own title is held against the claimed one.
package research

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const (
	linksMost   = 20
	urlMost     = 1000
	titleMost   = 200
	authorMost  = 100
	summaryMost = 400
	whyMost     = 200
	answerMost  = 256 << 10 // bytes; 20 full links are under half of it
)

// Link is one source as the session described it.
type Link struct {
	URL      string `json:"url"`
	Title    string `json:"title"`
	Author   string `json:"author"` // or the institution
	Kind     string `json:"kind"`
	Language string `json:"language"` // en, pt-BR
	Access   string `json:"access"`
	Summary  string `json:"summary"`
	Why      string `json:"why"` // it is worth the reader's time
	// Minutes is how long a video is, 0 when the session did not see it.
	Minutes Minutes `json:"minutes,omitempty"`
}

// Answer is what a research session's last message must be.
type Answer struct {
	Links []Link `json:"links"`
}

const kindVideo = "video"

var (
	kinds      = []string{"course", kindVideo, "article", "paper"}
	accesses   = []string{"free", "account", "paid"}
	languageRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z]{2}(-[A-Z]{2})?$`)
	})
)

// Schema goes to --json-schema for the research session; ReadAnswer holds
// the same bounds and more, for a harness that does not.
const Schema = `{"type":"object","additionalProperties":false,"required":["links"],"properties":{"links":{"type":"array","minItems":1,"maxItems":20,` +
	`"items":{"type":"object","additionalProperties":false,"required":["url","title","author","kind","language","access","summary","why"],"properties":{` +
	`"url":{"type":"string","pattern":"^https://","maxLength":1000},` +
	`"title":{"type":"string","minLength":1,"maxLength":200,"description":"as the page gives it; plain text, no backtick, no line break"},` +
	`"author":{"type":"string","minLength":1,"maxLength":100},` +
	`"kind":{"enum":["course","video","article","paper"]},` +
	`"language":{"type":"string","pattern":"^[a-z]{2}(-[A-Z]{2})?$"},` +
	`"access":{"enum":["free","account","paid"]},` +
	`"summary":{"type":"string","minLength":1,"maxLength":400,"description":"plain text, no backtick, no line break"},` +
	`"why":{"type":"string","minLength":1,"maxLength":200,"description":"plain text, no backtick, no line break"},` +
	`"minutes":{"type":"integer","description":"of a video only: its length, where you saw it; leave it out when you did not"}}}}}}`

// ReadAnswer takes the whole answer or none of it. Its errors name the link
// and the field, never the text: they may go into a brief.
func ReadAnswer(b []byte) (Answer, error) {
	var a Answer
	if len(b) > answerMost {
		return Answer{}, fmt.Errorf("the answer is over %d bytes", answerMost)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return Answer{}, errors.New("the answer is not of the schema")
	}
	if _, err := dec.Token(); err != io.EOF {
		return Answer{}, errors.New("the answer goes on after its end")
	}
	if n := len(a.Links); n == 0 || n > linksMost {
		return Answer{}, fmt.Errorf("the answer has %d links, want 1 to %d", n, linksMost)
	}
	seen := map[string]int{}
	for i, l := range a.Links {
		for _, text := range []*string{&l.Title, &l.Author, &l.Summary, &l.Why} {
			*text = emojiStyle.Replace(*text)
		}
		a.Links[i] = l
		u, why := address(l.URL)
		if why == "" {
			why = l.fault()
		}
		if why != "" {
			return Answer{}, fmt.Errorf("link %d: %s", i+1, why)
		}
		if first := seen[pageKey(u)]; first > 0 {
			return Answer{}, fmt.Errorf("link %d: the url of link %d again", i+1, first)
		}
		seen[pageKey(u)] = i + 1
	}
	return a, nil
}

// emojiStyle takes off the two selectors that say how an emoji is drawn. Real
// titles carry them, and stored they could still spell a hidden text.
var emojiStyle = strings.NewReplacer("\ufe0e", "", "\ufe0f", "")

// fault says which field breaks its rule, "" when none does.
func (l Link) fault() string {
	for _, f := range []struct {
		name, text string
		most       int
	}{
		{"title", l.Title, titleMost},
		{"author", l.Author, authorMost},
		{"summary", l.Summary, summaryMost},
		{"why", l.Why, whyMost},
	} {
		switch {
		case strings.TrimSpace(f.text) == "":
			return "no " + f.name
		case utf8.RuneCountInString(f.text) > f.most:
			return fmt.Sprintf("the %s is over %d characters", f.name, f.most)
		case strings.ContainsFunc(f.text, unsafeRune):
			return "the " + f.name + " has a backtick, a line break or a character that does not show"
		}
	}
	switch {
	case !slices.Contains(kinds, l.Kind):
		return "the kind is not one of " + strings.Join(kinds, ", ")
	case !slices.Contains(accesses, l.Access):
		return "the access is not one of " + strings.Join(accesses, ", ")
	case !languageRE().MatchString(l.Language):
		return "the language is not a code like en or pt-BR"
	}
	return ""
}

// unsafeRune is what could end a line or a fence in a brief, or hide text in
// one. Cf holds the bidi marks scanner.Bidi leaves out, zero-width
// characters and tags. Variation selectors, the Hangul fillers and the blank
// Braille pattern show nothing either, and can spell a hidden text.
func unsafeRune(r rune) bool {
	return r == '`' || r == utf8.RuneError || r == '\u2800' || scanner.Control(r) || scanner.Bidi(r) ||
		unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// address reads a url a link or a redirect may have. Which addresses its
// host leads to is the dialer's question.
func address(s string) (u *url.URL, why string) {
	if len(s) > urlMost {
		return nil, fmt.Sprintf("the url is over %d characters", urlMost)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("\"<>\\^`{|}", r) }) {
		return nil, "the url has a character that must be escaped"
	}
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return nil, "the url does not parse"
	case u.Scheme != "https":
		return nil, "the url is not https"
	case u.User != nil:
		return nil, "the url carries a user name"
	case u.Hostname() == "":
		return nil, "the url has no host"
	case u.Port() != "" && u.Port() != "443":
		return nil, "the url names a port other than 443"
	}
	return u, ""
}

// pageKey is equal for two spellings of one page.
func pageKey(u *url.URL) string {
	if canonical, ok := youtube(u); ok {
		return canonical
	}
	k := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") + strings.TrimRight(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		k += "?" + u.RawQuery
	}
	return k
}
