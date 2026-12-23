package guard

import (
	"strings"
	"testing"
)

func TestDiff(t *testing.T) {
	for _, c := range [][3]string{
		{"a\nb\nc\n", "a\nb\nc\n", ""},
		{"a\nb\nc\n", "a\nx\nc\n", "@@ line 2\n-b\n+x\n"},
		{"a\nb\nc\nd\ne\n", "b\nc\nd\ne\nf\n", "@@ line 1\n-a\n@@ line 5\n+f\n"},
		{"a", "a\n", "@@ line 2\n+\n"},
		{"", "a", "@@ line 1\n-\n+a\n"},
		{"a", "a\x1b[2K\r\u202e\u200b\t\xffé", "@@ line 1\n-a\n+a\\x1b[2K\\r\\u202e\\u200b\\t\\xffé\n"}, // nothing hides from the eye that approves
	} {
		if got := Diff([]byte(c[0]), []byte(c[1])); got != c[2] {
			t.Errorf("%q to %q: %q, want %q", c[0], c[1], got, c[2])
		}
	}
	many := strings.Repeat("a\nb\n", 5000)
	if got := Diff([]byte("x\n"+many), []byte("y\n"+strings.ReplaceAll(many, "b", "c"))); strings.Count(got, "\n-") != 10001 || strings.Count(got, "\n+") != 10001 {
		t.Errorf("a long one: %d lines", strings.Count(got, "\n"))
	}
}
