package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

type fxCall struct {
	id, model, agent        string
	input, read, write, out int64
	split                   []int64 // 5m, 1h; nil: no TTL split on the line
	blocks                  []map[string]any
}

func fxLine(t *testing.T, c fxCall, block map[string]any) string {
	t.Helper()
	usage := map[string]any{"input_tokens": c.input, "cache_read_input_tokens": c.read,
		"cache_creation_input_tokens": c.write, "output_tokens": c.out}
	if c.split != nil {
		usage["cache_creation"] = map[string]any{"ephemeral_5m_input_tokens": c.split[0], "ephemeral_1h_input_tokens": c.split[1]}
	}
	l := map[string]any{"type": "assistant", "timestamp": "2026-12-18T10:00:00.000Z", "sessionId": "s1",
		"cwd": "/Users/alice/code/demo-app", "version": "2.1.350",
		"message": map[string]any{"id": c.id, "model": c.model, "role": "assistant",
			"content": []any{block}, "usage": usage}}
	if c.agent != "" {
		l["agentId"] = c.agent
	}
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFx(t *testing.T, path string, calls ...fxCall) {
	t.Helper()
	var lines []string
	for _, c := range calls {
		for _, b := range c.blocks {
			lines = append(lines, fxLine(t, c, b)) // one line per block, same id and usage
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// costFixture: an Opus main thread (1h writes, one call over two block
// lines, thinking as a signature only), a subagent with Sonnet (5m writes),
// Haiku short and long, an unpriced model and a copy of a main message.
func costFixture(t *testing.T) string {
	root := t.TempDir()
	m2 := fxCall{id: "m2", model: "claude-opus-5-5", input: 2, read: 1_000_000, write: 100_000, out: 25_000,
		split: []int64{0, 100_000}, blocks: []map[string]any{text("done")}}
	writeFx(t, filepath.Join(root, "demo-app", "s1.jsonl"),
		fxCall{id: "m1", model: "claude-opus-5-5", input: 2, read: 1_000_000, write: 200_000, out: 50_000,
			split: []int64{0, 200_000}, blocks: []map[string]any{
				{"type": "thinking", "thinking": "", "signature": strings.Repeat("S", 40)},
				{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": "ls"}},
			}},
		m2)
	m2.agent = "a1"
	writeFx(t, filepath.Join(root, "demo-app", "s1", "subagents", "agent-a1.jsonl"),
		fxCall{id: "m3", model: "claude-sonnet-5-5", agent: "a1", input: 3, read: 500_000, write: 400_000, out: 100_000,
			split: []int64{400_000, 0}, blocks: []map[string]any{text("hello world")}},
		fxCall{id: "m4", model: "claude-haiku-5-5", agent: "a1", input: 1, read: 120_000, out: 10_000,
			split: []int64{0, 0}, blocks: []map[string]any{text("x")}},
		fxCall{id: "m6", model: "claude-haiku-5-5", agent: "a1", input: 1, read: 50_000, out: 10_000,
			split: []int64{0, 0}, blocks: []map[string]any{text("z")}},
		fxCall{id: "m5", model: "claude-test-0", agent: "a1", input: 10, out: 10,
			blocks: []map[string]any{text("y")}},
		m2)
	return root
}

// The split sums to the usage totals, prices per model (Haiku by prompt
// size, an unknown model unpriced) and counts a copied message once.
func TestCostDrySplitsAtListPrice(t *testing.T) {
	var out bytes.Buffer
	if err := costDry(costFixture(t), "s1", &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{
		"check uncached=+0.00% read=+0.00% write=+0.00% output=+0.00% sum=+0.00% unsplit_write=0",
		// opus: read 2M x 0.20 + 1h 300k x 8 + out 75k x 20
		"0.40       0.00       2.40     1.50    4.30",
		// sonnet: read 500k x 0.10 + 5m 400k x 2.5 + out 100k x 10
		"0.05       1.00       0.00     1.00    2.05",
		"claude-haiku-5-5(long)",
		"claude-test-0",
		"unpriced",
		"6.39",
		"share tokens: generated=5.5%",
		"share usd: generated=39.6% read=7.1% write=53.2% uncached=0.0% (unpriced excluded: [claude-test-0])",
		"prices: https://platform.claude.com/docs/en/about-claude/pricing retrieved 2026-12-22",
		"check source: transcript rows, the rows the split sums: only write is independent",
		// main: 2 messages, output 75000, signature 40 B, tool input 20 B, text 4 B; thinking = the rest
		"main         2   75000           0           40            20       4   74991 100.0%       7 0.0%  2 0.0%",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if t.Failed() {
		t.Log(s)
	}
}

// A line without the TTL split leaves its write unsplit: the write check
// fails instead of guessing a TTL.
func TestCostDryUnsplitWriteFails(t *testing.T) {
	root := t.TempDir()
	writeFx(t, filepath.Join(root, "demo-app", "s1.jsonl"),
		fxCall{id: "m1", model: "claude-opus-5-5", input: 2, read: 1000, write: 500, out: 100, blocks: []map[string]any{text("a")}})
	var out bytes.Buffer
	err := costDry(root, "s1", &out)
	if err == nil || !strings.Contains(err.Error(), "[write sum]") || !strings.Contains(out.String(), "unsplit_write=500") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
}

// A split short of cache_creation within the tolerance passes the check,
// and the write it leaves without a TTL is shown next to $total, not priced 0.
func TestCostDryShortSplitShowsUnpricedWrite(t *testing.T) {
	root := t.TempDir()
	writeFx(t, filepath.Join(root, "demo-app", "s1.jsonl"),
		fxCall{id: "m1", model: "claude-opus-5-5", input: 2, read: 1000, write: 100_000, out: 100,
			split: []int64{0, 99_500}, blocks: []map[string]any{text("a")}})
	var out bytes.Buffer
	if err := costDry(root, "s1", &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	total := ""
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "total ") && strings.Contains(l, "99500") {
			total = l
		}
	}
	if !strings.HasSuffix(total, "+ unpriced_write=500 tokens") || !strings.Contains(out.String(), "write=-0.50%") {
		t.Fatalf("total %q\n%s", total, out.String())
	}
}

// The brain path splits the brain's buckets, checks them against the run
// totals it reads separately, and adds the transcripts' assistant split; a
// category the buckets miss fails the check.
func TestCostCheckAgainstBrainRuns(t *testing.T) {
	home := t.TempDir()
	if err := config.WriteSecret(agentTokenFile(home), []byte("ult_agent_test\n")); err != nil {
		t.Fatal(err)
	}
	buckets := []api.UsageBucket{
		{Model: "claude-opus-5-5", Calls: 2, Input: 4, Output: 75_000, CacheRead: 2_000_000, CacheWrite: 300_000, W1h: 300_000},
		{Agent: "a1", Model: "claude-sonnet-5-5", Calls: 1, Input: 3, Output: 100_000, CacheRead: 500_000, CacheWrite: 400_000, W5m: 400_000},
	}
	runs := []api.AgentRun{{ID: "s1", Kind: "main"}, {ID: "a1", Kind: "subagent"}}
	runs[0].Tokens = api.Tokens{Input: 4, Output: 75_000, CacheRead: 2_000_000, CacheWrite: 300_000}
	runs[1].Tokens = api.Tokens{Input: 3, Output: 100_000, CacheRead: 500_000, CacheWrite: 400_000}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.Query().Get("session"))
		switch r.URL.Path {
		case api.SessionsPath + "/s1/usage":
			_ = json.NewEncoder(w).Encode(buckets)
		case api.RunsPath:
			_ = json.NewEncoder(w).Encode(runs)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	var out bytes.Buffer
	if err := costCheck(ctx, home, srv.URL, costFixture(t), "s1", &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{
		"check uncached=+0.00% read=+0.00% write=+0.00% output=+0.00% sum=+0.00% unsplit_write=0",
		"0.40       0.00       2.40     1.50    4.30", // opus, as in the dry fixture
		"0.05       1.00       0.00     1.00    2.05", // sonnet
		"main         2   75000",                      // assistant split read from the transcripts
		"check source: brain run totals (/v1/runs)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q\n%s", want, s)
		}
	}
	if len(paths) != 2 || paths[0] != api.SessionsPath+"/s1/usage?" || paths[1] != api.RunsPath+"?s1" {
		t.Errorf("requests %v", paths)
	}
	// Buckets that lost the subagent's writes miss the run totals.
	buckets[1].CacheWrite, buckets[1].W5m = 0, 0
	out.Reset()
	if err := costCheck(ctx, home, srv.URL, t.TempDir(), "s1", &out); err == nil || !strings.Contains(err.Error(), "[write sum]") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
}
