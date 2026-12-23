package lane

import (
	"context"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/research"
)

// TestSourceLengthsReachTheWriter: what code saw and what the session claims
// are two fields in both briefs, each with its rule.
func TestSourceLengthsReachTheWriter(t *testing.T) {
	r, b, _, play, w := contentLooper(t, "DEMO-1")
	write(t, play, "answer", strings.ReplaceAll(answerOf(linkA, linkB), `"why":`, `"minutes":20,"why":`))
	r.Research.Check = func(ctx context.Context, item string, a research.Answer) (research.File, error) {
		f, err := w.check(ctx, item, a)
		for i := range f.Links {
			if f.Links[i].URL == linkA {
				f.Links[i].MinutesChecked, f.Links[i].PageMinutes = true, 21
			}
		}
		return f, err
	}
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })

	if s := played(t, play, "DEMO-1-research-0"); !strings.Contains(s, "never a guess, and left out when you did not see it") {
		t.Errorf("the research brief:\n%s", s)
	}
	for name, rule := range map[string]string{
		"DEMO-1-writer-0":   "A length nobody checked is no reason to leave a good source out.",
		"DEMO-1-reviewer-0": "A video's or a playlist's length that is not in main and is neither page_minutes nor, where minutes_checked is false, minutes is an M finding.",
	} {
		rules, data, _ := strings.Cut(played(t, play, name), "\n"+dataHeading+"\n")
		if !strings.Contains(rules, rule) {
			t.Errorf("%s: no rule in\n%s", name, rules)
		}
		lines := strings.Split(strings.TrimSpace(data), "\n")
		if len(lines) != 2 {
			t.Fatalf("%s: the data is\n%s", name, data)
		}
		if l := lines[0]; !strings.Contains(l, linkA) || !strings.Contains(l, `"minutes":20,`) || !strings.Contains(l, `"minutes_checked":true,"page_minutes":21,`) {
			t.Errorf("%s: a checked length: %s", name, l)
		}
		if l := lines[1]; !strings.Contains(l, linkB) || !strings.Contains(l, `"minutes":20,`) || !strings.Contains(l, `"minutes_checked":false,`) || strings.Contains(l, "page_minutes") {
			t.Errorf("%s: a claimed length: %s", name, l)
		}
	}
}
