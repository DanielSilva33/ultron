package api

import "testing"

func TestBarredKeepsEveryLineBehindTheBar(t *testing.T) {
	for in, want := range map[string]string{
		"":             "  | ",
		"a\nb":         "  | a\n  | b",
		"a\r\nb\rc":    "  | a\n  | b\n  | c",
		"a\vb\fc":      "  | a\n  | b\n  | c",
		"a\u0085b\n\n": "  | a\n  | b\n  | \n  | ",
		"a\u2028b":     "  | a\n  | b",
	} {
		if got := Barred(in); got != want {
			t.Errorf("Barred(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInQuotesLeavesNoLookalikeOfAQuote(t *testing.T) {
	for _, q := range []string{`"`, "＂", "″", "‟", "„", "“", "”", "«", "»", "〝", "〞", "〟", "\u275d", "\u275e", "\u02ba", "\u05f4",
		"\u02ee", "\u2036", "\U0001f676", "\U0001f677", "\U0001f678"} {
		if got := InQuotes("a" + q + "b"); got != `"a'b"` {
			t.Errorf("%U: %s", []rune(q)[0], got)
		}
	}
}
