package cost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge"
)

// A line over the transcript cap is skipped, not held: the message on it is
// not counted.
func TestReadAssistantSkipsOversizeLine(t *testing.T) {
	msg := func(id, text string) []byte {
		b, err := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{
			"id": id, "model": "claude-opus-5-5", "usage": map[string]any{"output_tokens": 10},
			"content": []any{map[string]any{"type": "text", "text": text}}}})
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}
	var b []byte
	b = append(b, msg("msg_1", "hello")...)
	b = append(b, msg("msg_big", strings.Repeat("x", edge.MaxTranscriptLine))...)
	b = append(b, msg("msg_2", "world")...)
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var a Assistant
	if err := ReadAssistant(p, map[string]string{}, &a); err != nil {
		t.Fatal(err)
	}
	if a.Messages != 2 || a.Text != 10 || a.Output != 20 {
		t.Fatalf("assistant = %+v, want 2 messages, 10 text bytes, 20 output", a)
	}
}
