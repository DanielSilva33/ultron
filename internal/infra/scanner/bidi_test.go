package scanner

import "testing"

func TestBidi(t *testing.T) {
	for _, r := range "\u202A\u202B\u202C\u202D\u202E\u2066\u2067\u2068\u2069" {
		if !Bidi(r) {
			t.Errorf("U+%04X is a bidi control", r)
		}
		if Control(r) {
			t.Errorf("U+%04X must stay outside Control: ingest keeps its semantics", r)
		}
	}
	for _, r := range "a\u05D0\u0627\u200E\u200F\u2029\u202F\u206A \n" {
		if Bidi(r) {
			t.Errorf("U+%04X is not a bidi embedding, override or isolate", r)
		}
	}
}
