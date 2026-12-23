package turns

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestStripTakesAWholeHarnessBlock(t *testing.T) {
	const o, c = "<system-reminder>", "</system-reminder>"
	for name, tc := range map[string]struct{ in, want string }{
		"plain":                      {"ask " + o + "BODY" + c + " more", "ask \n more"},
		"attributes, odd case":       {"ask <System-Reminder id=1>BODY</SYSTEM-reminder > more", "ask \n more"},
		"a quoted close":             {"ask " + o + "BODY says " + c + " BODY rest" + c + " more", " more"},
		"two quoted closes":          {o + "BODY " + c + " BODY " + c + " BODY " + c + "more", "more"},
		"a nested block":             {"ask " + o + "BODY " + o + "BODY" + c + " BODY" + c + " more", " more"},
		"a close alone":              {"BODY " + c + " more", " more"},
		"a close with no bracket":    {"BODY </system-reminder more", " more"},
		"unclosed":                   {"ask " + o + "BODY", "ask "},
		"unclosed holds another":     {"ask <command-name>BODY " + c + " BODY", "ask "},
		"another's close inside":     {"ask " + o + "BODY </command-name> BODY" + c + " more", "ask \n more"},
		"another block inside":       {"ask " + o + "BODY <command-name>BODY</command-name> BODY" + c + " more", "ask \n more"},
		"a close cut in the block":   {"ask " + o + "BODY </system-reminder BODY" + c + " more", "ask \n more"},
		"two blocks":                 {"a " + o + "BODY" + c + "b<bash-input>BODY</bash-input>c", "a \nb\nc"},
		"a person's words, no block": {"is a < b and </div> fine?", "is a < b and </div> fine?"},
	} {
		if got := strip(tc.in); got != tc.want {
			t.Errorf("%s: strip(%q) = %q, want %q", name, tc.in, got, tc.want)
		}
	}
}

// Whatever the tags do, the text between an open and the last close that
// could end it never survives.
func TestStripNeverLeavesTextBeforeAClose(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	parts := []string{"<system-reminder>", "</system-reminder>", "<command-name>", "</command-name>", "w", " "}
	for range 20000 {
		var b strings.Builder
		for range 1 + r.IntN(10) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		in := b.String()
		// The last mark decides what follows it: only a close lets text through.
		open, shut := max(strings.LastIndex(in, "<system-reminder>"), strings.LastIndex(in, "<command-name>")), max(strings.LastIndex(in, "</system-reminder>"), strings.LastIndex(in, "</command-name>"))
		got := strip(in)
		if strings.Contains(got, "<") {
			t.Fatalf("strip(%q) = %q: a tag is left", in, got)
		}
		if n := strings.Count(in, "w"); shut >= 0 && open < 0 && strings.Count(got, "w") != strings.Count(in[shut:], "w") {
			t.Fatalf("strip(%q) = %q (%d words): text before a close was kept", in, got, n)
		}
	}
}
