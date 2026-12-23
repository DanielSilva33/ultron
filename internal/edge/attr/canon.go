package attr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// msgHash is the harness's message hash: sha256 of Python's
// json.dumps(m, sort_keys=True, separators=(",", ":"), ensure_ascii=False).
func msgHash(role string, content any) [32]byte {
	var b bytes.Buffer
	canon(&b, map[string]any{"role": role, "content": content})
	return sha256.Sum256(b.Bytes())
}

func canon(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(x.String())
	case string:
		quote(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			canon(b, e)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			quote(b, k)
			b.WriteByte(':')
			canon(b, x[k])
		}
		b.WriteByte('}')
	default: // Go values a caller built, never a decoded line
		j, _ := json.Marshal(x)
		b.Write(j)
	}
}

// MessageHash is msgHash in hex, as api-request tails name messages.
func MessageHash(role string, content any) string {
	h := msgHash(role, content)
	return hex.EncodeToString(h[:])
}

// quote escapes as Python's ensure_ascii=False encoder does: only the quote,
// the backslash and control characters.
func quote(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\b':
			b.WriteString(`\b`)
		case c == '\f':
			b.WriteString(`\f`)
		case c < 0x20:
			b.WriteString(`\u00`)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		default:
			b.WriteByte(c)
		}
		i++
	}
	b.WriteByte('"')
}

// pyLen is len(json.dumps(v, ensure_ascii=False)) in UTF-8 bytes for compact
// JSON written by the harness: Python's default separators add one space
// after every structural ',' and ':'. The ratios were fitted on this size.
func pyLen(raw []byte) int64 {
	n, in, esc := int64(len(raw)), false, false
	for _, c := range raw {
		switch {
		case esc:
			esc = false
		case in && c == '\\':
			esc = true
		case c == '"':
			in = !in
		case !in && (c == ',' || c == ':'):
			n++
		}
	}
	return n
}

// probeOf is the 60-rune middle slice the spike matched rendered attachments
// on; ok is false under 80 runes (too short to be a reliable probe).
func probeOf(s string) (string, bool) {
	n := utf8.RuneCountInString(s)
	if n < 80 {
		return "", false
	}
	r := []rune(s)
	return string(r[n/2 : min(n/2+60, n)]), true
}

func contains(s, p string) bool { return p != "" && strings.Contains(s, p) }
