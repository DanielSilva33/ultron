package api

import (
	"strings"
	"unicode"
)

// A stored text is printed inside quotes or behind a bar, and it can do
// neither of two things: end its quotes, or start a line. So what stands
// outside of both is written by code, whatever the text says.

// oneLine spaces every rune that breaks a line or moves a cursor.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
}

// InQuotes is s as one quoted line; a quote mark in it, of any script,
// becomes an apostrophe.
func InQuotes(s string) string {
	return `"` + strings.Map(func(r rune) rune {
		if strings.ContainsRune("\"＂″‟„\u275d\u275e\u02ba\u02ee\u05f4\u2036\U0001f676\U0001f677\U0001f678", r) || unicode.In(r, unicode.Pi, unicode.Pf) || r >= '〝' && r <= '〟' {
			return '\''
		}
		return r
	}, oneLine(s)) + `"`
}

const bar = "  | "

// Barred is s with every line behind a bar, whatever rune breaks it.
func Barred(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\v', '\f', '\u0085', '\u2028', '\u2029':
			return '\n'
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
	return bar + strings.ReplaceAll(s, "\n", "\n"+bar)
}
