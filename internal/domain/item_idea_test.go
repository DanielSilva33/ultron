package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestIdeaAskIsReadBack(t *testing.T) {
	if q := IdeaAsk([]string{"DEMO-4"}); !strings.HasPrefix(q, "DEMO-4 is there already and waits for your ok: shall I build it as part of this idea?") {
		t.Errorf("question = %q", q)
	}
	for _, ids := range [][]string{{"DEMO-4"}, {"DEMO-4", "ULT-21b-eval", "OTHER-22"}} {
		if got := IdeaAsked(IdeaAsk(ids)); !slices.Equal(got, ids) {
			t.Errorf("read back %q, want %q", got, ids)
		}
	}
	for _, q := range []string{"", "Which week?", "the planner asks: " + IdeaAsk([]string{"DEMO-4"}), IdeaAsk([]string{"DEMO-4"}) + " And the rest?",
		strings.Replace(IdeaAsk([]string{"DEMO-4", "DEMO-5"}), "DEMO-5", "the rest", 1)} {
		if got := IdeaAsked(q); got != nil {
			t.Errorf("%q names %q", q, got)
		}
	}
	for a, want := range map[string]bool{"yes": true, " Yes.\n": true, "sim": true, "": false, "no": false, "yes, but only the grey": false, "Pode sim": true, "pode tocar, vambora": true, "Sure, go ahead!": true, "pode ser depois": false,
		"não pode": false, "please": false, "ok?": false, "sim, 4": false, "pode 5": false, "sim, mas só o cinza": false, "by no means": false, "yesterday": false} {
		if SaidYes(a) != want {
			t.Errorf("SaidYes(%q) = %v", a, !want)
		}
	}
}
