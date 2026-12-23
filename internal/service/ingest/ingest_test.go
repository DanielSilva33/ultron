package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

type fakeProjector struct {
	got domain.SpoolBatch
	dup map[string]bool // event ids already stored
}

func (f *fakeProjector) Project(_ context.Context, b domain.SpoolBatch) (domain.IngestResult, error) {
	f.got = b
	res := domain.IngestResult{Cursor: b.End}
	for _, e := range b.Events {
		if f.dup[e.ID] {
			res.Duplicate++
			continue
		}
		res.Accepted++
		res.NewIDs = append(res.NewIDs, e.ID)
	}
	return res, nil
}

type notified struct{ runs, tools []string }

type fakeNotifier struct{ calls []notified }

func (n *fakeNotifier) Committed(runs, tools []string) {
	n.calls = append(n.calls, notified{runs, tools})
}

func TestIngestNotifiesNewEventsOnly(t *testing.T) {
	const id2 = "fedcba9876543210fedcba9876543210"
	const id1 = "0123456789abcdef0123456789abcdef"
	second := strings.Replace(good, id1, id2, 1)
	second = strings.Replace(second, `"agent":"a-1"`, `"agent":"a-2"`, 1)
	n := &fakeNotifier{}
	f := &fakeProjector{dup: map[string]bool{id1: true}}
	s := Service{P: f, Now: func() time.Time { return now }, Notify: n}
	if _, err := s.Ingest(context.Background(), req(good, second)); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 1 || len(n.calls[0].tools) != 1 || n.calls[0].tools[0] != id2 || len(n.calls[0].runs) != 2 {
		t.Errorf("only the new event is announced: %+v", n.calls)
	}
	n.calls = nil
	f.dup[id2] = true
	if _, err := s.Ingest(context.Background(), req(good, second)); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 0 {
		t.Errorf("a replayed batch notified: %+v", n.calls)
	}
}

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

const good = `{"v":1,"id":"0123456789abcdef0123456789abcdef","ts":"2026-12-17T11:00:00.5Z","hook_us":120,"event":"PostToolUse","session":"s-1","agent":"a-1","agent_type":"backend-dev","project":"demo-app","tier":"full","model":"opus","effort":"high","tool":"Bash","exit":0,"cmd_sha":"0123456789abcdef0123456789abcdef","commit":"abc1234","subject":"Fix it","future_field":{"x":1}}`

func req(lines ...string) api.IngestRequest {
	var n int64
	for _, l := range lines {
		n += int64(len(l)) + 1
	}
	return api.IngestRequest{Host: "mac-1", HostKind: "mac", File: "2026-12-17.jsonl", Offset: 10, End: 10 + n, Lines: lines}
}

func TestIngestRejectsBadLinesAndKeepsGoodOnes(t *testing.T) {
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }}
	bad := map[string]string{
		"json":       `{"v":1,`,
		"version":    strings.Replace(good, `"v":1`, `"v":2`, 1),
		"id":         strings.Replace(good, `0123456789abcdef0123456789abcdef","ts"`, `XYZ","ts"`, 1),
		"ts":         strings.Replace(good, `2026-12-17T11:00:00.5Z`, `2026-12-19T11:00:00Z`, 1),
		"session":    strings.Replace(good, `"s-1"`, `"s 1"`, 1),
		"tier":       strings.Replace(good, `"full"`, `"secret"`, 1),
		"commit":     strings.Replace(good, `"abc1234"`, `"zzz"`, 1),
		"number":     strings.Replace(good, `"exit":0`, `"exit":-1`, 1),
		"text":       strings.Replace(good, `"Fix it"`, `"Fix\nit"`, 1),
		"text C1":    strings.Replace(good, `"Fix it"`, `"Fix\u009b31mit"`, 1),
		"project C1": strings.Replace(good, `"demo-app"`, `"demo\u0085app"`, 1),
		"project":    strings.Replace(good, `"demo-app"`, `"a/b"`, 1),
		"child":      strings.Replace(good, `"session":"s-1",`, `"session":"s-1","child":"a 1",`, 1),
		"agent":      strings.Replace(good, `"session":"s-1",`, ``, 1),
		"event":      strings.Replace(good, `"event":"PostToolUse",`, ``, 1),
		"wrong type": strings.Replace(good, `"exit":0`, `"exit":"0"`, 1),
		"harness":    strings.Replace(good, `"session":"s-1",`, `"session":"s-1","harness":"gemini-cli",`, 1),
		"backend":    strings.Replace(good, `"session":"s-1",`, `"session":"s-1","backend":"http://127.0.0.1:11434",`, 1),
	}
	lines := []string{good}
	var names []string
	for name, l := range bad {
		lines = append(lines, l)
		names = append(names, name)
	}
	res, err := s.Ingest(context.Background(), req(lines...))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.got.Events) != 1 || len(res.Rejected) != len(bad) {
		t.Fatalf("events=%d rejected=%v", len(f.got.Events), res.Rejected)
	}
	for _, r := range res.Rejected {
		want := names[r.Index-1]
		if want != "wrong type" && r.Reason != strings.TrimSuffix(want, " C1") {
			t.Errorf("%s: reason %q", want, r.Reason)
		}
	}
	e := f.got.Events[0]
	if e.Type != domain.EventCommit || e.RunID() != "a-1" || e.Exit == nil || *e.Exit != 0 || e.Tier != domain.TierFull {
		t.Errorf("parsed %+v", e)
	}
}

// Harness and backend pass through as labels; an unstamped line leaves
// both empty for the projector to read as claude-code.
func TestIngestCarriesHarnessAndBackend(t *testing.T) {
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }}
	l := strings.Replace(good, `"session":"s-1",`, `"session":"s-1","harness":"codex","backend":"ollama",`, 1)
	if _, err := s.Ingest(context.Background(), req(l, good)); err != nil {
		t.Fatal(err)
	}
	if len(f.got.Events) != 2 {
		t.Fatalf("events %d", len(f.got.Events))
	}
	if e := f.got.Events[0]; e.Harness != domain.HarnessCodex || e.Backend != domain.BackendOllama {
		t.Errorf("stamped: %q %q", e.Harness, e.Backend)
	}
	if e := f.got.Events[1]; e.Harness != "" || e.Backend != "" {
		t.Errorf("unstamped: %q %q", e.Harness, e.Backend)
	}
}

func TestIngestDefaultsProjectAndTier(t *testing.T) {
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }}
	l := strings.NewReplacer(`"project":"demo-app",`, ``, `"tier":"full",`, ``).Replace(good)
	if _, err := s.Ingest(context.Background(), req(l)); err != nil {
		t.Fatal(err)
	}
	if e := f.got.Events[0]; e.Project != domain.OtherProject || e.Tier != domain.TierTelemetry {
		t.Errorf("project %q tier %q", e.Project, e.Tier)
	}
}

func TestIngestRefusesBadEnvelope(t *testing.T) {
	s := Service{P: &fakeProjector{}}
	cases := map[string]func(*api.IngestRequest){
		"host":       func(r *api.IngestRequest) { r.Host = "bad host" },
		"host_kind":  func(r *api.IngestRequest) { r.HostKind = "phone" },
		"file":       func(r *api.IngestRequest) { r.File = "../etc/passwd" },
		"offset":     func(r *api.IngestRequest) { r.Offset = -1 },
		"end":        func(r *api.IngestRequest) { r.End = r.Offset + 3 },
		"many lines": func(r *api.IngestRequest) { r.Lines = make([]string, api.MaxIngestLines+1); r.End = 1 << 20 },
	}
	for name, mut := range cases {
		r := req(good)
		mut(&r)
		if _, err := s.Ingest(context.Background(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

// Spool lines written before the scanner existed replay unscanned; ingest
// scans each text field again.
func TestIngestQuarantinesOldUnscannedText(t *testing.T) {
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }}
	const u = "9e8b2f6a-7d1c-4e90-8b7c-2a1e5d3f4c1a"
	l := strings.Replace(good, `"subject":"Fix it"`, `"subject":"rotate `+u+`","cwd":"x_`+u+`","item":"DEMO-1","error_kind":"x_`+u+`","err":"x_`+u+`"`, 1)
	if _, err := s.Ingest(context.Background(), req(l)); err != nil {
		t.Fatal(err)
	}
	e := f.got.Events[0]
	if e.Subject != "[quarantined]" || e.Cwd != "[quarantined]" || e.ErrorKind != "[quarantined]" || e.Err != "[quarantined]" || e.Item != "DEMO-1" {
		t.Errorf("subject=%q cwd=%q error_kind=%q err=%q item=%q", e.Subject, e.Cwd, e.ErrorKind, e.Err, e.Item)
	}
}

// A subagent event can revive the main run (ensureMainRun), so the stream
// hears about the main run too: once per batch, and never for a replay.
func TestIngestSubagentEventTouchesMainRun(t *testing.T) {
	const id2 = "fedcba9876543210fedcba9876543210"
	const id3 = "00112233445566778899aabbccddeeff"
	const id1 = "0123456789abcdef0123456789abcdef"
	second := strings.Replace(good, id1, id2, 1)
	second = strings.Replace(second, `"agent":"a-1"`, `"agent":"a-2"`, 1)
	replayed := strings.Replace(good, id1, id3, 1)
	replayed = strings.Replace(replayed, `"session":"s-1"`, `"session":"s-9"`, 1)
	replayed = strings.Replace(replayed, `"agent":"a-1"`, `"agent":"a-9"`, 1)
	n := &fakeNotifier{}
	f := &fakeProjector{dup: map[string]bool{id3: true}}
	s := Service{P: f, Now: func() time.Time { return now }, Notify: n}
	if _, err := s.Ingest(context.Background(), req(good, second, replayed)); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 1 || strings.Join(n.calls[0].runs, ",") != "a-1,s-1,a-2" {
		t.Errorf("runs: %+v", n.calls)
	}
}

// A foreground agent's call returns after the agent stopped: nothing else
// would tell the stream that the child's run got its item.
func TestIngestAgentCallTouchesItsChild(t *testing.T) {
	const call = `{"v":1,"id":"0123456789abcdef0123456789abcdef","ts":"2026-12-17T11:00:00.5Z","event":"PostToolUse","session":"s-1","tool":"Agent","child":"a-1","desc":"x | DEMO-1","project":"demo-app","tier":"full"}`
	n := &fakeNotifier{}
	s := Service{P: &fakeProjector{}, Now: func() time.Time { return now }, Notify: n}
	if _, err := s.Ingest(context.Background(), req(call)); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 1 || strings.Join(n.calls[0].runs, ",") != "s-1,a-1" {
		t.Errorf("runs: %+v", n.calls)
	}
}

// A SubagentStop with no agent_type (compaction) is a fork stop: it belongs
// to the main run, so the stream hears about no run of its own.
func TestIngestForkStopTouchesMainRunOnly(t *testing.T) {
	const fork = `{"v":1,"id":"0123456789abcdef0123456789abcdef","ts":"2026-12-17T11:00:00.5Z","event":"SubagentStop","session":"s-1","agent":"a-fork","project":"demo-app","tier":"full"}`
	n := &fakeNotifier{}
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }, Notify: n}
	if _, err := s.Ingest(context.Background(), req(fork)); err != nil {
		t.Fatal(err)
	}
	if e := f.got.Events[0]; e.Type != domain.EventForkStop || e.RunID() != "s-1" {
		t.Errorf("parsed type=%s run=%s", e.Type, e.RunID())
	}
	if len(n.calls) != 1 || strings.Join(n.calls[0].runs, ",") != "s-1" {
		t.Errorf("runs: %+v", n.calls)
	}
}

// A backfill batch is projected like a spool batch but never announced:
// historical runs must not flood the stream.
func TestIngestBackfillIsSilent(t *testing.T) {
	n := &fakeNotifier{}
	f := &fakeProjector{}
	s := Service{P: f, Now: func() time.Time { return now }, Notify: n}
	r := req(good)
	r.File = api.BackfillFile
	res, err := s.Ingest(context.Background(), r)
	if err != nil || res.Accepted != 1 || f.got.File != api.BackfillFile {
		t.Fatalf("%+v %v", res, err)
	}
	if len(n.calls) != 0 {
		t.Errorf("a backfill batch notified: %+v", n.calls)
	}
	if f.got.Labels {
		t.Error("a backfill's events are starts and ends, not labels")
	}
	r.File = api.LabelFile
	if _, err := s.Ingest(context.Background(), r); err != nil || !f.got.Labels || len(n.calls) != 0 {
		t.Errorf("a label batch: %+v, notified %+v, %v", f.got, n.calls, err)
	}
	r.File = "backfill-2.jsonl"
	if _, err := s.Ingest(context.Background(), r); !errors.Is(err, ErrInvalid) {
		t.Errorf("only the two backfill names are valid: %v", err)
	}
}

// An agent's TAB, NEL or C1 CSI in a description, mark, commit subject or
// handback dropped its whole event here; the edge now spaces them.
func TestIngestAcceptsEdgeTextWithControls(t *testing.T) {
	o := edge.Options{SpoolDir: t.TempDir(), Roots: []string{edge.FixtureRoot}, Policy: edge.FixturePolicy(), Host: "mac-1",
		Start: now, Now: func() time.Time { return now }}
	cwd := edge.FixtureRoot + "/" + edge.FixtureProject
	ctl := "Fix\tthe\u0085loop\u009b31m"
	for i, p := range []map[string]any{
		{"tool_name": "Agent", "tool_input": map[string]any{"description": ctl}},
		{"tool_name": "Bash", "tool_input": map[string]any{"command": "ultron mark '" + ctl + "' && true"}},
		{"tool_name": "Bash", "hook_event_name": "PostToolUse", "tool_input": map[string]any{"command": "git commit -qm x"},
			"tool_response": map[string]any{"stdout": "[main abc1234] " + ctl}},
		{"tool_name": "SubagentHandback", "tool_input": map[string]any{"message": ctl}},
	} {
		p["session_id"], p["cwd"], p["tool_use_id"] = "s-1", cwd, fmt.Sprintf("t%d", i)
		if p["hook_event_name"] == nil {
			p["hook_event_name"] = "PreToolUse"
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if wrote, err := edge.RunHook(bytes.NewReader(b), o); err != nil || !wrote {
			t.Fatalf("hook %d: wrote=%v err=%v", i, wrote, err)
		}
	}
	b, err := os.ReadFile(spool.Path(o.SpoolDir, now))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProjector{}
	res, err := Service{P: f, Now: func() time.Time { return now }}.Ingest(context.Background(), req(strings.Split(strings.TrimSpace(string(b)), "\n")...))
	if err != nil || len(res.Rejected) != 0 {
		t.Fatalf("err=%v rejected=%v", err, res.Rejected)
	}
	var got []string
	for _, e := range f.got.Events {
		for _, s := range []string{e.Desc, e.Subject, e.Handback} {
			if s != "" {
				got = append(got, s)
			}
		}
	}
	// Anchor: five events (the mark is its own), four texts, each spaced.
	if len(f.got.Events) != 5 || len(got) != 4 {
		t.Fatalf("events=%d texts=%q", len(f.got.Events), got)
	}
	for _, s := range got {
		if s != "Fix the loop 31m" {
			t.Errorf("text %q", s)
		}
	}
}
