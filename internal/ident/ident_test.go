package ident

import (
	"slices"
	"strings"
	"testing"
)

func TestTokens(t *testing.T) {
	for in, want := range map[string][]string{
		"see DEMO-123.":                        {"demo-123", "demo", "123"},
		"ULT-22a lands":                        {"ult-22a", "ult", "22a"},
		"the guard_bash hook":                  {"guard_bash", "guard", "bash"},
		"edit internal/eval/corpus.go, then":   {"internal/eval/corpus.go", "internal", "eval", "corpus.go", "corpus", "go"},
		"call eval.Ranker":                     {"eval.ranker", "eval", "ranker"},
		"splitHeadings and HTTPServer":         {"splitheadings", "split", "headings", "httpserver", "http", "server"},
		"./scripts/check.sh":                   {"scripts/check.sh", "scripts", "check.sh", "check", "sh"},
		"ULTRON_TEST_DATABASE_URL":             {"ultron_test_database_url", "ultron", "test", "database", "url"},
		"pg17 and v2":                          {"pg17", "v2"},
		"plain words Postgres only, 2026 3.14": nil,
		"--skip-npm-ci":                        {"skip-npm-ci", "skip", "npm", "ci"},
	} {
		if got := Tokens(in); !slices.Equal(got, want) {
			t.Errorf("Tokens(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTokensDedupAndBounds(t *testing.T) {
	if got := Tokens("DEMO-123 demo-123 Demo-123"); !slices.Equal(got, []string{"demo-123", "demo", "123"}) {
		t.Fatalf("dedup: %q", got)
	}
	long := "a-" + strings.Repeat("b", MaxLen)
	if got := Tokens(long + " ok-1"); !slices.Equal(got, []string{"ok-1", "ok"}) {
		t.Fatalf("a run over MaxLen must drop: %q", got)
	}
	if got := Tokens("Sessão-de-login x_ş"); slices.ContainsFunc(got, func(s string) bool { return strings.ContainsFunc(s, func(r rune) bool { return r > 127 }) }) {
		t.Fatalf("non-ASCII leaked: %q", got)
	}
}

func TestAgentItem(t *testing.T) {
	for desc, want := range map[string][2]string{
		"Bob - Back - Opus | DEMO-1 run b":              {"DEMO-1", "run b"},
		"Ann - Review - Opus | DEMO-UI-K2 review of it": {"DEMO-UI-K2", "review of it"},
		"Bob - Back - Opus | DEMO-1":                    {"DEMO-1", ""},
		"a | DEMO-1 | DEMO-2 fix1":                      {"DEMO-2", "fix1"},
		"Explore DEMO-1":                                {},
		"Bob | the DEMO-1":                              {},
		"Bob | DEMO-1+DEMO-2":                           {},
		"Bob |":                                         {},
		"Bob | DEMO-1 " + strings.Repeat("é", 161):      {"DEMO-1", strings.Repeat("é", 160)},
	} {
		if item, round := AgentItem(desc); item != want[0] || round != want[1] {
			t.Errorf("AgentItem(%q) = %q, %q, want %q", desc, item, round, want)
		}
	}
}

func TestWorktreeItem(t *testing.T) {
	for rel, want := range map[string][2]string{
		".worktrees/demo/DEMO-1":     {"demo", "DEMO-1"},
		".worktrees/demo/DEMO-1/web": {"demo", "DEMO-1"},
		".worktrees/demo/.state":     {"demo", ""},
		".worktrees/demo":            {},
		"src/DEMO-1":                 {},
	} {
		if repo, item := WorktreeItem(rel); repo != want[0] || item != want[1] {
			t.Errorf("WorktreeItem(%q) = %q, %q, want %q", rel, repo, item, want)
		}
	}
}
