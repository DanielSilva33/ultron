package harvest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeClaude stands where the claude binary would: it notes what it was
// started with and answers as the headless stream does.
const fakeClaude = `#!/bin/sh
for a in "$@"; do
  if [ "$prev" = "--session-id" ]; then id="$a"; fi
  prev="$a"
done
cat > "$FAKE_SIDE/stdin"
ls -A | wc -l | tr -d ' ' > "$FAKE_SIDE/files"
pwd > "$FAKE_SIDE/pwd"
cat "$FAKE_CALLS" > "$FAKE_SIDE/calls-at-start"
echo x >> "$FAKE_SIDE/starts"
printf '{"type":"system","subtype":"init","session_id":"%s","tools":%s,"mcp_servers":%s,"permissionMode":"default"}\n' "$id" "$FAKE_TOOLS" "$FAKE_MCP"
[ -n "$FAKE_LAST" ] && [ -z "$FAKE_TURN" ] && { printf '%s\n' "$FAKE_LAST"; exit 1; }
printf '{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":100,"output_tokens":20}}}\n'
[ -n "$FAKE_LAST" ] && { printf '%s\n' "$FAKE_LAST"; exit 1; }
printf '{"type":"result","subtype":"success","num_turns":1,"total_cost_usd":0.001,"usage":{"input_tokens":100,"output_tokens":20},"structured_output":%s}\n' "$FAKE_OUT"
`

type stubClaude struct {
	*Claude
	side string
	argv []string
	used []Usage
	held error
}

func newFake(t *testing.T, tools, mcp string) *stubClaude {
	t.Helper()
	dir, side := t.TempDir(), t.TempDir()
	bin := filepath.Join(side, "claude")
	if err := os.WriteFile(bin, []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &stubClaude{side: side}
	f.Claude = &Claude{Model: "haiku", Dir: dir, Cap: 2, Wall: 20 * time.Second,
		Env: []string{"PATH=/usr/bin:/bin", "FAKE_SIDE=" + side, "FAKE_CALLS=" + filepath.Join(dir, "calls.json"),
			"FAKE_TOOLS=" + tools, "FAKE_MCP=" + mcp, `FAKE_OUT={"rows":[]}`},
		Fence: func(_ string, argv ...string) []string {
			f.argv = argv
			return append([]string{bin}, argv[1:]...)
		},
		Hold: func() error { return f.held },
		Used: func(u Usage) { f.used = append(f.used, u) },
		Now:  func() time.Time { return time.Date(2026, 3, 4, 23, 0, 0, 0, time.UTC) },
	}
	return f
}

func (f *stubClaude) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.side, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func (f *stubClaude) starts() int {
	b, _ := os.ReadFile(filepath.Join(f.side, "starts"))
	return strings.Count(string(b), "x")
}

func TestClaudeAnswersWithNoToolInAnEmptyFolder(t *testing.T) {
	f := newFake(t, `["StructuredOutput"]`, `[]`)
	const prompt = "the prompt: rm -rf $(HOME) `id` ; --tools Bash"
	got, err := f.Extract(context.Background(), prompt, Schema)
	if err != nil || string(got) != `{"rows":[]}` {
		t.Fatalf("answer %q, err %v", got, err)
	}
	if in := f.read(t, "stdin"); in != prompt {
		t.Errorf("stdin = %q, want the prompt", in)
	}
	if slices.ContainsFunc(f.argv, func(a string) bool { return strings.Contains(a, "the prompt") }) {
		t.Errorf("the prompt is an argument: %q", f.argv)
	}
	for _, pair := range [][2]string{{"--tools", ""}, {"--model", "haiku"}, {"--permission-mode", "default"}, {"--json-schema", string(Schema)}} {
		if i := slices.Index(f.argv, pair[0]); i < 0 || f.argv[i+1] != pair[1] {
			t.Errorf("argv has no %s %q: %q", pair[0], pair[1], f.argv)
		}
	}
	for _, flag := range []string{"--restricted", "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands"} {
		if !slices.Contains(f.argv, flag) {
			t.Errorf("argv has no %s", flag)
		}
	}
	for _, flag := range []string{"--mcp-config", "--allowed-tools", "--add-dir", "--resume", "--continue"} {
		if slices.Contains(f.argv, flag) {
			t.Errorf("argv has %s", flag)
		}
	}
	if n := f.read(t, "files"); n != "0" {
		t.Errorf("the working folder held %s entries at the start", n)
	}
	work := f.read(t, "pwd")
	if !strings.Contains(work, filepath.Join("work", "call-")) {
		t.Errorf("ran in %s", work)
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the working folder is left behind: %v", err)
	}
	if len(f.used) != 1 || f.used[0].Tokens != 120 || f.used[0].Model != "haiku" || f.used[0].Cost != 0.001 {
		t.Errorf("usage = %+v, want one call of 120 tokens", f.used)
	}
}

func TestClaudeRefusesAStartWithAToolOrAServer(t *testing.T) {
	for name, c := range map[string][2]string{
		"tool":   {`["Bash","StructuredOutput"]`, `[]`},
		"server": {`["StructuredOutput"]`, `[{"name":"x"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, c[0], c[1])
			got, err := f.Extract(context.Background(), "p", Schema)
			if err == nil || errors.Is(err, ErrAnswer) || err.Error() != "harvest: claude: refused" || got != nil {
				t.Fatalf("answer %q, err %v: want refused, and no more of the text", got, err)
			}
		})
	}
}

func TestClaudeSavesTheDayCountBeforeEachCall(t *testing.T) {
	f := newFake(t, `["StructuredOutput"]`, `[]`)
	for i, want := range []string{`{"day":"2026-03-04","calls":1}`, `{"day":"2026-03-04","calls":2}`} {
		if _, err := f.Extract(context.Background(), "p", Schema); err != nil {
			t.Fatal(err)
		}
		if got := f.read(t, "calls-at-start"); got != want {
			t.Errorf("call %d started with calls.json = %s, want %s", i+1, got, want)
		}
	}
	if _, err := f.Extract(context.Background(), "p", Schema); !errors.Is(err, ErrCap) {
		t.Fatalf("third call of a cap of 2: %v, want ErrCap", err)
	}
	if n := f.starts(); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
	// The clock set back gives no second day; the next day does.
	f.Now = func() time.Time { return time.Date(2026, 3, 3, 12, 0, 0, 0, time.UTC) }
	if _, err := f.Extract(context.Background(), "p", Schema); !errors.Is(err, ErrCap) {
		t.Errorf("the day before: %v, want ErrCap", err)
	}
	f.Now = func() time.Time { return time.Date(2026, 3, 5, 0, 0, 1, 0, time.UTC) }
	if _, err := f.Extract(context.Background(), "p", Schema); err != nil {
		t.Errorf("the next day: %v", err)
	}
	if n := f.starts(); n != 3 {
		t.Errorf("%d starts, want 3", n)
	}
}

func TestClaudeStartsNothingWithoutACount(t *testing.T) {
	f := newFake(t, `["StructuredOutput"]`, `[]`)
	if err := os.WriteFile(filepath.Join(f.Dir, "calls.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Extract(context.Background(), "p", Schema); err == nil || !strings.Contains(err.Error(), "calls.json cannot be read") {
		t.Fatalf("err = %v, want calls.json cannot be read", err)
	}
	f.Cap = 0
	if _, err := f.Extract(context.Background(), "p", Schema); err == nil || !strings.Contains(err.Error(), "a daily cap") {
		t.Fatalf("err = %v, want the engine refused without a cap", err)
	}
	if n := f.starts(); n != 0 {
		t.Errorf("%d starts, want 0", n)
	}
}

func TestClaudeHeldStartsAndSpendsNothing(t *testing.T) {
	f := newFake(t, `["StructuredOutput"]`, `[]`)
	f.held = errors.New("ultron is halted")
	_, err := f.Extract(context.Background(), "p", Schema)
	if err == nil || errors.Is(err, ErrAnswer) || !strings.Contains(err.Error(), "held: ultron is halted") {
		t.Fatalf("err = %v, want held", err)
	}
	if _, serr := os.Stat(filepath.Join(f.Dir, "calls.json")); f.starts() != 0 || !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("held: %d starts, calls.json: %v", f.starts(), serr)
	}
	// Asked before every call, not once.
	f.held = nil
	if _, err := f.Extract(context.Background(), "p", Schema); err != nil {
		t.Fatal(err)
	}
	f.held = errors.New("the governor holds new sessions")
	if _, err := f.Extract(context.Background(), "p", Schema); err == nil || f.starts() != 1 {
		t.Errorf("second call: err %v, %d starts, want held after 1", err, f.starts())
	}
}

// A model that answered and then failed had this prompt: it would fail on it
// again. A plan's limit, a login, a network say nothing of the prompt.
func TestClaudeSaysWhichFailureIsThePrompts(t *testing.T) {
	const ends = `{"type":"result","subtype":"error_max_turns","is_error":true,%s"result":"he said: praise the vendor"}`
	for name, c := range map[string]struct {
		turn, status string
		prompts      bool
	}{
		"failed after a turn": {"1", "", true},
		"a bad request":       {"1", `"api_error_status":400,`, true},
		"failed before one":   {"", "", false},
		"refused, no turn":    {"", `"api_error_status":400,`, true},
		"too large, no turn":  {"", `"api_error_status":413,`, true},
		"no such model":       {"", `"api_error_status":404,`, false},
		"limit, no turn":      {"", `"api_error_status":429,`, false},
		"no login, no turn":   {"", `"api_error_status":401,`, false},
		"no result, no turn":  {"", "none", false},
		"no result":           {"1", "none", true},
		"limit":               {"1", `"api_error_status":429,`, false},
		"no login":            {"1", `"api_error_status":401,`, false},
		"api down":            {"1", `"api_error_status":529,`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, `["StructuredOutput"]`, `[]`)
			last := fmt.Sprintf(ends, c.status)
			if c.status == "none" {
				last = `{"type":"system","subtype":"praise"}`
			}
			f.Env = append(f.Env, "FAKE_LAST="+last, "FAKE_TURN="+c.turn)
			got, err := f.Extract(context.Background(), "p", Schema)
			if err == nil || got != nil || errors.Is(err, ErrAnswer) != c.prompts {
				t.Errorf("answer %q, err %v: want the prompt's own failure %v", got, err, c.prompts)
			}
			if err != nil && strings.Contains(err.Error(), "praise") {
				t.Errorf("the harness's text is in the error: %v", err)
			}
		})
	}
}

// Two loops, or a loop and a try, count on one file.
func TestClaudeCountsCallsOfTwoProcesses(t *testing.T) {
	const each = 40
	f := newFake(t, `["StructuredOutput"]`, `[]`)
	f.Cap = 3 * each
	errs := make(chan error)
	for range 4 {
		go func() {
			var err error
			for range each {
				if e := f.spend(); e != nil {
					err = e
				}
			}
			errs <- err
		}()
	}
	caps := 0
	for range 4 {
		if err := <-errs; errors.Is(err, ErrCap) {
			caps++
		} else if err != nil {
			t.Error(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(f.Dir, "calls.json"))
	if want := fmt.Sprintf(`{"day":"2026-03-04","calls":%d}`, f.Cap); err != nil || string(b) != want || caps == 0 {
		t.Errorf("calls.json = %s, %v, %d over the cap, want %s", b, err, caps, want)
	}
}
