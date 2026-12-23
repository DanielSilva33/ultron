package attr_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
)

const cwd = "/Users/alice/code/demo-app"

func tierOf(t domain.Tier) func(string) domain.Tier { return func(string) domain.Tier { return t } }

// run feeds lines and returns the first answer per call.
func run(lines []string, tier domain.Tier) map[string]*domain.Ctx {
	f := attr.New(tierOf(tier))
	out := map[string]*domain.Ctx{}
	for _, l := range lines {
		c := f.Feed([]byte(l + "\n"))
		if c == nil {
			continue
		}
		for _, id := range attrfix.Calls {
			if _, done := out[id]; !done && strings.Contains(l, `"`+id+`"`) {
				out[id] = c
			}
		}
	}
	return out
}

func drop(lines []string, sub string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return strings.Contains(l, sub) })
}

// One fixture call reaches every class from its own signal; the counts are
// the class bytes times the spike's ratios.
func TestDemoAttributesEveryClass(t *testing.T) {
	got := run(attrfix.Demo("s1", cwd), domain.TierFull)
	want := [domain.NumCtxClasses]int64{
		domain.CtxSystem: 990, domain.CtxTools: 245, domain.CtxClaudeMD: 500, domain.CtxSkills: 209, domain.CtxLessons: 292,
		domain.CtxFileRead: 535, domain.CtxToolOutput: 1461, domain.CtxBrief: 250, domain.CtxHandback: 250, domain.CtxAssistant: 903,
	}
	if c := got["msg_d3"]; c == nil || c.Method != domain.CtxChain || c.N != want {
		t.Fatalf("msg_d3 %+v want %v", c, want)
	}
	// The first call holds only the shape, the brief and the attachment.
	if c := got["msg_d1"]; c.N[domain.CtxAssistant] != 0 || c.N[domain.CtxClaudeMD] != 167 || c.N[domain.CtxBrief] != 250 {
		t.Fatalf("msg_d1 %+v", c)
	}
}

// keep < len(base) is a rewind: the cut messages leave the context.
func TestRewindKeepCutsClasses(t *testing.T) {
	c := run(attrfix.Demo("s1", cwd), domain.TierFull)["msg_d4"]
	if c.Method != domain.CtxChain || c.N[domain.CtxAssistant] != 0 || c.N[domain.CtxToolOutput] != 0 || c.N[domain.CtxBrief] != 375 {
		t.Fatalf("msg_d4 %+v", c)
	}
}

// Telemetry is path-free: path-bearing reads fold into file_read, while
// path-free signals (the instructions attachment, the Skill tool) stay.
func TestTelemetryTierFoldsPathSignals(t *testing.T) {
	full := run(attrfix.Demo("s1", cwd), domain.TierFull)["msg_d3"]
	tel := run(attrfix.Demo("s1", cwd), domain.TierTelemetry)["msg_d3"]
	if tel.N[domain.CtxLessons] != 0 || tel.N[domain.CtxClaudeMD] != 167 || tel.N[domain.CtxSkills] != 209 ||
		tel.N[domain.CtxFileRead] <= full.N[domain.CtxFileRead] {
		t.Fatalf("telemetry %+v", tel)
	}
	if d := float64(tel.Sum()-full.Sum()) / float64(full.Sum()); d > 0.01 || d < -0.01 {
		t.Fatalf("totals moved %.3f", d)
	}
}

// Every surprise in the undocumented records degrades to none, never a guess.
func TestDegradesToNone(t *testing.T) {
	demo := attrfix.Demo("s1", cwd)
	cases := map[string][]string{
		"missing shape":    drop(demo, `"api-request-shape"`),
		"unknown version":  strings.Split(strings.ReplaceAll(strings.Join(demo, "\n"), `"version":"2.1.345"`, `"version":"3.0.0"`), "\n"),
		"pre-2.1.339":      strings.Split(strings.ReplaceAll(strings.Join(demo, "\n"), `"version":"2.1.345"`, `"version":"2.1.300"`), "\n"),
		"broken base":      drop(demo, `"id":"req-1"`),
		"not a hash":       strings.Split(strings.Replace(strings.Join(demo, "\n"), `"tail":["`, `"tail":["zz`, 1), "\n"),
		"missing tail key": strings.Split(strings.ReplaceAll(strings.Join(demo, "\n"), `"tail":`, `"tale":`), "\n"),
		"keep past base":   strings.Split(strings.Replace(strings.Join(demo, "\n"), `"id":"req-2","keep":2`, `"id":"req-2","keep":3`, 1), "\n"),
	}
	for name, lines := range cases {
		got := run(lines, domain.TierFull)
		for _, id := range attrfix.Calls[1:] {
			if c := got[id]; c == nil || c.Method != domain.CtxNone || c.Sum() != 0 {
				t.Errorf("%s: %s = %+v, want none", name, id, c)
			}
		}
	}
}

// A blob the file never logged is a hole, not a failure: alternation gives
// it a role and the user group counts as its file-order gap.
func TestMissingBlobStillAttributes(t *testing.T) {
	c := run(drop(attrfix.Demo("s1", cwd), `"api-request-blob"`), domain.TierFull)["msg_d3"]
	if c == nil || c.Method != domain.CtxChain || c.N[domain.CtxAssistant] != 903 || c.N[domain.CtxFileRead] != 535 {
		t.Fatalf("msg_d3 %+v", c)
	}
}

// An assistant hash nothing resolves takes the next assistant of its
// querySource in file order.
func TestUnresolvedAssistantIsInferred(t *testing.T) {
	demo := attrfix.Demo("s1", cwd)
	var a1 string
	for _, l := range demo {
		if strings.Contains(l, `"id":"req-2"`) {
			a1 = l[strings.Index(l, `"tail":["`)+9:][:64]
		}
	}
	lines := strings.Split(strings.ReplaceAll(strings.Join(demo, "\n"), a1, strings.Repeat("ab", 32)), "\n")
	c := run(lines, domain.TierFull)["msg_d2"]
	if c == nil || c.Method != domain.CtxChain || c.N[domain.CtxAssistant] != 348 {
		t.Fatalf("msg_d2 %+v", c)
	}
}

// Garbage, a truncated line and a junk record never panic the reader.
func TestFeedSurvivesGarbage(t *testing.T) {
	f := attr.New(nil)
	for _, l := range []string{"", "{", "null", `{"type":"api-request","keep":-1,"tail":[]}`, `{"type":"user","message":7}`,
		`{"type":"assistant","message":{"id":"m","content":"x"}}`, `{"type":"attachment","rendered":[{"content":[1]}]}`} {
		f.Feed([]byte(l))
	}
	if c := f.Feed([]byte(`{"type":"assistant","requestRef":"r","message":{"id":"m2","content":[]}}`)); c == nil || c.Method != domain.CtxNone {
		t.Fatalf("got %+v", c)
	}
}

// One chain per querySource, at most 32 sources: a base evicted by the cap
// degrades its call instead of growing the state.
func TestSourceCapEvictsOldestChain(t *testing.T) {
	b := &attrfix.Builder{Session: "s1", Cwd: cwd, Version: "2.1.345"}
	b.Shape("shape-1", attrfix.Pad("You are a demo agent.", 400), nil)
	u := b.User(attrfix.Pad("Ship the demo-app page.", 200), false)
	for i := range 33 {
		b.Request("req-"+string(rune('a'+i)), "", 0, []string{u}, "source-"+string(rune('a'+i)), "shape-1")
	}
	b.Request("req-old", "req-a", 1, []string{}, "source-a", "shape-1")
	b.Assistant("msg_old", "req-old", []any{map[string]any{"type": "text", "text": "x"}}, 1, 0)
	b.Request("req-new", "req-"+string(rune('a'+32)), 1, []string{}, "source-z", "shape-1")
	b.Assistant("msg_new", "req-new", []any{map[string]any{"type": "text", "text": "y"}}, 1, 0)
	f := attr.New(tierOf(domain.TierFull))
	var got []domain.CtxMethod
	for _, l := range b.Lines() {
		if c := f.Feed([]byte(l)); c != nil {
			got = append(got, c.Method)
		}
	}
	if !slices.Equal(got, []domain.CtxMethod{domain.CtxNone, domain.CtxChain}) || f.Misses()["request_not_cached"] != 0 || f.Misses()["bad_request"] != 1 {
		t.Fatalf("methods %v misses %v", got, f.Misses())
	}
}

// No base and keep > 0 names messages nothing logged: bad, not truncated.
func TestKeepWithoutBaseDegrades(t *testing.T) {
	lines := strings.Split(strings.Replace(strings.Join(attrfix.Demo("s1", cwd), "\n"), `"id":"req-1","keep":0`, `"id":"req-1","keep":1`, 1), "\n")
	if c := run(lines, domain.TierFull)["msg_d1"]; c == nil || c.Method != domain.CtxNone {
		t.Fatalf("msg_d1 %+v", c)
	}
}

var hashRe = regexp.MustCompile(`[0-9a-f]{64}`)

// A changed hash scheme (here: every hash the harness names re-hashed, blob
// records included) resolves nothing but blobs: every call degrades instead
// of shipping gap and file-order guesses as chain.
func TestHashSchemeDriftDegrades(t *testing.T) {
	var lines []string
	for _, l := range attrfix.Demo("s1", cwd) {
		lines = append(lines, hashRe.ReplaceAllStringFunc(l, func(h string) string {
			d := sha256.Sum256([]byte(h))
			return hex.EncodeToString(d[:])
		}))
	}
	for id, c := range run(lines, domain.TierFull) {
		if c.Method != domain.CtxNone {
			t.Errorf("%s = %+v, want none", id, c)
		}
	}
	f := attr.New(tierOf(domain.TierFull))
	for _, l := range lines {
		f.Feed([]byte(l))
	}
	if f.Misses()["unresolved"] != len(attrfix.Calls) {
		t.Fatalf("misses %v", f.Misses())
	}
	if h := f.Resolved(); h[0] != int64(len(attrfix.Calls)) {
		t.Fatalf("resolved histogram %v", h)
	}
}

// A line the reader skipped (over its size cap) may be the hash a later
// chain cannot resolve: those calls degrade; earlier ones do not.
func TestSkippedLineDegradesLaterHoles(t *testing.T) {
	f := attr.New(tierOf(domain.TierFull))
	got := map[string]domain.CtxMethod{}
	for _, l := range attrfix.Demo("s1", cwd) {
		if strings.Contains(l, `"tool_use_id":"tu-2"`) {
			f.Skip()
			continue
		}
		if c := f.Feed([]byte(l)); c != nil {
			for _, id := range attrfix.Calls {
				if _, done := got[id]; !done && strings.Contains(l, `"`+id+`"`) {
					got[id] = c.Method
				}
			}
		}
	}
	want := map[string]domain.CtxMethod{"msg_d1": domain.CtxChain, "msg_d2": domain.CtxChain, "msg_d3": domain.CtxNone, "msg_d4": domain.CtxChain}
	if !maps.Equal(got, want) || f.Misses()["oversized_line"] != 1 {
		t.Fatalf("methods %v misses %v", got, f.Misses())
	}
}

// A panic inside Feed files its own reason: a stale or empty one would hide
// it from usage_attr_degraded.
func TestPanicRecordsItsOwnReason(t *testing.T) {
	for name, boom := range map[string]func(){
		"plain":   func() { panic("boom") },
		"runtime": func() { var m map[string]int; m["x"]++ },
	} {
		f := attr.New(func(string) domain.Tier { boom(); return domain.TierFull })
		var c *domain.Ctx
		for _, l := range attrfix.Demo("s1", cwd) {
			if c = f.Feed([]byte(l)); c != nil {
				break
			}
		}
		if c == nil || c.Method != domain.CtxNone || f.LastMiss() != "panic" || f.Misses()["panic"] != 1 || !strings.HasPrefix(f.Broken(), "panic") {
			t.Errorf("%s: ctx %+v last %q misses %v broken %q", name, c, f.LastMiss(), f.Misses(), f.Broken())
		}
	}
}

// A hole from before the skipped line is an ordinary one: the calls that keep
// it stay chain; only a chain naming a message first seen after the skip goes
// none.
func TestSkipOnlyDegradesChainsNamingLaterHoles(t *testing.T) {
	b := &attrfix.Builder{Session: "s1", Cwd: cwd, Version: "2.1.345"}
	b.Shape("shape-1", attrfix.Pad("You are a demo agent.", 400), nil)
	txt := func(s string) []any { return []any{map[string]any{"type": "text", "text": s}} }
	brief := b.User(attrfix.Pad("Ship the demo-app page.", 300), false)
	b.Request("req-1", "", 0, []string{brief}, "main", "shape-1")
	a1 := b.Assistant("msg_e1", "req-1", txt(attrfix.Pad("first", 200)), 1, 0)
	hole := b.User(attrfix.Pad("ordinary hole", 100), false)
	b.Request("req-2", "req-1", 1, []string{a1, hole}, "main", "shape-1")
	a2 := b.Assistant("msg_e2", "req-2", txt(attrfix.Pad("second", 200)), 1, 0)
	late := b.User(attrfix.Pad("skipped line", 100), false)
	b.Request("req-3", "req-2", 3, []string{a2, late}, "main", "shape-1")
	b.Assistant("msg_e3", "req-3", txt(attrfix.Pad("third", 200)), 1, 0)
	again := b.User(attrfix.Pad("start over", 100), false)
	b.Request("req-4", "req-3", 3, []string{again}, "main", "shape-1")
	b.Assistant("msg_e4", "req-4", txt("ok"), 1, 0)
	f := attr.New(tierOf(domain.TierFull))
	got := map[string]domain.CtxMethod{}
	for _, l := range b.Lines() {
		if strings.Contains(l, "ordinary hole") {
			continue // never logged: a hole with no skip behind it
		}
		if strings.Contains(l, "skipped line") {
			f.Skip()
			continue
		}
		if c := f.Feed([]byte(l)); c != nil {
			id := regexp.MustCompile(`msg_e\d`).FindString(l)
			if _, done := got[id]; !done {
				got[id] = c.Method
			}
		}
	}
	want := map[string]domain.CtxMethod{"msg_e1": domain.CtxChain, "msg_e2": domain.CtxChain, "msg_e3": domain.CtxNone, "msg_e4": domain.CtxChain}
	if !maps.Equal(got, want) || f.Misses()["oversized_line"] != 1 {
		t.Fatalf("methods %v misses %v", got, f.Misses())
	}
}
