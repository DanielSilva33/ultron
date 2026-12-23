package eval

import (
	"os"
	"strings"
	"testing"
)

// The set example in docs/eval.md is the format's first reader: it must pass
// --validate's checks that need no corpus.
func TestReadmeSetExampleValidates(t *testing.T) {
	b, err := os.ReadFile("../../docs/eval.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "One JSON object, unknown keys rejected:\n\n```json\n")
	if !ok {
		t.Fatal("docs/eval.md: set example not found")
	}
	body, _, _ := strings.Cut(after, "\n```")
	src, err := parse([]byte(body), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Set.Validate(nil); err != nil {
		t.Fatalf("the example of docs/eval.md fails its own validation: %v", err)
	}
}
