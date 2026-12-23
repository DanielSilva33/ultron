package card

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

func sp(s string) *string { return &s }
func ip(n int) *int       { return &n }

var now = time.Date(2026, 12, 17, 14, 8, 0, 0, time.UTC)

func detail() api.RunDetail {
	start, end := now.Add(-44*time.Minute), now.Add(-6*time.Minute)
	return api.RunDetail{
		Run: api.AgentRun{ID: "a1b2c3d4e5f60718", ProjectSlug: "demo-app", Item: sp("DEMO-7"), Agent: "backend-dev",
			Model: sp("opus"), Effort: sp("high"), Status: "killed", StartedAt: start, LastSeen: end, EndedAt: &end,
			Tokens: api.Tokens{Input: 2000, CacheRead: 200000, CacheWrite: 10000, Output: 9400}},
		LastMark: &api.RunMark{TS: now.Add(-9 * time.Minute), Text: "handler + red test done | next: migration, then dbtest"},
		Events: []api.RunEvent{
			{Type: "tool_post", Tool: sp("Edit")},
			{Type: "tool_fail", Tool: sp("Bash"), ExitCode: ip(1)},
			{Type: "commit", Tool: sp("Bash"), ExitCode: ip(0)},
			{Type: "tool_post", Tool: sp("Read")},
			{Type: "tool_denied", Tool: sp("Bash")},
		},
	}
}

func gitState() Git {
	return Git{Branch: "main", Base: "6b73ae7", Head: "a41c9e2",
		Commits: []Commit{{"a41c9e2", "Add the handler"}, {"9f00c1d", "Add the red test"}},
		Dirty:   []string{" M handlers/x.go", "A  handlers/x_test.go", "?? migrations/040_y.sql"}}
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s mismatch:\n%s\nwant\n%s", name, got, want)
	}
}

func TestRenderGolden(t *testing.T) {
	w := WIP{Ref: "refs/wip/a1b2c3d4e5f60718", SHA: "c0ffee1"}
	got := Render(detail(), gitState(), w, now)
	golden(t, "card", got)
	if again := Render(detail(), gitState(), w, now); again != got {
		t.Error("not deterministic")
	}

	bare := api.RunDetail{Run: api.AgentRun{ID: "r2", ProjectSlug: "demo-app", Agent: "main", Status: "running",
		StartedAt: now.Add(-time.Minute), LastSeen: now}}
	golden(t, "card-nogit", Render(bare, Git{Err: "cwd gone"}, WIP{Note: "skipped"}, now))
}

func TestRenderStaysUnderCap(t *testing.T) {
	g := gitState()
	g.Commits, g.Dirty = nil, nil
	for i := 0; i < 40; i++ {
		g.Commits = append(g.Commits, Commit{fmt.Sprintf("%07x", i), strings.Repeat("é", 100)})
		g.Dirty = append(g.Dirty, "?? "+strings.Repeat("d", 200))
	}
	d := detail()
	d.LastMark.Text = strings.Repeat("m", 200)
	got := Render(d, g, WIP{Note: "failed: " + strings.Repeat("e", 500)}, now)
	if len(got) > MaxBytes || !strings.HasSuffix(got, "…") || !strings.Contains(got, "+30 more") {
		t.Errorf("%d bytes:\n%s", len(got), got)
	}
	if small := Render(detail(), gitState(), WIP{}, now); len(small) > MaxBytes || strings.HasSuffix(small, "…") {
		t.Errorf("typical card cut or over cap: %d", len(small))
	}
}

// A bidi override (U+202E), an isolate, a line separator, a zero-width or
// another default-ignorable character (Hangul filler, variation selector,
// CGJ) in agent-authored text cannot reorder or hide what prints.
func TestPrintableDropsFormatCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"Fix \u202Egnp.exe":                "Fix \uFFFDgnp.exe",
		"a\u2066b\u2069c\u202Ad\u202C":     "a\uFFFDb\uFFFDc\uFFFDd\uFFFD",
		"line\u2028next\u2029end":          "line\uFFFDnext\uFFFDend",
		"zero\u200Bwidth\u200D\uFEFF":      "zero\uFFFDwidth\uFFFD",
		"esc\x1b[31m red\u009b":            "esc\uFFFD[31m red\uFFFD",
		"plain · ✓ café":                   "plain · ✓ café",
		"hangul\u3164fill\u115Fer":         "hangul\uFFFDfill\uFFFDer",
		"vs\uFE0F16 cgj\u034F x\U000E0100": "vs\uFFFD16 cgj\uFFFD x\uFFFD",
		"soft\u00ADhyphen\u180Bmongol":     "soft\uFFFDhyphen\uFFFDmongol",
		"run\u200B\u200C\u202E\x1bof four": "run\uFFFDof four",
	} {
		if got := printable(in); got != want {
			t.Errorf("printable(%q) = %q, want %q", in, got, want)
		}
	}
}

// ULT-21c: every bidi embedding, override and isolate control is dropped.
func TestPrintableDropsEveryBidiControl(t *testing.T) {
	for _, r := range "\u202A\u202B\u202C\u202D\u202E\u2066\u2067\u2068\u2069" {
		if got := printable("a" + string(r) + "b"); got != "a\uFFFDb" {
			t.Errorf("printable(U+%04X) = %q", r, got)
		}
	}
	if got := printable("a\u05D0b"); got != "a\u05D0b" {
		t.Errorf("an RTL letter survives: %q", got)
	}
}
