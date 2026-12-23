package waste

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/cost"
)

const (
	opus    = "claude-opus-5-5"
	project = "demo-app"
	wt      = "/Users/alice/demo-app"
)

// fx writes synthetic transcripts under a temp root. One clock runs across
// every file, 10s per call, so a main thread and its agents interleave.
type fx struct {
	t    *testing.T
	root string
	now  time.Time
	n    int
}

func newFx(t *testing.T) *fx {
	return &fx{t: t, root: t.TempDir(), now: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)}
}

type tr struct {
	f       *fx
	path    string
	noSplit bool // log usage without the cache_creation TTL split
}

func (f *fx) file(session, agent string) *tr {
	p := filepath.Join(f.root, project, session+".jsonl")
	if agent != "" {
		p = filepath.Join(f.root, project, session, "subagents", "agent-"+agent+".jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return &tr{f: f, path: p}
}

func (t *tr) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		t.f.t.Fatal(err)
	}
	fh, err := os.OpenFile(t.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.f.t.Fatal(err)
	}
	defer fh.Close()
	fh.Write(append(b, '\n'))
}

type use struct {
	name  string
	input map[string]any
	bytes int    // result size; -1 logs no result
	agent string // toolUseResult.agentId
}

func bash(cmd string, result int) use { return use{"Bash", map[string]any{"command": cmd}, result, ""} }
func read(path string, result int) use {
	return use{"Read", map[string]any{"file_path": path}, result, ""}
}
func readWin(path string, offset, limit, result int) use {
	return use{"Read", map[string]any{"file_path": path, "offset": offset, "limit": limit}, result, ""}
}
func edit() use { return use{"Edit", map[string]any{"file_path": wt + "/a.go"}, 10, ""} }

// call logs one API call (read, 5m write, 1h write tokens) with its tool
// calls, each block on its own line, then the results. It returns the id.
func (t *tr) call(readTok, w5m, w1h int64, uses ...use) string {
	f := t.f
	f.n++
	f.now = f.now.Add(10 * time.Second)
	id := fmt.Sprintf("msg_%03d", f.n)
	msg := func(content []any) map[string]any {
		usage := map[string]any{
			"input_tokens": 2, "output_tokens": 100, "cache_read_input_tokens": readTok, "cache_creation_input_tokens": w5m + w1h,
			"cache_creation": map[string]any{"ephemeral_5m_input_tokens": w5m, "ephemeral_1h_input_tokens": w1h}}
		if t.noSplit {
			delete(usage, "cache_creation")
		}
		return map[string]any{"type": "assistant", "timestamp": f.now.Format(time.RFC3339Nano), "sessionId": "s1", "cwd": wt,
			"message": map[string]any{"id": id, "model": opus, "content": content, "usage": usage}}
	}
	t.write(msg([]any{map[string]any{"type": "text", "text": "ok"}}))
	for i, u := range uses {
		tid := fmt.Sprintf("toolu_%03d_%d", f.n, i)
		t.write(msg([]any{map[string]any{"type": "tool_use", "id": tid, "name": u.name, "input": u.input}}))
		if u.bytes < 0 {
			continue
		}
		res := map[string]any{"type": "user", "timestamp": f.now.Format(time.RFC3339Nano), "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": tid, "content": strings.Repeat("x", u.bytes)}}}}
		if u.agent != "" {
			res["toolUseResult"] = map[string]any{"agentId": u.agent, "status": "async_launched"}
		}
		t.write(res)
	}
	return id
}

func (f *fx) detect() *Report {
	f.t.Helper()
	s, err := Session(f.root, "s1")
	if err != nil {
		f.t.Fatal(err)
	}
	return Detect(s)
}

func of(rep *Report, kind string) []Finding {
	var out []Finding
	for _, f := range rep.Findings {
		if f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

func one(t *testing.T, rep *Report, kind string) Finding {
	t.Helper()
	fs := of(rep, kind)
	if len(fs) != 1 {
		t.Fatalf("%s: %d findings, want 1: %+v", kind, len(fs), fs)
	}
	return fs[0]
}

func none(t *testing.T, rep *Report, kind string) {
	t.Helper()
	if fs := of(rep, kind); len(fs) != 0 {
		t.Fatalf("%s: want none, got %+v", kind, fs)
	}
}

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %.9f, want %.9f", name, got, want)
	}
}

func price(t *testing.T) cost.Price {
	p, ok := cost.PriceOf(opus, false)
	if !ok {
		t.Fatal("no price for the fixture model")
	}
	return p
}

func TestCacheMiss(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(0, 50_000, 0)
	f.now = f.now.Add(6 * time.Minute)
	a.call(0, 51_000, 0)
	got := one(t, f.detect(), CacheMiss)
	p := price(t)
	near(t, "usd", got.USD, 50_002*(p.W5m-p.Hit)/1e6)
	near(t, "units", got.Units, p.Units(got.USD))
	if got.Turn != 2 || got.Run != "a1" || got.Evidence["cause"] != "idle" || got.Evidence["rewritten"] != int64(50_002) {
		t.Fatalf("finding = %+v", got)
	}

	// A hit, then a compaction: the context shrinks, so the small write is
	// not a rewrite of the prefix.
	f = newFx(t)
	a = f.file("s1", "a1")
	a.call(0, 50_000, 0)
	a.call(50_000, 1_000, 0)
	a.call(2_000, 8_000, 0)
	none(t, f.detect(), CacheMiss)
}

func TestMainOver(t *testing.T) {
	f := newFx(t)
	m := f.file("s1", "")
	m.call(100_000, 0, 1_000)
	m.call(129_000, 0, 1_000)
	f.file("s1", "a1").call(129_000, 1_000, 0) // an agent has its own budget
	rep := f.detect()
	got := one(t, rep, MainOver)
	p := price(t)
	in := (2*p.In + 129_000*p.Hit + 1_000*p.W1h) / 1e6
	near(t, "usd", got.USD, in*float64(130_002-MainCtx)/130_002)
	if got.Turn != 2 || got.Run != "main" || got.Evidence["calls_over"] != 1 || got.Evidence["peak"] != int64(130_002) {
		t.Fatalf("finding = %+v", got)
	}
	none(t, rep, RunOver)

	f = newFx(t)
	f.file("s1", "").call(MainCtx-2, 0, 0) // exactly at the limit
	none(t, f.detect(), MainOver)
}

func TestRunOver(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(159_000, 1_000, 0)
	rep := f.detect()
	got := one(t, rep, RunOver)
	p := price(t)
	near(t, "usd", got.USD, (2*p.In+159_000*p.Hit+1_000*p.W5m)/1e6*float64(160_002-RunCtx)/160_002)
	none(t, rep, MainOver)

	f = newFx(t)
	f.file("s1", "a1").call(RunCtx-2, 0, 0)
	none(t, f.detect(), RunOver)
}

func TestSmallRead(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(40_000, 100, 0, read(wt+"/a.go", 500))
	a.call(40_100, 100, 0)
	got := one(t, f.detect(), SmallRead)
	p := price(t)
	near(t, "usd", got.USD, (2*p.In+40_000*p.Hit)/1e6)
	if got.Turn != 1 || got.Evidence["path"] != wt+"/a.go" || got.Evidence["result_bytes"] != int64(500) {
		t.Fatalf("finding = %+v", got)
	}

	f = newFx(t)
	a = f.file("s1", "a1")
	a.call(40_000, 100, 0, read(wt+"/a.go", SmallBytes))                 // not small
	a.call(40_000, 100, 0, read(wt+"/a.go", 500), read(wt+"/b.go", 500)) // batched
	a.call(40_000, 100, 0, edit())                                       // not a read
	a.call(40_000, 100, 0, bash("go build ./...", 500))                  // not read-only
	a.call(40_000, 100, 0, read(wt+"/c.go", 500))                        // the last turn: nothing follows
	none(t, f.detect(), SmallRead)
}

func TestRepeatRead(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	for range 3 {
		a.call(40_000, 100, 0, read(wt+"/a.go", 4_000))
	}
	a.call(40_000, 100, 0, bash("cd "+wt+" && sed -n 1,5p b.go", 1_000))
	a.call(40_000, 100, 0, bash("cd "+wt+" && sed -n 5,9p b.go | head -3", 1_000))
	a.call(40_000, 100, 0, bash("cat "+wt+"/b.go", 1_000))
	a.call(40_000, 100, 0)
	fs := of(f.detect(), RepeatRead)
	if len(fs) != 2 {
		t.Fatalf("findings = %+v", fs)
	}
	got := fs[0]
	p := price(t)
	// The second read is carried by calls 3..7 (written once, read 4 times), the third by 4..7.
	near(t, "usd", got.USD, p.Carried(4_000*readTPB, false, 4)+p.Carried(4_000*readTPB, false, 3))
	if got.Turn != 3 || got.Evidence["path"] != wt+"/a.go" || got.Evidence["reads"] != 3 || got.Evidence["identical"] != 2 {
		t.Fatalf("finding = %+v", got)
	}
	if fs[1].Evidence["path"] != wt+"/b.go" || fs[1].Evidence["identical"] != 0 {
		t.Fatalf("bash finding = %+v", fs[1])
	}

	f = newFx(t)
	a = f.file("s1", "a1")
	a.call(40_000, 100, 0, read(wt+"/a.go", 4_000))
	a.call(40_000, 100, 0, read(wt+"/a.go", 4_000))
	a.call(40_000, 100, 0, read(wt+"/b.go", 4_000))
	none(t, f.detect(), RepeatRead)
}

// Paging through a file is not a repeat: only reads of lines already read are.
func TestRepeatReadWindows(t *testing.T) {
	run := func(uses ...use) *Report {
		f := newFx(t)
		a := f.file("s1", "a1")
		for _, u := range uses {
			a.call(40_000, 100, 0, u)
		}
		a.call(40_000, 100, 0)
		return f.detect()
	}
	sed := func(from, to int) use {
		return bash(fmt.Sprintf("cd %s && sed -n %d,%dp a.go", wt, from, to), 4_000)
	}
	none(t, run(readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 201, 200, 4_000), readWin(wt+"/a.go", 401, 200, 4_000)), RepeatRead)
	none(t, run(sed(1, 200), sed(201, 400), sed(401, 600)), RepeatRead)
	none(t, run(readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 201, 200, 4_000)), RepeatRead)

	for name, uses := range map[string][]use{
		"identical Read": {readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 1, 200, 4_000)},
		"overlap Read":   {readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 100, 200, 4_000), readWin(wt+"/a.go", 150, 200, 4_000)},
		"overlap sed":    {sed(1, 200), sed(100, 300), sed(150, 350)},
		"nested sed":     {sed(1, 200), sed(1, 100), sed(50, 60)},
	} {
		got := one(t, run(uses...), RepeatRead)
		if got.Turn != 3 || got.Evidence["overlapping"] != 2 {
			t.Errorf("%s: finding = %+v", name, got)
		}
	}
	// Priced: the two repeating reads, whole, not the first one.
	got := one(t, run(readWin(wt+"/a.go", 1, 200, 4_000), readWin(wt+"/a.go", 100, 200, 4_000), readWin(wt+"/a.go", 150, 200, 4_000)), RepeatRead)
	p := price(t)
	near(t, "usd", got.USD, p.Carried(4_000*readTPB, false, 1)+p.Carried(4_000*readTPB, false, 0))
}

func TestBashInput(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	cmd := "python3 - <<'EOF'\n" + strings.Repeat("#", BashBytes) + "\nEOF"
	a.call(40_000, 100, 0, bash(cmd, 10))
	a.call(40_000, 100, 0)
	a.call(40_000, 100, 0)
	got := one(t, f.detect(), BashInput)
	p := price(t)
	n := float64(len(cmd)) * asstTPB
	near(t, "usd", got.USD, n*p.Out/1e6+p.Carried(n, false, 1))
	if got.Evidence["head"] != "python3" || got.Evidence["bytes"] != len(cmd) {
		t.Fatalf("finding = %+v", got)
	}
	for k, v := range got.Evidence {
		if s, ok := v.(string); ok && strings.Contains(s, "###") {
			t.Fatalf("evidence %s carries the command text", k)
		}
	}

	f = newFx(t)
	a = f.file("s1", "a1")
	a.call(40_000, 100, 0, bash(strings.Repeat("a", BashBytes), 10))
	a.call(40_000, 100, 0)
	none(t, f.detect(), BashInput)
}

func TestBigResult(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(40_000, 100, 0, bash("go test ./...", ResultBytes+1))
	a.call(40_000, 100, 0)
	a.call(40_000, 100, 0)
	rep := f.detect()
	got := one(t, rep, BigResult)
	p := price(t)
	n := float64(ResultBytes+1) * outTPB
	near(t, "usd", got.USD, p.Carried(n, false, 1))
	// Two later calls hold the result; the three calls sum 3 x 40,102 of context.
	if len(rep.P3) != 1 || rep.P3[0].Project != project || !rep.P3[0].Over {
		t.Fatalf("p3 = %+v", rep.P3)
	}
	near(t, "p3 share", rep.P3[0].Share, 2*n/(3*40_102))

	f = newFx(t)
	a = f.file("s1", "a1")
	a.call(40_000, 100, 0, bash("go test ./...", ResultBytes))          // at the limit
	a.call(40_000, 100, 0, read(wt+"/a.go", 20_000))                    // a reader
	a.call(40_000, 100, 0, bash("cat "+wt+"/a.go | head -400", 20_000)) // a file print
	a.call(40_000, 100, 0, bash("cd "+wt+" && sed -n 1,400p a.go; git status", 20_000))
	a.call(40_000, 100, 0)
	rep = f.detect()
	none(t, rep, BigResult)
	if rep.P3[0].Share != 0 || rep.P3[0].Over {
		t.Fatalf("p3 = %+v", rep.P3)
	}
}

func TestGateLoop(t *testing.T) {
	gate := func(tail string) use { return bash("cd "+wt+" && go test ./... -race 2>&1 | "+tail, 1_000) }
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(40_000, 100, 0, gate("tail -5"))
	a.call(40_000, 100, 0, edit())
	a.call(40_000, 100, 0, bash("ultron mark 'go test red | next: fix' && cd "+wt+" && go test ./... -race > /tmp/x.log 2>&1", 1_000))
	a.call(40_000, 100, 0, bash("sed -i '' s/a/b/ a.go", 0))
	a.call(41_000, 100, 0, gate("grep FAIL"))
	a.call(40_000, 100, 0)
	a.call(40_000, 100, 0)
	got := one(t, f.detect(), GateLoop)
	p := price(t)
	near(t, "usd", got.USD, (2*p.In+41_000*p.Hit)/1e6+p.Carried(1_000*outTPB, false, 1))
	if got.Turn != 5 || got.Evidence["runs"] != 3 || got.Evidence["edit_gaps"] != 2 || got.Evidence["head"] != "go test" {
		t.Fatalf("finding = %+v", got)
	}

	f = newFx(t)
	a = f.file("s1", "a1")
	for range 3 { // re-runs with no edit between: a flaky gate, not a fix loop
		a.call(40_000, 100, 0, gate("tail -5"))
	}
	a.call(40_000, 100, 0, edit())
	a.call(40_000, 100, 0, gate("tail -5"))
	a.call(40_000, 100, 0, bash("cd "+wt+" && go test ./internal/x -run TestA", 1_000)) // another gate
	a.call(40_000, 100, 0)
	none(t, f.detect(), GateLoop)
}

func TestResumedAgent(t *testing.T) {
	build := func(agentCtx int64) *Report {
		f := newFx(t)
		m, a := f.file("s1", ""), f.file("s1", "a1")
		m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Ada - dev - opus | DEMO-1"}, 20, "a1"})
		a.call(20_000, 1_000, 0)
		a.call(agentCtx-2, 0, 0)
		f.now = f.now.Add(10 * time.Minute)
		m.call(50_000, 0, 100, use{"SendMessage", map[string]any{"to": "a1", "message": "fix"}, 20, ""})
		m.call(50_000, 0, 100, use{"SendMessage", map[string]any{"to": "a1", "message": "and"}, 20, ""})
		a.call(20_000, agentCtx-20_000, 0)
		a.call(agentCtx, 100, 0)
		return f.detect()
	}
	got := one(t, build(110_000), ResumedAgent)
	p := price(t)
	near(t, "usd", got.USD, (2*p.In+20_000*p.Hit+90_000*p.W5m)/1e6)
	if got.Run != "a1" || got.Turn != 3 || got.Evidence["ctx_before"] != int64(110_000) || got.Evidence["cold"] != true {
		t.Fatalf("finding = %+v", got)
	}
	none(t, build(ResumeCtx), ResumedAgent)

	// A message to an agent still running (its last call ran a tool) wakes
	// nothing: the next prompt is paid anyway.
	for tools, want := range map[bool]int{true: 0, false: 1} {
		f := newFx(t)
		m, a := f.file("s1", ""), f.file("s1", "a1")
		m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Ada - dev - opus | DEMO-1"}, 20, "a1"})
		a.call(20_000, 1_000, 0)
		if tools {
			a.call(109_998, 0, 0, bash("go test ./...", 100))
		} else {
			a.call(109_998, 0, 0)
		}
		f.now = f.now.Add(10 * time.Minute)
		m.call(50_000, 0, 100, use{"SendMessage", map[string]any{"to": "a1", "message": "fix"}, 20, ""})
		a.call(20_000, 90_000, 0)
		if n := len(of(f.detect(), ResumedAgent)); n != want {
			t.Errorf("running=%v: %d findings, want %d", tools, n, want)
		}
	}
}

// A write the transcript gave no TTL for has no price, as in doctor --cost.
func TestUnsplitWriteUnpriced(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.noSplit = true
	a.call(0, 50_000, 0)
	f.now = f.now.Add(6 * time.Minute)
	a.call(0, 51_000, 0)
	got := one(t, f.detect(), CacheMiss)
	if !got.Unpriced || got.USD != 0 {
		t.Fatalf("cache_miss = %+v, want unpriced at $0", got)
	}

	f = newFx(t)
	m, a := f.file("s1", ""), f.file("s1", "a1")
	m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Ada - dev - opus | DEMO-1"}, 20, "a1"})
	a.noSplit = true
	a.call(20_000, 1_000, 0)
	a.call(109_998, 0, 0)
	f.now = f.now.Add(10 * time.Minute)
	m.call(50_000, 0, 100, use{"SendMessage", map[string]any{"to": "a1", "message": "fix"}, 20, ""})
	a.call(20_000, 90_000, 0)
	got = one(t, f.detect(), ResumedAgent)
	p := price(t)
	near(t, "usd", got.USD, (2*p.In+20_000*p.Hit)/1e6)
	if !got.Unpriced {
		t.Fatalf("resumed_agent = %+v, want unpriced", got)
	}
}

// A line over the cap is skipped, never held: its usage is not counted.
func TestReaderSkipsOversizeLine(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(10_000, 100, 0)
	big := map[string]any{"type": "assistant", "timestamp": f.now.Format(time.RFC3339Nano), "sessionId": "s1",
		"message": map[string]any{"id": "msg_big", "model": opus, "usage": map[string]any{"input_tokens": 2, "output_tokens": 1},
			"content": []any{map[string]any{"type": "text", "text": strings.Repeat("x", edge.MaxTranscriptLine)}}}}
	a.write(big)
	a.call(10_000, 100, 0)
	run, err := NewReader().Read(a.path)
	if err != nil || len(run.Calls) != 2 {
		t.Fatalf("calls = %d, err = %v, want the 2 normal calls", len(run.Calls), err)
	}
}

// A message's block lines count once, and a resumed session's copy of a
// message stays with the transcript that logged it first.
func TestReaderDedup(t *testing.T) {
	f := newFx(t)
	m := f.file("s1", "")
	m.call(10_000, 0, 500, bash("ls", 10), bash("pwd", 10))
	src, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file("s1", "a1").path, src, 0o644); err != nil {
		t.Fatal(err)
	}
	rep := f.detect()
	p := price(t)
	if rep.Scope.Calls != 1 || rep.Scope.Runs != 2 {
		t.Fatalf("scope = %+v", rep.Scope)
	}
	near(t, "spend", rep.Scope.USD, (2*p.In+10_000*p.Hit+500*p.W1h+100*p.Out)/1e6)
	s, _ := Session(f.root, "s1")
	if n := len(s.Runs[0].Calls[0].Tools); n != 2 {
		t.Fatalf("tools = %d, want 2", n)
	}
}

func TestItemScope(t *testing.T) {
	for desc, want := range map[string]string{
		"Ada - dev - opus | DEMO-1": "DEMO-1", "Ada - dev - opus | DEMO-1 fix r1": "DEMO-1",
		"Ada | dev | DEMO-2": "DEMO-2", "explore the repo": "", "a | ": "", "a | b/c": "",
		"Ada - dev - opus | explore the repo": "", "Ada - dev - opus | demo-1": "", "Ada - dev - opus | ULT-UI-K1 r2": "ULT-UI-K1",
	} {
		if got := ItemOf(desc); got != want {
			t.Errorf("ItemOf(%q) = %q, want %q", desc, got, want)
		}
	}
	f := newFx(t)
	m := f.file("s1", "")
	m.call(50_000, 0, 100)
	m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Ada - dev - opus | DEMO-1"}, 20, "a1"})
	m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Bob - dev - opus | DEMO-10"}, 20, "a2"})
	m.call(50_000, 0, 100, use{"SendMessage", map[string]any{"to": "a1"}, 20, ""})
	f.file("s1", "a1").call(20_000, 1_000, 0)
	f.file("s1", "a2").call(20_000, 1_000, 0)
	s, err := Item(f.root, "DEMO-1")
	if err != nil {
		t.Fatal(err)
	}
	var in []string
	for _, r := range s.Runs {
		for i, c := range r.Calls {
			if !c.Skip {
				in = append(in, fmt.Sprintf("%s:%d", r.Label(), i+1))
			}
		}
	}
	if want := []string{"main:2", "main:4", "a1:1"}; !slices.Equal(in, want) {
		t.Fatalf("in scope = %v, want %v", in, want)
	}
	if rep := Detect(s); rep.Scope.Calls != 1 || rep.Scope.Runs != 1 || rep.Scope.Orchestrator == nil || rep.Scope.Orchestrator.Calls != 4 {
		t.Fatalf("scope = %+v", rep.Scope)
	}
	for _, bad := range []string{"NOPE-1", "../x", "a b", ""} {
		if _, err := Item(f.root, bad); !errors.Is(err, ErrInput) {
			t.Errorf("Item(%q) = %v, want ErrInput", bad, err)
		}
		if _, err := Session(f.root, bad); !errors.Is(err, ErrInput) {
			t.Errorf("Session(%q) = %v, want ErrInput", bad, err)
		}
	}
}

// The brain's list decides: an agent whose call names no item is in, one
// whose call names it is not, and a main thread of the item is its own run.
func TestItemRuns(t *testing.T) {
	f := newFx(t)
	m := f.file("s1", "")
	m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "explore"}, 20, "a1"})
	m.call(50_000, 0, 100, use{"Agent", map[string]any{"description": "Bob - dev - opus | DEMO-1"}, 20, "a2"})
	f.file("s1", "a1").call(20_000, 1_000, 0)
	f.file("s1", "a2").call(20_000, 1_000, 0)
	f.file("s2", "").call(10_000, 0, 100)
	refs := []RunRef{{"s1", "a1"}, {"s2", ""}, {"s3", "a9"}}
	s, err := ItemRuns(f.root, "DEMO-1", refs)
	if err != nil {
		t.Fatal(err)
	}
	var in []string
	for _, r := range s.Runs {
		in = append(in, fmt.Sprintf("%s/%s/%v", r.Session, r.Label(), r.Orchestrator))
	}
	slices.Sort(in)
	if want := []string{"s1/a1/false", "s1/main/true", "s2/main/false"}; !slices.Equal(in, want) || s.Missing != 1 {
		t.Errorf("runs %v, missing %d; want %v and 1", in, s.Missing, want)
	}
	if rep := Detect(s); rep.Scope.Runs != 2 || rep.Scope.Calls != 2 || rep.Scope.Orchestrator.Calls != 2 {
		t.Errorf("scope %+v", rep.Scope)
	}
	for _, bad := range [][]RunRef{{{"s3", "a9"}}, {{"../s1", ""}}} {
		if _, err := ItemRuns(f.root, "DEMO-1", bad); !errors.Is(err, ErrInput) {
			t.Errorf("%v: %v, want ErrInput", bad, err)
		}
	}
}

func TestSinceScope(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(20_000, 1_000, 0)
	f.now = f.now.Add(48 * time.Hour)
	a.call(21_000, 1_000, 0)
	f.file("s1", "").call(10_000, 0, 100)
	s, err := Since(f.root, 24*time.Hour, f.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep := Detect(s); rep.Scope.Calls != 2 || rep.Scope.Runs != 2 {
		t.Fatalf("scope = %+v", rep.Scope)
	}
	if c := s.run("s1", "a1").Calls; !c[0].Skip || c[1].Skip {
		t.Fatal("the call before the cut is in scope")
	}
	if _, err := Since(f.root, 0, f.now); !errors.Is(err, ErrInput) {
		t.Fatalf("Since(0) = %v", err)
	}
}

// What a result adds is carried only until the context is cut.
func TestCarriedStopsAtCompaction(t *testing.T) {
	f := newFx(t)
	a := f.file("s1", "a1")
	a.call(100_000, 100, 0, bash("go test ./...", 10_000))
	a.call(100_000, 100, 0)
	a.call(100_000, 100, 0)
	a.call(20_000, 100, 0) // compacted
	a.call(20_000, 100, 0)
	got := one(t, f.detect(), BigResult)
	near(t, "usd", got.USD, price(t).Carried(10_000*outTPB, false, 1))
}

func TestShell(t *testing.T) {
	for cmd, want := range map[string][3]bool{ // readOnly, prints a file, edits
		"cd /Users/alice/demo-app && sed -n 1,5p a.go": {true, true, false},
		"cat a.go 2>/dev/null | head -5; echo ---":     {true, true, false},
		"grep -rn foo . | head":                        {true, false, false},
		"git -C x status":                              {false, false, false},
		"git status --porcelain && git log -3":         {true, false, false},
		"sed -i '' s/a/b/ a.go":                        {false, false, true},
		"cat a.go > b.go":                              {false, false, true},
		"echo $(cat a.go)":                             {false, false, false},
		"find . -name '*.go' -delete":                  {false, false, false},
		"go test ./...":                                {false, false, false},
		"git checkout -- a.go":                         {false, false, true},
		"python3 fix.py":                               {false, false, true},
	} {
		if got := [3]bool{readOnly(cmd), len(readPaths(cmd)) > 0, edits(cmd)}; got != want {
			t.Errorf("%q: readOnly, prints a file, edits = %v, want %v", cmd, got, want)
		}
	}
	for cmd, want := range map[string]string{
		"cd /Users/alice/demo-app && sed -n 1,5p a.go internal/b.go": "/Users/alice/demo-app/a.go /Users/alice/demo-app/internal/b.go",
		"head -n 20 /Users/alice/demo-app/a.go | tail -n 3":          "/Users/alice/demo-app/a.go",
		"cat a.go *.md \"$F\"":  "a.go",
		"grep -n x a.go":        "",
		"sed -i '' s/a/b/ a.go": "",
	} {
		if got := strings.Join(readPaths(cmd), " "); got != want {
			t.Errorf("readPaths(%q) = %q, want %q", cmd, got, want)
		}
	}
	for cmd, want := range map[string]string{
		"sed -n 1,200p a.go":         "a.go:1-200",
		"sed -n '201,400p' a.go":     "a.go:201-400",
		"sed -n 5p a.go":             "a.go:5-5",
		"sed -n 9,5p a.go":           "a.go:1-max",
		"sed 5,9p a.go":              "a.go:1-max",
		"head -n 20 a.go":            "a.go:1-20",
		"head -20 a.go":              "a.go:1-20",
		"tail -n 20 a.go":            "a.go:1-max",
		"cat a.go":                   "a.go:1-max",
		"nl a.go | sed -n 1,3p":      "a.go:1-max",
		"sed -n 1,5p a.go; cat b.go": "a.go:1-5 b.go:1-max",
	} {
		var got []string
		for _, s := range readSpans(cmd) {
			hi := fmt.Sprint(s.hi)
			if s.hi == math.MaxInt {
				hi = "max"
			}
			got = append(got, fmt.Sprintf("%s:%d-%s", s.path, s.lo, hi))
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("readSpans(%q) = %q, want %q", cmd, g, want)
		}
	}
	for cmd, want := range map[string]string{
		"ultron mark 'go test red | next: x' && cd w && go  test ./... -race > l.log 2>&1; echo $?": "go test ./... -race",
		"go vet ./... && go build ./... && go test ./... | tail -3":                                 "go vet ./... && go build ./... && go test ./...",
		"/Users/alice/bin/env-run scripts/check.sh --skip-npm-ci":                                   "/Users/alice/bin/env-run scripts/check.sh --skip-npm-ci",
		"npm run typecheck": "npm run typecheck",
		"git status":        "",
		"echo make it so":   "",
		// The gate word must be the segment's command, not an argument.
		"grep -rn make docs":                 "",
		"git log --grep make":                "",
		"cat scripts/check.sh":               "",
		"rg 'go test' docs":                  "",
		"FOO=1 go test ./...":                "FOO=1 go test ./...",
		"time go test ./...":                 "time go test ./...",
		"/usr/local/go/bin/go vet ./...":     "/usr/local/go/bin/go vet ./...",
		"/bin/demo-env TE-02 1 go vet ./...": "/bin/demo-env TE-02 1 go vet ./...",
		"$W $ITEM $SLOT go test ./... -race": "$W $ITEM $SLOT go test ./... -race",
		"ultron-env scripts/check.sh":        "ultron-env scripts/check.sh",
		"timeout 60 make test":               "timeout 60 make test",
	} {
		if got := gateKey(cmd); got != want {
			t.Errorf("gateKey(%q) = %q, want %q", cmd, got, want)
		}
	}
}
