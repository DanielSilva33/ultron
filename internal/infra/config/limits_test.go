package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestLimitSourcesTolerantLoadStrictCheck(t *testing.T) {
	home := t.TempDir()
	cfg := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
"limits":{"sources":[
 {"path":"/Users/alice/.cache/limits.json","shape":"pixel","meter":"anthropic-plan"},
 {"path":"relative.json","shape":"pixel","meter":"anthropic-plan"},
 {"path":"/Users/alice/a.json","shape":"codex","meter":"anthropic-plan"},
 {"path":"/Users/alice/b.json","shape":"claude-statusline","meter":"none"}]}}`
	if err := os.WriteFile(ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := LoadUser(home)
	if err != nil {
		t.Fatalf("a bad limits block broke LoadUser: %v", err)
	}
	if _, err := LoadHook(home); err != nil {
		t.Fatalf("a bad limits block broke the hook: %v", err)
	}
	srcs, err := u.LimitSources(home)
	if len(srcs) != 1 || srcs[0].Meter != domain.MeterAnthropicPlan || srcs[0].Shape != domain.ShapePixel {
		t.Errorf("good source lost: %+v", srcs)
	}
	for _, want := range []string{"sources[1].path", "sources[2].shape", "sources[3].meter"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %s: %v", want, err)
		}
	}

	u.Limits = []byte(`{"sources":[{"path":"/a","shape":"pixel","meter":"anthropic-plan","extra":1}]}`)
	if _, err := u.LimitSources(home); err == nil {
		t.Error("unknown key in a source accepted")
	}
	// No block is the file `ultron statusline` writes; an empty list is none.
	u.Limits = nil
	want := LimitSource{Path: filepath.Join(home, "limits.json"), Shape: domain.ShapeClaudeStatusline, Meter: domain.MeterAnthropicPlan}
	if srcs, err := u.LimitSources(home); len(srcs) != 1 || srcs[0] != want || err != nil {
		t.Errorf("no block: %v %v", srcs, err)
	}
	u.Limits = []byte(`{"sources":[]}`)
	if srcs, err := u.LimitSources(home); len(srcs) != 0 || err != nil {
		t.Errorf("an empty list: %v %v", srcs, err)
	}
}
