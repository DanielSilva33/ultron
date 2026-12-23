package domain

import (
	"unicode"
	"unicode/utf8"
)

// UnsafeRune is a rune that hides text from a reader or splits a word past
// a scanner: controls, line separators, every format character (bidi, zero
// width, tags), variation selectors and the other invisibles. It is the one
// rule for text an agent writes and the operator approves.
func UnsafeRune(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// safeText reports whether s is UTF-8 without unsafe runes; multi allows
// newline and tab.
func safeText(s string, multi bool) bool {
	for _, r := range s {
		if UnsafeRune(r) && !(multi && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return utf8.ValidString(s)
}
