package attr

import (
	"bytes"
	"encoding/json"
	"testing"
)

// The recorded hash comes from Python's json.dumps(sort_keys, compact,
// ensure_ascii=False), the harness's own form; so does the 99-byte size.
func TestMessageHashMatchesHarness(t *testing.T) {
	raw := `{"role":"user","content":[{"type":"text","text":"Olá \"demo\"\n\tline\u0001 é <b>&"},{"z":1,"a":[true,null,0.5]}]}`
	role, content, ok := decodeMessage(json.RawMessage(raw))
	if !ok {
		t.Fatal("decode")
	}
	if got := MessageHash(role, content); got != "5e4bdd619f7c24ca2f5d77f31a9ef08f5ac66a51c1959711f82eb61361f8354c" {
		t.Fatalf("hash %s", got)
	}
	var b bytes.Buffer
	canon(&b, content)
	if n := valueLen(content); n != 99 {
		t.Fatalf("python size %d (canon %s)", n, b.String())
	}
}

func TestProbeOfShortAndMidLength(t *testing.T) {
	if _, ok := probeOf(string(make([]byte, 79))); ok {
		t.Fatal("79 runes made a probe")
	}
	if p, ok := probeOf(string(bytes.Repeat([]byte("é"), 90))); !ok || len([]rune(p)) != 45 {
		t.Fatalf("90 runes: %d %v", len([]rune(p)), ok) // python clamps s[45:105]
	}
}

// Numbers hash as the transcript wrote them: the harness writes them with
// JSON.stringify (never 1.0, -0 or 1E21) and its hashes match that text, so
// canon echoes the literal instead of reformatting (Python would print 1e-07).
func TestCanonEchoesNumberLiterals(t *testing.T) {
	raw := `{"role":"assistant","content":[{"input":{"a":1e+21,"b":0.1,"c":0,"d":1,"e":1e-7,"f":0.6,"g":-0,"h":1.0}}]}`
	role, content, ok := decodeMessage(json.RawMessage(raw))
	if !ok {
		t.Fatal("decode")
	}
	var b bytes.Buffer
	canon(&b, map[string]any{"role": role, "content": content})
	if want := `{"content":[{"input":{"a":1e+21,"b":0.1,"c":0,"d":1,"e":1e-7,"f":0.6,"g":-0,"h":1.0}}],"role":"assistant"}`; b.String() != want {
		t.Fatalf("canon %s", b.String())
	}
}
