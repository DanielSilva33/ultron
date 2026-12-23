package edge

import (
	"path"
	"strings"
)

// maxMark caps a mark's text; OneLine adds its own slack for a cut secret.
const maxMark = 200

// MarkText returns the text of a leading `ultron mark '<text>'`, the
// checkpoint an agent chains before its next command. Only the first
// segment that runs a program counts, so `cd x && ultron mark '…' && go test`
// is a mark and `go test && ultron mark '…'` is not. Unlike CmdHead, the
// split is quote-aware: a mark's text often holds `|` or `;`.
func MarkText(cmd string) (string, bool) {
	for _, words := range shellSegments(cmd) {
		for len(words) > 0 && isAssignment(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 || skipped[path.Base(words[0])] {
			continue
		}
		if path.Base(words[0]) != "ultron" || len(words) < 2 || words[1] != "mark" {
			return "", false
		}
		return strings.Join(words[2:], " "), true
	}
	return "", false
}

// shellSegments splits cmd into words per segment, honouring quotes and
// backslashes; it stops at the first construct it does not model (a
// subshell, a heredoc, an unterminated quote), which makes the rest opaque.
func shellSegments(cmd string) [][]string {
	var segs [][]string
	var words []string
	var w strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, w.String())
			w.Reset()
			inWord = false
		}
	}
	flushSeg := func() {
		flushWord()
		segs = append(segs, words)
		words = nil
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(cmd[i+1:], '\'')
			if j < 0 {
				return segs
			}
			w.WriteString(cmd[i+1 : i+1+j])
			inWord, i = true, i+1+j
		case c == '"':
			i++
			for ; i < len(cmd) && cmd[i] != '"'; i++ {
				if cmd[i] == '\\' && i+1 < len(cmd) && strings.IndexByte("\"\\$`", cmd[i+1]) >= 0 {
					i++
				}
				w.WriteByte(cmd[i])
			}
			if i >= len(cmd) {
				return segs
			}
			inWord = true
		case c == '\\' && i+1 < len(cmd):
			i++
			if cmd[i] != '\n' {
				w.WriteByte(cmd[i])
				inWord = true
			}
		case c == ' ' || c == '\t':
			flushWord()
		case c == ';' || c == '&' || c == '|' || c == '\n':
			flushSeg()
			if i+1 < len(cmd) && (c == '&' || c == '|') && cmd[i+1] == c {
				i++
			}
		case c == '(' || c == ')' || c == '<' || c == '>' || c == '`':
			return segs
		default:
			w.WriteByte(c)
			inWord = true
		}
	}
	flushSeg()
	return segs
}
