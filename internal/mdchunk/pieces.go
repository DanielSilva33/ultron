package mdchunk

import (
	"strings"
	"unicode/utf8"
)

// MaxPieceTokens caps a piece's body: with its contextual
// header a piece still fits a 512-token embedding model.
const MaxPieceTokens = 380

// maxPieceBytes is the longest text EstimateTokens keeps within the cap.
const maxPieceBytes = 4*MaxPieceTokens - 3

// Pieces cuts a section's text into parts of at most MaxPieceTokens, at
// blank lines, keeping a fenced code block or a table whole when it fits.
// A section within the cap is one piece. Parts aim at an even size, so a
// 400-token section is two of about 200, not 380 and 20. Every piece of a
// section shares its anchor.
func Pieces(text string) []string {
	total := EstimateTokens(text)
	if total <= MaxPieceTokens {
		return []string{text}
	}
	n := (total + MaxPieceTokens - 1) / MaxPieceTokens
	target := (total + n - 1) / n
	var out []string
	cur := ""
	for _, b := range blocks(text) {
		if cur != "" && (len(cur)+2+len(b) > maxPieceBytes || EstimateTokens(cur) >= target) {
			out = append(out, cur)
			cur = ""
		}
		if cur == "" {
			cur = b
		} else {
			cur += "\n\n" + b
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// blocks splits text at blank lines outside a fence, a fenced code block or
// a run of table rows being one block, then cuts any block over the cap at
// line ends.
func blocks(text string) []string {
	var (
		out   []string
		b     strings.Builder
		fence string
		table bool
	)
	flush := func() {
		if t := strings.TrimRight(b.String(), " \t\r\n"); t != "" {
			if len(t) > maxPieceBytes {
				out = append(out, splitLines(t)...)
			} else {
				out = append(out, t)
			}
		}
		b.Reset()
	}
	for line := range strings.Lines(text) {
		trimmed := strings.TrimLeft(line, " ")
		if f := fenceOf(trimmed); f != "" && len(line)-len(trimmed) <= 3 {
			switch {
			case fence == "":
				flush()
				table = false
				fence = f
				b.WriteString(line)
				continue
			case strings.HasPrefix(f, fence):
				fence = ""
				b.WriteString(line)
				flush()
				continue
			}
		}
		if fence != "" {
			b.WriteString(line)
			continue
		}
		row := strings.HasPrefix(strings.TrimSpace(line), "|")
		if row != table {
			flush()
			table = row
		}
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		b.WriteString(line)
	}
	flush()
	return out
}

// splitLines packs whole lines into parts within the cap; a line over the
// cap is cut on a rune boundary.
func splitLines(block string) []string {
	var out []string
	var cur strings.Builder
	push := func() {
		if t := strings.TrimRight(cur.String(), " \t\r\n"); t != "" {
			out = append(out, t)
		}
		cur.Reset()
	}
	for line := range strings.Lines(block) {
		for len(line) > maxPieceBytes {
			push()
			n := maxPieceBytes
			for n > 0 && !utf8.RuneStart(line[n]) {
				n--
			}
			out = append(out, line[:n])
			line = line[n:]
		}
		if cur.Len()+len(line) > maxPieceBytes {
			push()
		}
		cur.WriteString(line)
	}
	push()
	return out
}
