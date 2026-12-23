package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/waste"
)

// wasteFixture writes one session under root: a main thread that launches
// agent a1 for DEMO-1, and the agent's run with a cache miss, a small read
// and a big result.
func wasteFixture(t *testing.T) (root string, now time.Time) {
	t.Helper()
	root = t.TempDir()
	ts := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	n := 0
	call := func(model string, gap time.Duration, read, w5m, w1h int64, block string) string {
		n++
		ts = ts.Add(gap)
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":"s1","cwd":"/Users/alice/demo-app","message":{"id":"msg_%d","model":%q,`+
			`"usage":{"input_tokens":3,"output_tokens":200,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}},"content":[%s]}}`+"\n",
			ts.Format(time.RFC3339), n, model, read, w5m+w1h, w5m, w1h, block)
	}
	result := func(id string, size int, extra string) string {
		return fmt.Sprintf(`{"type":"user","sessionId":"s1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}%s}`+"\n",
			id, strings.Repeat("x", size), extra)
	}
	const opus, fable = "claude-opus-5-5", "claude-fable-5-2"
	main := call(opus, time.Minute, 130_000, 0, 2_000,
		`{"type":"tool_use","id":"t1","name":"Agent","input":{"description":"Ada - dev - fable | DEMO-1","prompt":"p"}}`) +
		result("t1", 40, `,"toolUseResult":{"agentId":"a1","status":"async_launched"}`) +
		call(opus, time.Minute, 132_000, 0, 500, `{"type":"text","text":"done"}`)
	agent := call(fable, time.Second, 0, 30_000, 0,
		`{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"/Users/alice/demo-app/go.mod"}}`) +
		result("t2", 300, "") +
		call(fable, 7*time.Minute, 0, 31_000, 0,
			`{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"cd /Users/alice/demo-app && go test ./... 2>&1"}}`) +
		result("t3", 9_000, "") +
		call(fable, time.Second, 31_000, 4_000, 0, `{"type":"text","text":"handback"}`)
	for p, body := range map[string]string{"s1.jsonl": main, "s1/subagents/agent-a1.jsonl": agent} {
		p = filepath.Join(root, "demo-app", p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, ts.Add(time.Minute)
}

func runWaste(t *testing.T, now time.Time, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	code = wasteMain(args, now, &o, &e)
	return code, o.String(), e.String()
}

func TestWasteSessionReport(t *testing.T) {
	root, now := wasteFixture(t)
	code, out, errOut := runWaste(t, now, "--session", "s1", "--transcripts", root, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var rep waste.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Scope.Calls != 5 || rep.Scope.Runs != 2 || len(rep.Kinds) != len(waste.Kinds) {
		t.Fatalf("scope = %+v, kinds = %d", rep.Scope, len(rep.Kinds))
	}
	got := map[string]int{}
	for i, f := range rep.Findings {
		got[f.Kind]++
		if f.USD <= 0 || f.Units <= 0 {
			t.Errorf("finding %d (%s) has no cost: %+v", i, f.Kind, f)
		}
		if i > 0 && f.USD > rep.Findings[i-1].USD {
			t.Errorf("finding %d is not ranked by cost", i)
		}
	}
	want := map[string]int{waste.CacheMiss: 1, waste.MainOver: 1, waste.SmallRead: 1, waste.BigResult: 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("findings by kind = %v, want %v", got, want)
	}
	var share float64
	for _, k := range rep.Kinds {
		if k.Count != got[k.Kind] {
			t.Errorf("summary %s count = %d, want %d", k.Kind, k.Count, got[k.Kind])
		}
		share += k.Share
	}
	if share <= 0 || share >= 1 {
		t.Errorf("summed share = %v", share)
	}

	// The scope's spend is the total doctor --attribution --cost prints for
	// the same transcripts, from internal/edge/cost.
	var dry bytes.Buffer
	if err := costDry(root, "s1", &dry); err != nil {
		t.Fatalf("costDry: %v\n%s", err, dry.String())
	}
	m := regexp.MustCompile(`(?m)^\s*total\s.*\s(\d+\.\d\d)\s*$`).FindStringSubmatch(dry.String())
	if m == nil {
		t.Fatalf("no total line in:\n%s", dry.String())
	}
	total, _ := strconv.ParseFloat(m[1], 64)
	if total == 0 || math.Abs(rep.Scope.USD-total) > 0.005 {
		t.Fatalf("spend = %.4f, doctor --cost total = %.2f", rep.Scope.USD, total)
	}
}

func TestWasteItemAndText(t *testing.T) {
	t.Setenv("ULTRON_HOME", t.TempDir()) // no token: no brain
	root, now := wasteFixture(t)
	code, out, _ := runWaste(t, now, "--item", "DEMO-1", "--transcripts", root, "--top", "2")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"scope item=DEMO-1 sessions=1 runs=1 calls=3 ", "orchestrator sessions=1 calls=2 ", "FALLBACK", "cache_miss", "p3 demo-app: big_result results hold ", "findings 2 of 3,"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "xxxx") || strings.Contains(out, "handback") {
		t.Errorf("output carries transcript text:\n%s", out)
	}
	code, out, _ = runWaste(t, now, "--since", "5m", "--transcripts", root)
	if code != 0 || !strings.Contains(out, "scope since=5m0s sessions=1 runs=1 calls=2 ") {
		t.Fatalf("since: exit %d\n%s", code, out)
	}
}

// --item takes the item's runs from the brain, whatever the transcripts say,
// and says so.
func TestWasteItemFromTheBrain(t *testing.T) {
	root, now := wasteFixture(t)
	tok := filepath.Join(t.TempDir(), "read")
	if err := os.WriteFile(tok, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var query, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Path + "?" + r.URL.RawQuery
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	args := []string{"--item", "DEMO-7", "--transcripts", root, "--brain", srv.URL, "--token-file", tok}
	body = `[{"id":"a1","session_id":"s1","kind":"subagent","item":"DEMO-7"},{"id":"gone","session_id":"s9","kind":"subagent","item":"DEMO-7"},
		{"id":"s1","session_id":"s1","kind":"main","item":"DEMO-70"}]`
	code, out, errOut := runWaste(t, now, args...)
	if code != 0 || errOut != "" || query != "/v1/runs?limit=200&q=DEMO-7" {
		t.Fatalf("exit %d, stderr %q, asked %s", code, errOut, query)
	}
	for _, want := range []string{"scope item=DEMO-7 sessions=1 runs=1 calls=3 tokens=96609 ", "orchestrator sessions=1 calls=2 ", "runs: the brain's, 1 with no transcript here"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// No run in the brain: the transcripts name none for DEMO-7 either.
	body = `[]`
	if code, out, errOut := runWaste(t, now, args...); code != 2 || out != "" || !strings.Contains(errOut, "not the brain: it has no run of this item") {
		t.Errorf("no run: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestWasteBadInput(t *testing.T) {
	t.Setenv("ULTRON_HOME", t.TempDir())
	root, now := wasteFixture(t)
	for _, args := range [][]string{
		{},
		{"--session", "s1", "--item", "DEMO-1"},
		{"--session", "nope"},
		{"--session", "../s1"},
		{"--item", "DEMO-9"},
		{"--since", "soon"},
		{"--since", "-1h"},
		{"--session", "s1", "--top", "-1"},
		{"--session", "s1", "extra"},
		{"--nope"},
	} {
		code, out, errOut := runWaste(t, now, append(args, "--transcripts", root)...)
		if code != 2 || out != "" || errOut == "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 2 with a message", args, code, out, errOut)
		}
	}
	// A transcripts root that is not there is bad input under every scope.
	missing := filepath.Join(t.TempDir(), "none")
	for _, scope := range []string{"--since=7d", "--session=s1", "--item=DEMO-1"} {
		code, out, errOut := runWaste(t, now, scope, "--transcripts", missing)
		if code != 2 || out != "" || errOut == "" {
			t.Errorf("%s with a missing root: exit %d, stdout %q, stderr %q; want exit 2", scope, code, out, errOut)
		}
	}
}
