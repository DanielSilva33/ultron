package scanner

import (
	"strings"
	"testing"
)

// Texts of n bytes that make a mask look at the same place again and again.
var shapes = map[string]func(n int) string{
	"a word on each line": func(n int) string { return repeat("abcdefghij\n", n) },
	"a path on each line": func(n int) string { return repeat("internal/infra/scanner/testdata/one/two\n", n) },
	"a list of words":     func(n int) string { return repeat("- abcdefghij\n", n) },
	"words apart":         func(n int) string { return repeat("abcdefghij\n\n", n) },
	"hashes in one run":   func(n int) string { return repeat(`{"id":"`+checksum+`"},`, n) },
	"ids in one run":      func(n int) string { return repeat(videoID+"§", n) },
	"words and hashes":    func(n int) string { return repeat("ok\n"+checksum+"\nso\n- ab12cd34\n", n) },
	"a hash, then words":  func(n int) string { return checksum + "\n" + repeat("abcdefghij\n", n) },
	"markup, then hashes": func(n int) string {
		return strings.Repeat("*", n/2) + "§" + repeat(checksum+"§", n/4) + strings.Repeat("*", n/4)
	},
}

func repeat(s string, n int) string { return strings.Repeat(s, n/len(s)) }

func read(s string) (bytes int) {
	meter = func(n int) { bytes += n }
	defer func() { meter = nil }()
	MaskDoc(s)
	Torn(s)
	return bytes
}

// Four times the text is read in about four times the bytes. It counts, so a
// loaded machine changes nothing.
func TestAMaskGrowsWithItsText(t *testing.T) {
	for name, shape := range shapes {
		small, big := read(shape(2<<10)), read(shape(8<<10))
		if big > 5*small {
			t.Errorf("%s: %d bytes read for 2 KiB, %d for 8 KiB", name, small, big)
		}
	}
}
