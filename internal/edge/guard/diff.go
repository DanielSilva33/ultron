package guard

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// maxDiff bounds the table of Diff; above it the block is shown whole.
const maxDiff = 4 << 20

// Diff shows the lines that went and came, for the eye that approves them:
// a character that shows nothing or moves the cursor is spelled out.
func Diff(was, now []byte) string {
	a, b := strings.Split(string(was), "\n"), strings.Split(string(now), "\n")
	from := 0
	for from < len(a) && from < len(b) && a[from] == b[from] {
		from++
	}
	a, b = a[from:], b[from:]
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	// common[i][j] is how many lines a[i:] and b[j:] share, in order.
	common := make([][]int32, len(a)+1)
	whole := len(a)*len(b) > maxDiff
	for i := len(a); i >= 0 && !whole; i-- {
		common[i] = make([]int32, len(b)+1)
		for j := len(b) - 1; j >= 0 && i < len(a); j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out strings.Builder
	i, j, open := 0, 0, false
	line := func(sign, text string) {
		if !open {
			fmt.Fprintf(&out, "@@ line %d\n", from+j+1)
		}
		open = true
		out.WriteString(sign + visible(text) + "\n")
	}
	for i < len(a) || j < len(b) {
		switch {
		case !whole && i < len(a) && j < len(b) && a[i] == b[j]:
			i, j, open = i+1, j+1, false
		case i < len(a) && (whole || j == len(b) || common[i+1][j] >= common[i][j+1]):
			line("-", a[i])
			i++
		default:
			line("+", b[j])
			j++
		}
	}
	return out.String()
}

func visible(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsPrint(r) && (r != unicode.ReplacementChar || strings.HasPrefix(s[i:], string(r))) {
			b.WriteRune(r)
			continue
		}
		size := 1
		if r != unicode.ReplacementChar {
			size = len(string(r))
		}
		q := strconv.Quote(s[i : i+size])
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}
