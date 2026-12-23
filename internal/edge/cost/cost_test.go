package cost

import (
	"bytes"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestPriceOf(t *testing.T) {
	if _, ok := PriceOf("claude-test-0", false); ok {
		t.Fatal("an unknown model must be unpriced")
	}
	short, _ := PriceOf("claude-haiku-5-5", false)
	long, _ := PriceOf("claude-haiku-5-5", true)
	opus, _ := PriceOf("claude-opus-5-5", true)
	if short.In != 0.10 || long.In != 0.50 || opus.In != 4 || opus.W1h != 8 {
		t.Fatalf("short=%v long=%v opus=%v", short, long, opus)
	}
	if !IsLong(1, 100_000, 0) || IsLong(0, 100_000, 0) {
		t.Fatal("the long tier starts over api.LongPrompt")
	}
}

// Each category checks on its own: a write total 1.1% off fails even
// though the sum is well within 1%.
// 5.6 is priced like its 5.5 predecessor; an unlisted current model shows a
// session as unpriced.
func TestCurrentModelsArePriced(t *testing.T) {
	for now, before := range map[string]string{
		"claude-opus-5-6":   "claude-opus-5-5",
		"claude-sonnet-5-6": "claude-sonnet-5-5",
	} {
		got, ok := PriceOf(now, false)
		want, _ := PriceOf(before, false)
		if !ok || got != want {
			t.Errorf("%s = %+v (listed %v), want %+v", now, got, ok, want)
		}
	}
}

func TestCheckTolerancePerCategory(t *testing.T) {
	b := api.UsageBucket{Model: "claude-opus-5-5", Calls: 1, Input: 1000, CacheRead: 1_000_000, CacheWrite: 10_000, W1h: 10_000, Output: 5000}
	for _, tc := range []struct {
		write int64
		ok    bool
	}{{10_090, true}, {10_112, false}} {
		var r Report
		r.Add(b)
		var out bytes.Buffer
		err := r.Check(&out, Totals{Input: 1000, CacheRead: 1_000_000, CacheWrite: tc.write, Output: 5000})
		if (err == nil) != tc.ok || !tc.ok && !strings.Contains(err.Error(), "[write]") {
			t.Fatalf("write=%d err=%v\n%s", tc.write, err, out.String())
		}
	}
	var r Report
	if err := r.Check(&bytes.Buffer{}, Totals{}); err == nil {
		t.Fatal("a session with no call must fail")
	}
}

func TestEstimate(t *testing.T) {
	th, tool, txt := Assistant{Output: 1000, Signature: 500, ToolInput: 1000, Text: 100}.Estimate()
	// Tool input at the assistant fit (0.329), not the tool schema fit (0.298).
	if th != 1000-329-42 || tool != 329 || txt != 42 {
		t.Fatalf("got %d %d %d", th, tool, txt)
	}
	// Visible text over the output scales down to it: thinking is 0.
	th, tool, txt = Assistant{Output: 100, ToolInput: 1000, Text: 1000}.Estimate()
	if th != 0 || tool+txt != 100 {
		t.Fatalf("got %d %d %d", th, tool, txt)
	}
}
