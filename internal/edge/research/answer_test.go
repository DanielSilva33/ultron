package research

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func good() Link {
	return Link{URL: "https://www.example.com/a", Title: "Attention Is All You Need", Author: "Someone", Kind: "paper", Language: "en", Access: "free",
		Summary: "The transformer.", Why: "Everything after it builds on it."}
}

func answer(t *testing.T, links ...Link) []byte {
	t.Helper()
	b, err := json.Marshal(Answer{Links: links})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadAnswerTakesTheLongestFields(t *testing.T) {
	l := good()
	// Characters, not bytes.
	l.Title, l.Author = strings.Repeat("é", 200), strings.Repeat("é", 100)
	l.Summary, l.Why, l.Language = strings.Repeat("é", 400), strings.Repeat("é", 200), "pt-BR"
	links := []Link{l}
	for i := 1; i < linksMost; i++ {
		l.URL = fmt.Sprintf("https://www.example.com/%d?q=1", i)
		links = append(links, l)
	}
	a, err := ReadAnswer(answer(t, links...))
	if err != nil || !slices.Equal(a.Links, links) {
		t.Fatal(err)
	}
}

func TestResearchFieldsRejectControlAndLength(t *testing.T) {
	set := map[string]func(*Link, string){
		"title":   func(l *Link, s string) { l.Title = s },
		"author":  func(l *Link, s string) { l.Author = s },
		"summary": func(l *Link, s string) { l.Summary = s },
		"why":     func(l *Link, s string) { l.Why = s },
	}
	most := map[string]int{"title": 200, "author": 100, "summary": 400, "why": 200}
	hidden := map[string]string{"newline": "\n", "return": "\r", "tab": "\t", "escape": "\x1b", "C1": "\u009b", "backtick": "`", "override": "\u202e",
		"isolate": "\u2066", "mark": "\u200f", "zero width": "\u200b", "tag": "\U000e0041", "line separator": "\u2028", "not UTF-8": "\ufffd",
		"variation selector": "\ufe00", "mongolian selector": "\u180b", "supplement selector": "\U000e0100", "hangul filler": "\u3164", "choseong filler": "\u115f", "braille blank": "\u2800"}
	for field, put := range set {
		refused := func(what, text, want string) {
			t.Helper()
			l := good()
			put(&l, text)
			_, err := ReadAnswer(answer(t, good0(), l))
			if err == nil || !strings.Contains(err.Error(), "link 2: ") || !strings.Contains(err.Error(), want) {
				t.Errorf("%s, %s: %v", field, what, err)
			}
			if err != nil && strings.Contains(err.Error(), "KEEPOUT") {
				t.Errorf("%s, %s: the error repeats the text", field, what)
			}
		}
		for what, c := range hidden {
			refused(what, "KEEPOUT"+c+"b", "does not show")
		}
		refused("too long", strings.Repeat("a", most[field]+1), fmt.Sprintf("the %s is over %d characters", field, most[field]))
		refused("blank", "  ", "no "+field)
	}
}

// Emoji in a title carry these two, so they are taken off, not refused.
func TestReadAnswerDropsTheEmojiSelectors(t *testing.T) {
	l := good()
	l.Title, l.Author, l.Summary, l.Why = "Go \u26a1\ufe0f", "A\ufe0e", "S \u2764\ufe0f", "W\ufe0f"
	a, err := ReadAnswer(answer(t, l))
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Links[0]; got.Title != "Go \u26a1" || got.Author != "A" || got.Summary != "S \u2764" || got.Why != "W" {
		t.Errorf("%+q", []string{got.Title, got.Author, got.Summary, got.Why})
	}
	l.Title = "\ufe0f"
	if _, err := ReadAnswer(answer(t, l)); err == nil || !strings.Contains(err.Error(), "no title") {
		t.Errorf("a title of a selector only: %v", err)
	}
}

func good0() Link { l := good(); l.URL = "https://www.example.com/first"; return l }

func TestReadAnswerRefusesALink(t *testing.T) {
	for want, change := range map[string]func(*Link){
		"kind is not one of":          func(l *Link) { l.Kind = "podcast" },
		"access is not one of":        func(l *Link) { l.Access = "Free" },
		"language is not a code":      func(l *Link) { l.Language = "English" },
		"url is not https":            func(l *Link) { l.URL = "http://www.example.com/a" },
		"carries a user name":         func(l *Link) { l.URL = "https://example.com@evil.example.com/" },
		"port other than 443":         func(l *Link) { l.URL = "https://www.example.com:8443/" },
		"has no host":                 func(l *Link) { l.URL = "https:///a" },
		"must be escaped":             func(l *Link) { l.URL = "https://www.example.com/a b" },
		"url is over 1000 characters": func(l *Link) { l.URL = "https://www.example.com/" + strings.Repeat("a", 1000) },
	} {
		l := good()
		change(&l)
		if _, err := ReadAnswer(answer(t, l)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
}

func TestReadAnswerRefusesARepeatedURL(t *testing.T) {
	for _, again := range []string{"https://www.example.com/a", "https://WWW.example.com:443/a/", "https://www.example.com./a#part"} {
		l := good()
		l.URL = again
		if _, err := ReadAnswer(answer(t, good(), l)); err == nil || err.Error() != "link 2: the url of link 1 again" {
			t.Errorf("%s: %v", again, err)
		}
	}
	l := good()
	l.URL += "?v=2"
	if _, err := ReadAnswer(answer(t, good(), l)); err != nil {
		t.Errorf("another query is another page: %v", err)
	}
}

func TestReadAnswerRefusesTheWhole(t *testing.T) {
	var many []Link
	for i := range linksMost + 1 {
		l := good()
		l.URL = fmt.Sprintf("https://www.example.com/%d", i)
		many = append(many, l)
	}
	one := string(answer(t, good()))
	for _, c := range []struct{ in, want string }{
		{string(answer(t, many...)), "21 links"},
		{`{"links":[]}`, "0 links"},
		{`null`, "0 links"},
		{one + one, "goes on after its end"},
		{strings.Replace(one, `"why"`, `"orders":"x","why"`, 1), "not of the schema"},
		{"Here it is: " + one, "not of the schema"},
		{one + strings.Repeat(" ", answerMost), "bytes"},
	} {
		if _, err := ReadAnswer([]byte(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%.40s: %v, want %q", c.in, err, c.want)
		}
	}
}

// The schema is a text of its own: this holds it to the reader's bounds.
func TestSchemaHasTheReadersBounds(t *testing.T) {
	type prop struct {
		MaxLength int
		Enum      []string
		Pattern   string
	}
	var s struct {
		Properties struct {
			Links struct {
				MaxItems int
				Items    struct {
					Required   []string
					Properties map[string]prop
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(Schema), &s); err != nil {
		t.Fatal(err)
	}
	l := s.Properties.Links
	p := l.Items.Properties
	if l.MaxItems != linksMost || p["url"].MaxLength != urlMost || p["title"].MaxLength != titleMost || p["author"].MaxLength != authorMost ||
		p["summary"].MaxLength != summaryMost || p["why"].MaxLength != whyMost || p["language"].Pattern != languageRE().String() ||
		!slices.Equal(p["kind"].Enum, kinds) || !slices.Equal(p["access"].Enum, accesses) {
		t.Errorf("the schema and the reader differ: %+v", l)
	}
	var fields map[string]any
	b, _ := json.Marshal(Link{Minutes: 1})
	_ = json.Unmarshal(b, &fields)
	// All but minutes: a session that did not see a length says nothing.
	if len(l.Items.Required) != len(fields)-1 || slices.Contains(l.Items.Required, "minutes") || len(p) != len(fields) {
		t.Errorf("%d fields, the schema requires %d and has %d", len(fields), len(l.Items.Required), len(p))
	}
	for _, f := range l.Items.Required {
		if _, ok := fields[f]; !ok {
			t.Errorf("no field %s", f)
		}
	}
}
