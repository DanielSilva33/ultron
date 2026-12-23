package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
)

// recorder keeps every request body exactly as it would go on the wire.
type recorder struct {
	mu     sync.Mutex
	bodies [][]byte
	rows   []api.UsageRow
}

func (r *recorder) SendUsage(_ context.Context, rows []api.UsageRow) (api.UsageResponse, error) {
	b, err := json.Marshal(api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows})
	if err != nil {
		return api.UsageResponse{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, b)
	r.rows = append(r.rows, rows...)
	return api.UsageResponse{Accepted: len(rows)}, nil
}

const sess = "0b6c7e0e-1111-2222-3333-444455556666"

// Every line carries canaries where real transcripts carry text, paths and
// tool payloads. None may reach the wire.
var mainLines = []string{
	`{"type":"user","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","message":{"role":"user","content":"CANARY-prompt"},"timestamp":"2026-12-17T10:00:00.000Z"}`,
	`{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","gitBranch":"CANARY-branch","effort":"high","requestId":"req_CANARY","uuid":"u-1","timestamp":"2026-12-17T10:00:01.000Z","message":{"id":"msg_A","model":"claude-opus-x","role":"assistant","content":[{"type":"thinking","thinking":"CANARY-thinking"}],"usage":{"input_tokens":2,"cache_creation_input_tokens":300,"cache_read_input_tokens":400,"output_tokens":50,"service_tier":"CANARY-tier","cache_creation":{"ephemeral_1h_input_tokens":300}}}}`,
	`{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","timestamp":"2026-12-17T10:00:02.000Z","message":{"id":"msg_A","model":"claude-opus-x","content":[{"type":"tool_use","name":"Bash","input":{"command":"echo CANARY-command"}}],"usage":{"input_tokens":2,"cache_creation_input_tokens":300,"cache_read_input_tokens":400,"output_tokens":75}}}`,
	`{"type":"user","sessionId":"` + sess + `","toolUseResult":{"stdout":"CANARY-output","usage":{"input_tokens":9}},"message":{"role":"user","content":[{"type":"tool_result","content":"CANARY-output"}]},"timestamp":"2026-12-17T10:00:03.000Z"}`,
	`{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","timestamp":"2026-12-17T10:00:04.000Z","message":{"id":"msg_synthetic","model":"<synthetic>","content":[{"type":"text","text":"CANARY-error"}],"usage":{"input_tokens":0,"output_tokens":0}}}`,
	`{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","timestamp":"2026-12-17T10:00:05.000Z","message":{"id":"msg_B","model":"claude-opus-x","content":[{"type":"text","text":"CANARY-answer with \"usage\" inside"}],"usage":{"input_tokens":3,"cache_creation_input_tokens":0,"cache_read_input_tokens":700,"output_tokens":20}}}`,
}

var subLines = []string{
	`{"type":"assistant","sessionId":"` + sess + `","agentId":"a0123456789abcdef","isSidechain":true,"cwd":"/Users/alice/code/demo-app","slug":"CANARY-slug","timestamp":"2026-12-17T10:00:06.000Z","message":{"id":"msg_C","model":"claude-haiku-x","content":[{"type":"text","text":"CANARY-sub"}],"usage":{"input_tokens":1,"cache_creation_input_tokens":10,"cache_read_input_tokens":20,"output_tokens":5}}}`,
}

var allowed = []string{"message_id", "model", "session", "agent", "ts", "input_tokens", "output_tokens",
	"cache_creation_input_tokens", "cache_read_input_tokens", "cache_creation", "ctx"}

// ctxAllowed is the whole ctx object: a method label and ten integers.
var ctxAllowed = []string{"method", "system", "tools", "claude_md", "skills", "lessons", "file_read",
	"tool_output", "brief", "handback", "assistant"}

func writeLines(t *testing.T, path string, lines []string, mode int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|mode, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (root, state, main string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "projects")
	main = filepath.Join(root, "-Users-alice-code-demo-app", sess+".jsonl")
	writeLines(t, main, mainLines, os.O_TRUNC)
	writeLines(t, filepath.Join(root, "-Users-alice-code-demo-app", sess, "subagents", "agent-a0123456789abcdef.jsonl"), subLines, os.O_TRUNC)
	return root, filepath.Join(t.TempDir(), "state", "usage-cursors.json"), main
}

// Only allowlisted keys and no transcript content ever reach the wire.
func TestAdapterShipsOnlyAllowlistedFields(t *testing.T) {
	root, state, _ := setup(t)
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}
	if err := a.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.bodies) == 0 {
		t.Fatal("nothing shipped")
	}
	for _, b := range rec.bodies {
		if strings.Contains(string(b), "CANARY") || strings.Contains(string(b), "alice") {
			t.Fatalf("transcript content left the host: %s", b)
		}
		var req map[string]json.RawMessage
		if err := json.Unmarshal(b, &req); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(req))
		for k := range req {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"host", "host_kind", "rows"}) {
			t.Fatalf("envelope keys %v", keys)
		}
		var rows []map[string]any
		if err := json.Unmarshal(req["rows"], &rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			for k := range r {
				if !slices.Contains(allowed, k) {
					t.Errorf("forbidden field %q shipped", k)
				}
			}
			c, _ := r["ctx"].(map[string]any)
			for k, v := range c {
				if _, num := v.(float64); !slices.Contains(ctxAllowed, k) || k != "method" && !num {
					t.Errorf("forbidden ctx field %q=%v shipped", k, v)
				}
			}
		}
	}
	got := map[string]api.UsageRow{}
	for _, r := range rec.rows {
		// Pre-2.1.339 lines carry no request records: each call says so.
		if r.Ctx == nil || r.Ctx.Method != "none" || CtxOf(*r.Ctx).Sum() != 0 {
			t.Errorf("%s: ctx %+v, want method none", r.MessageID, r.Ctx)
		}
		r.Ctx = nil
		got[r.MessageID] = r
	}
	want := map[string]api.UsageRow{
		"msg_A": {MessageID: "msg_A", Model: "claude-opus-x", Session: sess, TS: "2026-12-17T10:00:01.000Z", Input: 2, Output: 75, CacheCreation: 300, CacheRead: 400},
		"msg_B": {MessageID: "msg_B", Model: "claude-opus-x", Session: sess, TS: "2026-12-17T10:00:05.000Z", Input: 3, Output: 20, CacheRead: 700},
		"msg_C": {MessageID: "msg_C", Model: "claude-haiku-x", Session: sess, Agent: "a0123456789abcdef", TS: "2026-12-17T10:00:06.000Z", Input: 1, Output: 5, CacheCreation: 10, CacheRead: 20},
	}
	if len(rec.rows) != len(want) {
		t.Fatalf("rows %+v", rec.rows)
	}
	// TE-01f: the TTL split ships, merged over the message's block lines.
	split := map[string]api.CacheSplit{"msg_A": {W1h: 300}}
	for id, w := range want {
		g := got[id]
		if sp, ok := split[id]; ok != (g.CacheSplit != nil) || ok && *g.CacheSplit != sp {
			t.Errorf("%s: split %+v want %+v", id, g.CacheSplit, sp)
		}
		g.CacheSplit = nil
		if g != w {
			t.Errorf("%s: got %+v want %+v", id, g, w)
		}
	}
}

// A restarted adapter resumes from its cursors: old calls are not resent,
// a trailing partial line waits, and only new calls go out.
func TestAdapterResumesFromCursors(t *testing.T) {
	root, state, main := setup(t)
	ctx := context.Background()
	first := &recorder{}
	if err := (&Adapter{Root: root, StatePath: state, Client: first, Policy: demoPolicy}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if len(first.rows) != 3 {
		t.Fatalf("first sweep rows %d", len(first.rows))
	}
	if fi, err := os.Stat(state); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", fi, err)
	}

	f, err := os.OpenFile(main, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(strings.Replace(mainLines[5], "msg_B", "msg_D", 1), "10:00:05", "10:00:09", 1)
	if _, err := f.WriteString(next[:40]); err != nil {
		t.Fatal(err)
	}
	restarted := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: restarted, Policy: demoPolicy}
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if len(restarted.rows) != 0 {
		t.Fatalf("restart resent %d rows", len(restarted.rows))
	}
	if _, err := f.WriteString(next[40:] + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if len(restarted.rows) != 1 || restarted.rows[0].MessageID != "msg_D" {
		t.Fatalf("after append: %+v", restarted.rows)
	}
}

func appendRaw(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func assistant(id, pad string) string {
	return `{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/demo-app","timestamp":"2026-12-17T10:00:07.000Z","message":{"id":"` + id +
		`","model":"claude-opus-x","content":[{"type":"text","text":"` + pad + `"}],"usage":{"input_tokens":1,"output_tokens":2}}}`
}

func ids(rows []api.UsageRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.MessageID
	}
	slices.Sort(out)
	return out
}

func oneFile(t *testing.T, lines ...string) (root, state, path string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "projects")
	path = filepath.Join(root, "p", sess+".jsonl")
	writeLines(t, path, lines, os.O_TRUNC)
	return root, filepath.Join(t.TempDir(), "state.json"), path
}

func size(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// A line over the cap is skipped unparsed and the cursor moves past it.
func TestOversizedLineIsSkipped(t *testing.T) {
	huge := assistant("msg_huge", strings.Repeat("x", 3<<20))
	root, state, path := oneFile(t, assistant("msg_1", "a"), huge, assistant("msg_2", "b"))
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, MaxLine: 1 << 20, Policy: demoPolicy}
	if err := a.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ids(rec.rows); !slices.Equal(got, []string{"msg_1", "msg_2"}) {
		t.Fatalf("rows %v", got)
	}
	if a.cursors[path] != size(t, path) {
		t.Fatalf("cursor %d, size %d", a.cursors[path], size(t, path))
	}
}

// A huge line still being written is consumed once: the cursor goes to EOF,
// and the rest of that line, when it lands, is dropped as the fragment it is.
func TestOversizedPartialTailIsNotReread(t *testing.T) {
	root, state, path := oneFile(t, assistant("msg_1", "a"))
	appendRaw(t, path, assistant("msg_huge", strings.Repeat("x", 3<<20))[:2<<20+100])
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, MaxLine: 1 << 20, Policy: demoPolicy}
	ctx := context.Background()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if a.cursors[path] != size(t, path) {
		t.Fatalf("cursor %d, size %d: the partial tail would be re-read", a.cursors[path], size(t, path))
	}
	appendRaw(t, path, strings.Repeat("y", 1<<20)+`"}]}}`+"\n"+assistant("msg_2", "b")+"\n")
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ids(rec.rows); !slices.Equal(got, []string{"msg_1", "msg_2"}) {
		t.Fatalf("rows %v", got)
	}
	if a.cursors[path] != size(t, path) {
		t.Fatalf("cursor %d, size %d", a.cursors[path], size(t, path))
	}
}

// A file that shrinks was rewritten in place: it is read again from byte 0.
func TestTruncationResetsCursor(t *testing.T) {
	root, state, path := oneFile(t, assistant("msg_1", strings.Repeat("a", 200)), assistant("msg_2", "b"))
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}
	ctx := context.Background()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	writeLines(t, path, []string{assistant("msg_3", "c")}, os.O_TRUNC)
	if size(t, path) >= a.cursors[path] {
		t.Fatal("fixture must shrink the file")
	}
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ids(rec.rows); !slices.Equal(got, []string{"msg_1", "msg_2", "msg_3"}) {
		t.Fatalf("rows %v", got)
	}
}

// Unreadable or unrecognised lines ship nothing and still move the cursor.
func TestMalformedAndUnknownShapesFailClosed(t *testing.T) {
	head := `{"type":"assistant","sessionId":"` + sess + `","timestamp":"2026-12-17T10:00:07.000Z",`
	bad := []string{
		`{"type":"assistant","usage":{{{ garbage`,
		`not json at all "usage"`,
		head + `"message":"a string, not an object","usage":{}}`,
		head + `"message":{"id":"msg_s","model":"m","usage":"1,2,3"}}`,
		head + `"message":{"id":"msg_a","model":"m","usage":[1,2]}}`,
		head + `"message":{"id":"msg_t","model":"m","usage":{"input_tokens":"many"}}}`,
		head + `"message":{"id":"msg_f","model":"m","usage":{"input_tokens":1.5}}}`,
		`{"type":"system_v2","sessionId":"` + sess + `","message":{"id":"msg_n","model":"m","usage":{"input_tokens":1}}}`,
		`{"type":"assistant","message":{"id":"msg_ns","model":"m","usage":{"input_tokens":1}}}`,
		`["usage"]`,
		`{"type":"assistant","sessionId":"` + sess + `","message":{"id":"msg_nu","model":"m"}} "usage"`,
	}
	root, state, path := oneFile(t, append(bad, assistant("msg_ok", "a"))...)
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}
	if err := a.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ids(rec.rows); !slices.Equal(got, []string{"msg_ok"}) {
		t.Fatalf("rows %v", got)
	}
	if a.cursors[path] != size(t, path) {
		t.Fatalf("cursor %d, size %d", a.cursors[path], size(t, path))
	}
}

// Rows the brain would reject (ident charset and length bounds) never leave
// the host, and the cursor moves past them.
func TestRowsOutsideServerBoundsAreDropped(t *testing.T) {
	long := func(id string) string {
		return strings.Replace(assistant(id, "a"), `"claude-opus-x"`, `"`+strings.Repeat("m", 65)+`"`, 1)
	}
	lines := []string{
		assistant(strings.Repeat("i", 129), "a"),
		assistant("msg bad space", "a"),
		long("msg_longmodel"),
		strings.Replace(assistant("msg_neg", "a"), `"input_tokens":1`, `"input_tokens":-5`, 1),
		assistant("msg_ok", "a"),
	}
	root, state, path := oneFile(t, lines...)
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}
	if err := a.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ids(rec.rows); !slices.Equal(got, []string{"msg_ok"}) {
		t.Fatalf("rows %v", got)
	}
	if a.cursors[path] != size(t, path) {
		t.Fatalf("cursor %d, size %d", a.cursors[path], size(t, path))
	}
}

// flaky refuses every batch that carries a poisoned session.
type flaky struct {
	recorder
	poison string
}

func (f *flaky) SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error) {
	for _, r := range rows {
		if r.Session == f.poison {
			return api.UsageResponse{}, errors.New("brain: 413")
		}
	}
	return f.recorder.SendUsage(ctx, rows)
}

// One file the brain keeps refusing does not hold back the others, and it is
// retried once the brain accepts it.
func TestFailingFileDoesNotStallOthers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	bad, good := "bad-session", "good-session"
	badPath := filepath.Join(root, "a", "a.jsonl") // walked first
	goodPath := filepath.Join(root, "b", "b.jsonl")
	writeLines(t, badPath, []string{strings.Replace(assistant("msg_bad", "a"), sess, bad, 1)}, os.O_TRUNC)
	writeLines(t, goodPath, []string{strings.Replace(assistant("msg_good", "a"), sess, good, 1)}, os.O_TRUNC)
	fl := &flaky{poison: bad}
	a := &Adapter{Root: root, StatePath: filepath.Join(t.TempDir(), "state.json"), Client: fl, Policy: demoPolicy}
	ctx := context.Background()
	if err := a.Sweep(ctx); err == nil {
		t.Fatal("the failure must still surface, so Run backs off")
	}
	if got := ids(fl.rows); !slices.Equal(got, []string{"msg_good"}) {
		t.Fatalf("rows %v", got)
	}
	if a.cursors[badPath] != 0 || a.cursors[goodPath] != size(t, goodPath) {
		t.Fatalf("cursors %v", a.cursors)
	}
	fl.poison = ""
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ids(fl.rows); !slices.Equal(got, []string{"msg_bad", "msg_good"}) {
		t.Fatalf("rows after recovery %v", got)
	}
}

// demoPolicy puts the fixtures' cwd in a telemetry project.
func demoPolicy() ([]string, domain.Policy, error) {
	return []string{"/Users/alice/code"}, domain.Policy{Default: domain.TierTelemetry}, nil
}

// Without a readable policy nothing ships: the adapter fails closed.
func TestAdapterWithoutPolicyShipsNothing(t *testing.T) {
	broken := func() ([]string, domain.Policy, error) { return nil, domain.Policy{}, errors.New("config: bad") }
	for name, pol := range map[string]func() ([]string, domain.Policy, error){"nil": nil, "error": broken} {
		root, state, _ := setup(t)
		rec := &recorder{}
		if err := (&Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}).Sweep(context.Background()); err == nil {
			t.Errorf("%s policy: Sweep succeeded", name)
		}
		if len(rec.rows) != 0 {
			t.Errorf("%s policy: shipped %d rows", name, len(rec.rows))
		}
	}
}

// A usage line carries its cwd; one without inherits the file's last cwd,
// and with none known yet it is dropped, never guessed.
func TestAdapterResolvesEachLinesCwd(t *testing.T) {
	head := `{"type":"assistant","sessionId":"` + sess + `","timestamp":"2026-12-17T10:00:07.000Z",`
	root, state, _ := oneFile(t,
		head+`"message":{"id":"msg_nocwd","model":"m","usage":{"input_tokens":1}}}`,
		head+`"cwd":"/Users/alice/code/demo-app","message":{"id":"msg_on","model":"m","usage":{"input_tokens":1}}}`,
		head+`"message":{"id":"msg_inherit","model":"m","usage":{"input_tokens":1}}}`,
		head+`"cwd":"/Users/alice/code/secret-lab","message":{"id":"msg_off","model":"m","usage":{"input_tokens":1}}}`,
	)
	rec := &recorder{}
	pol := func() ([]string, domain.Policy, error) {
		r, p, err := demoPolicy()
		p.Tiers = map[string]domain.Tier{"secret-lab": domain.TierOff}
		return r, p, err
	}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}
	if err := a.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(rec.rows), ","); got != "msg_inherit,msg_on" {
		t.Errorf("shipped %s, want msg_inherit,msg_on", got)
	}
	// The file touched an off project, so no cursor names it on disk.
	if b, _ := os.ReadFile(state); strings.Contains(string(b), ".jsonl") {
		t.Errorf("cursor kept for an off transcript: %s", b)
	}
	// Nor is it re-read while it does not grow.
	rec.rows = nil
	if err := a.Sweep(context.Background()); err != nil || len(rec.rows) != 0 {
		t.Errorf("re-read: %v %v", ids(rec.rows), err)
	}
}

// An off project turned on after a restart resumes from its saved cursor: the
// off period never ships, and the state file still names no path.
func TestOffCursorSurvivesRestart(t *testing.T) {
	line := func(id string) string {
		return `{"type":"assistant","sessionId":"` + sess + `","cwd":"/Users/alice/code/secret-lab","timestamp":"2026-12-17T10:00:07.000Z","message":{"id":"` +
			id + `","model":"m","usage":{"input_tokens":1}}}`
	}
	root, state, path := oneFile(t, line("msg_off1"), line("msg_off2"))
	tier := domain.TierOff
	pol := func() ([]string, domain.Policy, error) {
		r, p, err := demoPolicy()
		p.Tiers = map[string]domain.Tier{"secret-lab": tier}
		return r, p, err
	}
	rec := &recorder{}
	if err := (&Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.rows) != 0 {
		t.Fatalf("off project shipped %v", ids(rec.rows))
	}
	b, _ := os.ReadFile(state)
	if strings.Contains(string(b), "jsonl") || strings.Contains(string(b), "secret-lab") || !strings.Contains(string(b), offKey(path)) {
		t.Fatalf("state %s, want only the hashed cursor", b)
	}

	tier = domain.TierTelemetry
	appendRaw(t, path, line("msg_on")+"\n")
	if err := (&Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(rec.rows), ","); got != "msg_on" {
		t.Errorf("after restart shipped %q, want msg_on only", got)
	}
	if b, _ := os.ReadFile(state); strings.Contains(string(b), "jsonl") {
		t.Errorf("state names the transcript once it was off: %s", b)
	}
}

// A transcript read error reaches usage_ship_failed without the path: the
// path names the project, so it never goes to the log.
func TestShipErrorCarriesNoPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	dir := filepath.Join(root, "-Users-alice-code-demo-app", sess+".jsonl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Root: root, StatePath: filepath.Join(t.TempDir(), "state.json"), Client: &recorder{}, Policy: demoPolicy}
	if err := a.load(); err != nil {
		t.Fatal(err)
	}
	// A directory passes the stat and the open, and fails the read.
	err := a.shipFile(context.Background(), dir, func(string) domain.Tier { return domain.TierTelemetry })
	if err == nil {
		t.Fatal("reading a directory must fail")
	}
	if msg := err.Error(); strings.Contains(msg, "demo-app") || strings.Contains(msg, sess) {
		t.Errorf("error names the transcript: %q", msg)
	}
}

// TE-01: a 2.1.339+ transcript ships each call's classes, counts only; an
// adapter restarted mid-file primes its chains from byte 0, so the call
// after the restart still rebuilds (its base was logged before).
func TestAdapterShipsAttributionAcrossRestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	path := filepath.Join(root, "-Users-alice-code-demo-app", sess+".jsonl")
	demo := attrfix.Demo(sess, "/Users/alice/code/demo-app")
	cut := slices.IndexFunc(demo, func(l string) bool { return strings.Contains(l, `"id":"req-4"`) })
	writeLines(t, path, demo[:cut], os.O_TRUNC)
	state := filepath.Join(t.TempDir(), "state.json")
	rec := &recorder{}
	if err := (&Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeLines(t, path, demo[cut:], os.O_APPEND)
	if err := (&Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, b := range rec.bodies {
		if strings.Contains(string(b), "demo-app") || strings.Contains(string(b), "alice") || strings.Contains(string(b), "Lesson") {
			t.Fatalf("transcript text left the host: %s", b)
		}
	}
	if len(rec.rows) != 4 {
		t.Fatalf("rows %d", len(rec.rows))
	}
	for _, r := range rec.rows {
		if r.Ctx == nil || r.Ctx.Method != "chain" {
			t.Fatalf("%s ctx %+v", r.MessageID, r.Ctx)
		}
		if r.Ctx.System+r.Ctx.Tools == 0 {
			t.Fatalf("%s has no shape", r.MessageID)
		}
	}
	if last := rec.rows[3]; last.MessageID != "msg_d4" || last.Ctx.Brief != 375 {
		t.Fatalf("after restart %+v %+v", last, last.Ctx)
	}
}

// A call the attributor cannot rebuild still ships its usage, as none.
func TestAdapterShipsUnattributedRows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	demo := slices.DeleteFunc(attrfix.Demo(sess, "/Users/alice/code/demo-app"), func(l string) bool { return strings.Contains(l, "api-request-shape") })
	writeLines(t, filepath.Join(root, "-Users-alice-code-demo-app", sess+".jsonl"), demo, os.O_TRUNC)
	rec := &recorder{}
	var logs strings.Builder
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	if err := (&Adapter{Root: root, StatePath: filepath.Join(t.TempDir(), "s.json"), Client: rec, Policy: demoPolicy, Log: log}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.rows) != 4 || rec.rows[2].Ctx == nil || rec.rows[2].Ctx.Method != "none" || rec.rows[2].CacheRead != 5690 {
		t.Fatalf("rows %+v", rec.rows)
	}
	// One line per reason, counts and ids only: no path, no transcript text.
	var degraded []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "usage_attr_degraded" {
			degraded = append(degraded, m)
		}
	}
	if len(degraded) != 1 || degraded[0]["reason"] != "shape_missing" || degraded[0]["count"] != float64(4) || degraded[0]["session"] != sess {
		t.Fatalf("degraded logs %v\n%s", degraded, logs.String())
	}
	if strings.Contains(logs.String(), "demo-app") || strings.Contains(logs.String(), "Ship the") {
		t.Fatalf("log leaks:\n%s", logs.String())
	}
}

// A ctx the brain would drop is dropped here too, and its row still ships.
func TestSendableDropsBadCtxKeepsRow(t *testing.T) {
	row := func(id string, c *api.UsageCtx) api.UsageRow {
		return api.UsageRow{MessageID: id, Model: "claude-opus-x", Session: sess, TS: "2026-12-17T10:00:00.000Z", Input: 3, Ctx: c}
	}
	ok, dropped, noCtx := sendable([]api.UsageRow{
		row("msg_good", &api.UsageCtx{Method: "chain", System: 10}),
		row("msg_big", &api.UsageCtx{Method: "chain", Brief: 1 << 31}),
		row("msg_none", &api.UsageCtx{Method: "none", Lessons: 3}),
	})
	if dropped != 0 || noCtx != 2 || len(ok) != 3 || ok[0].Ctx == nil || ok[1].Ctx != nil || ok[2].Ctx != nil || ok[1].Input != 3 {
		t.Fatalf("ok %+v dropped %d noCtx %d", ok, dropped, noCtx)
	}
}

// Past maxAttrFiles the least recently used state goes, not a random one: a
// file touched every sweep keeps its state while idle ones rotate out.
func TestAttrStateEvictsLeastRecentlyUsed(t *testing.T) {
	a := &Adapter{attrs: map[string]*attr.File{}, used: map[string]uint64{}}
	name := func(i int) string { return fmt.Sprintf("f%02d.jsonl", i) }
	for i := range maxAttrFiles {
		a.attrFor(name(i), nil)
	}
	hot := a.attrFor(name(0), nil)
	a.attrFor(name(maxAttrFiles), nil)
	if len(a.attrs) != maxAttrFiles || a.attrs[name(0)] != hot || a.attrs[name(1)] != nil {
		t.Fatalf("kept %v", slices.Sorted(maps.Keys(a.attrs)))
	}
}

// A file whose attributor panics ships its row as none, counted under the
// panic reason, never under an empty one.
func TestReadUsageFilesPanicUnderItsReason(t *testing.T) {
	path := filepath.Join(t.TempDir(), sess+".jsonl")
	writeLines(t, path, attrfix.Demo(sess, "/Users/alice/code/demo-app"), os.O_TRUNC)
	full := func(string) domain.Tier { return domain.TierFull }
	att := attr.New(func(string) domain.Tier { panic("boom") })
	res, err := readUsage(path, 0, defaultMaxLine, "", full, att)
	if err != nil {
		t.Fatal(err)
	}
	if res.degraded["panic"] != 1 || res.degraded[""] != 0 || len(res.rows) != 4 {
		t.Fatalf("degraded %v rows %d", res.degraded, len(res.rows))
	}
}

// TE-01b: each row carries its line's harness version and its chain's
// resolved share; an invalid version is dropped on the edge, the row ships.
func TestAdapterShipsProvenance(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	demo := attrfix.Demo(sess, "/Users/alice/code/demo-app")
	bad := slices.IndexFunc(demo, func(l string) bool { return strings.Contains(l, `"type":"assistant"`) })
	demo[bad] = strings.Replace(demo[bad], `"version":"2.1.345"`, `"version":"2.1.345 x"`, 1)
	if !strings.Contains(demo[bad], `2.1.345 x`) {
		t.Fatal("fixture: no version on the assistant line")
	}
	writeLines(t, filepath.Join(root, "-Users-alice-code-demo-app", sess+".jsonl"), demo, os.O_TRUNC)
	rec := &recorder{}
	if err := (&Adapter{Root: root, StatePath: filepath.Join(t.TempDir(), "s.json"), Client: rec, Policy: demoPolicy}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.rows) != 4 {
		t.Fatalf("rows %d", len(rec.rows))
	}
	for i, r := range rec.rows {
		want := "2.1.345"
		if i == 0 {
			want = ""
		}
		if r.HarnessVersion != want {
			t.Fatalf("%s version %q, want %q", r.MessageID, r.HarnessVersion, want)
		}
		if r.Ctx == nil || r.Ctx.Method != "chain" || r.Ctx.ResolvedPM == nil || *r.Ctx.ResolvedPM < 100 || *r.Ctx.ResolvedPM > 1000 {
			t.Fatalf("%s ctx %+v", r.MessageID, r.Ctx)
		}
	}
	for _, b := range rec.bodies {
		if !strings.Contains(string(b), `"resolved_pm":`) || !strings.Contains(string(b), `"harness_version":"2.1.345"`) {
			t.Fatalf("wire body lacks provenance: %s", b)
		}
	}
}

func TestSendableDropsBadVersionKeepsRow(t *testing.T) {
	pm := int64(2000)
	ok, dropped, noCtx := sendable([]api.UsageRow{
		{MessageID: "msg_v", Model: "claude-opus-x", Session: sess, TS: "2026-12-17T10:00:00.000Z", Input: 3, HarnessVersion: "2.1.345/x"},
		{MessageID: "msg_pm", Model: "claude-opus-x", Session: sess, TS: "2026-12-17T10:00:00.000Z", Input: 3, HarnessVersion: "2.1.345",
			Ctx: &api.UsageCtx{Method: "chain", ResolvedPM: &pm}},
	})
	if dropped != 0 || noCtx != 1 || len(ok) != 2 || ok[0].HarnessVersion != "" || ok[1].HarnessVersion != "2.1.345" || ok[1].Ctx != nil {
		t.Fatalf("ok %+v dropped %d noCtx %d", ok, dropped, noCtx)
	}
}

// Context copied from the session keeps its old time; a usage row is dated
// by its own call, so the copy never moves one.
func TestUsageIsDatedByItsOwnCall(t *testing.T) {
	copied := `{"type":"user","isMeta":true,"timestamp":"2026-12-01T03:32:33.891Z","sessionId":"s","agentId":"a","cwd":"/Users/alice/code/demo-app","message":{"role":"user","content":"hi"}}`
	_, _, path := oneFile(t, copied, assistant("msg_own", ""))
	rows, _, err := AttributeTranscript(path, 0, func(string) domain.Tier { return domain.TierStandard })
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	var own struct{ Timestamp string }
	if err := json.Unmarshal([]byte(assistant("msg_own", "")), &own); err != nil || own.Timestamp == "" || rows[0].TS != own.Timestamp {
		t.Errorf("row dated %s, want its call's %q, %v", rows[0].TS, own.Timestamp, err)
	}
}
