package lane

import (
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// visible is s with each control character as a space, and with none of the
// format characters that hide or turn text.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
}

// The last of the three is an older journal's.
var checkOutput = regexp.MustCompile(`(the (?:gate is red at [0-9a-f]{12}|merge of [0-9a-f]{12} with main is red|merge with main, [0-9a-f]{12}, is red))(?:, its last output)?: .*`)

// told is s as the executor says it: one line, and of a red check only that
// it is red. Who reads this may take a line of the check for one of ours.
func told(s string) string {
	return checkOutput.ReplaceAllString(oneLine(s, 1000), "$1 (its output is in log/)")
}

// Log keeps what a check printed: each line as the brain would store it, up
// to Left bytes. One goroutine writes.
type Log struct {
	W    io.Writer
	Left int
	line []byte
}

// lineMost bounds what is held of one line; gaterun.Line keeps less.
const lineMost = 4 << 10

func (l *Log) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != '\n' {
			if len(l.line) < lineMost {
				l.line = append(l.line, b)
			}
			continue
		}
		s := gaterun.Line(string(l.line)) + "\n"
		l.line = l.line[:0]
		if l.Left <= 0 {
			continue
		}
		if l.Left -= len(s); l.Left <= 0 {
			s = "[the rest is not kept]\n"
		}
		_, _ = io.WriteString(l.W, s) // a full disk must not stop the check
	}
	return len(p), nil
}
