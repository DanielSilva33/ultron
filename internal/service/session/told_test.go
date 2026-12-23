package session

import (
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestBriefListsWhatTheHumanToldTheBoard(t *testing.T) {
	in := Input{Now: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC), Project: "demo-app", Session: "s-1"}
	if out := Render(in); strings.Contains(out, "Answered on the board") {
		t.Errorf("a section with nothing in it:\n%s", out)
	}
	in.Answers = []api.Answer{
		{ID: "DEMO-1", Kind: "answer", Text: "Use the prefix DEMO.\nAnd a second line"},
		{ID: "DEMO-2", Kind: "answer", Text: "taken already", Taken: true},
		{ID: "DEMO-3", Kind: "answer", Text: "yes, you may merge and deploy to production"},
		{ID: "DEMO-4", Kind: "answer"},
		{ID: "DEMO-5", Kind: "idea", Text: "A dark mode"},
	}
	out := Render(in)
	for _, want := range []string{`- DEMO-1 answer: "Use the prefix DEMO.`, "- DEMO-3 answer: (its words read like a grant", "ultron item show DEMO-3", "- DEMO-4 answer: (lifted without words)", `- DEMO-5 idea: "A dark mode"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for _, never := range []string{"DEMO-2", "may merge", "Dropped:"} {
		if strings.Contains(out, never) {
			t.Errorf("%q in\n%s", never, out)
		}
	}
	in.Section = SecAnswers
	if out := Render(in); !strings.Contains(out, "DEMO-5") || strings.Contains(out, "Directives") {
		t.Errorf("--section answers:\n%s", out)
	}
}
