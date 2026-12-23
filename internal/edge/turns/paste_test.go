package turns

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// What the harness marks as pasted is not all a person's words, however short.
func TestAMarkedPasteIsNotTyped(t *testing.T) {
	for in, want := range map[string]string{
		"<pasted_content>a short log</pasted_content>\nplease fix the login":                              domain.OriginPasted,
		"fix this:\n<PASTED_CONTENT id=\"1\">a short log</PASTED_CONTENT>":                                domain.OriginPasted,
		"fix this:\n<pasted_content> senha: abc\na short log of the worker</pasted_content>\nand tell me": domain.OriginPasted,
		"<system-reminder><pasted_content>x</pasted_content></system-reminder>please fix the login":       domain.OriginTyped,
		"why is pasted_content kept?": domain.OriginTyped,
	} {
		row, _, _, reason := build(cand{role: domain.TurnHuman, text: in, session: "s-1", run: "s-1", ts: "2026-12-01T10:00:00Z"},
			"demo-app", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
		if reason != "" || row.Origin != want {
			t.Errorf("%q: origin %q, dropped %q; want %q", in, row.Origin, reason, want)
		}
	}
}

func TestCutPastes(t *testing.T) {
	var spaced, py, log strings.Builder
	for i := range 12 {
		fmt.Fprintf(&spaced, "func step%d(ctx context.Context) error {\n\treturn run(ctx, TAILCODE%d)\n}\n\n", i, i)
		fmt.Fprintf(&py, "def step%d(x):\n    return TAILCODE%d\n\nvalue = 1\n\n", i, i)
		fmt.Fprintf(&log, "[10:%02d:00] {\"id\":%d,\"m\":\"TAILCODE%d\"}\n\n", i, i, i)
	}
	json := `{"items":[` + strings.Repeat(`{"name":"x","value":"y"},`, 60) + `"TAILCODE"]}`
	wideJSON := `{ "items": [ ` + strings.Repeat(`{ "name": "x", "value": "y" }, `, 60) + `"TAILCODE" ] }`
	said := strings.TrimSpace(strings.Repeat("so I want the worker to retry the call twice, and then it should stop; ", 45))
	list := strings.Repeat("first look at the queue.\n\nthen at the worker (the new one).\n\n", 8)
	for name, tc := range map[string]struct {
		in     string
		pasted bool
	}{
		"spaced Go":           {"why does it fail?\n\n" + spaced.String() + "the end is mine", true},
		"spaced Python":       {"why does it fail?\n\n" + py.String() + "the end is mine", true},
		"spaced log":          {"why does it fail?\n\n" + log.String() + "the end is mine", true},
		"minified JSON":       {"why does it fail?\n" + json + "\nthe end is mine", true},
		"one-line JSON":       {"why does it fail?\n" + wideJSON + "\nthe end is mine", true},
		"a dictated prompt":   {said, false},
		"paragraphs":          {list, false},
		"a snippet in a text": {"why does it fail?\n\n\tif err != nil {\n\t\treturn err\n\t}\n\nthe end is mine", false},
	} {
		got, pasted := cutPastes(tc.in)
		if pasted != tc.pasted || !pasted && got != tc.in {
			t.Errorf("%s: pasted = %v, want %v:\n%.300s", name, pasted, tc.pasted, got)
		}
		if tc.pasted && (strings.Contains(got, "TAILCODE9") || strings.Contains(got, `"TAILCODE"`) ||
			!strings.HasPrefix(got, "why does it fail?") || !strings.HasSuffix(got, "the end is mine")) {
			t.Errorf("%s: a paste was kept or a person's words were not:\n%.600s", name, got)
		}
	}
	// Nobody types this much: only the head stays.
	long := strings.Repeat("a line of a pasted story with no code in it.\n\n", 300)
	got, pasted := cutPastes(long)
	if n := len(got); !pasted || n > pasteMax+len(pasteMark)+8 || domain.MaxTurnText >= len(long) {
		t.Errorf("a text of %d kept %d bytes, pasted = %v", len(long), n, pasted)
	}
}
