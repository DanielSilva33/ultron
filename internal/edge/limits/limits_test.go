package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

var mtime = time.Date(2026, 12, 18, 1, 10, 0, 0, time.UTC)

func TestEveryShapeHasAParser(t *testing.T) {
	for _, s := range domain.LimitShapes {
		if parsers[s] == nil {
			t.Errorf("shape %s has no parser", s)
		}
	}
	if len(parsers) != len(domain.LimitShapes) {
		t.Errorf("parsers %d, shapes %d", len(parsers), len(domain.LimitShapes))
	}
}

func TestParse(t *testing.T) {
	updated := time.Date(2026, 12, 18, 1, 9, 30, 0, time.UTC)
	full := []api.LimitWindowIn{
		{Minutes: 300, Utilization: 42, ResetsAt: "2026-12-18T03:00:00Z"},
		{Minutes: 10080, Utilization: 81.5, ResetsAt: "2026-12-20T00:00:00Z"},
	}
	cases := []struct {
		name, shape, file string
		at                time.Time
		want              []api.LimitWindowIn
	}{
		{"pixel full", domain.ShapePixel,
			`{"claude":{"fiveHour":{"usedPercentage":42,"resetsAt":1797562800},"sevenDay":{"usedPercentage":81.5,"resetsAt":1797724800},"updatedAt":1797556170000},"other":1}`,
			updated, full},
		{"pixel updatedAt after the file's mtime", domain.ShapePixel,
			`{"claude":{"fiveHour":{"usedPercentage":42,"resetsAt":1797562800},"updatedAt":1797556999000}}`, mtime, full[:1]},
		{"pixel absurd updatedAt", domain.ShapePixel,
			`{"claude":{"fiveHour":{"usedPercentage":42,"resetsAt":1797562800},"updatedAt":9e18}}`, mtime, full[:1]},
		{"pixel updatedAt in 1970", domain.ShapePixel,
			`{"claude":{"fiveHour":{"usedPercentage":42,"resetsAt":1797562800},"updatedAt":5}}`, mtime, full[:1]},
		{"pixel seven_day only, no updatedAt", domain.ShapePixel,
			`{"claude":{"sevenDay":{"usedPercentage":81.5,"resetsAt":1797724800}}}`, mtime, full[1:]},
		{"statusline full", domain.ShapeClaudeStatusline,
			`{"session_id":"x","model":{"id":"m"},"rate_limits":{"five_hour":{"used_percentage":42,"resets_at":1797562800},"seven_day":{"used_percentage":81.5,"resets_at":1797724800}}}`,
			mtime, full},
		// Observed right at a 5 h reset: seven_day only. One sample, not zero.
		{"statusline seven_day only", domain.ShapeClaudeStatusline,
			`{"rate_limits":{"seven_day":{"used_percentage":81.5,"resets_at":1797724800}}}`, mtime, full[1:]},
		{"statusline five_hour null", domain.ShapeClaudeStatusline,
			`{"rate_limits":{"five_hour":null,"seven_day":{"used_percentage":81.5,"resets_at":1797724800}}}`, mtime, full[1:]},
		{"statusline empty", domain.ShapeClaudeStatusline, `{"model":{"id":"m"}}`, mtime, []api.LimitWindowIn{}},
		{"pixel empty object", domain.ShapePixel, `{}`, mtime, []api.LimitWindowIn{}},
		{"negative drops that window", domain.ShapeClaudeStatusline,
			`{"rate_limits":{"five_hour":{"used_percentage":-1,"resets_at":1797562800},"seven_day":{"used_percentage":81.5,"resets_at":1797724800}}}`,
			mtime, full[1:]},
		{"string utilization drops that window", domain.ShapePixel,
			`{"claude":{"fiveHour":{"usedPercentage":"NaN","resetsAt":1797562800},"sevenDay":{"usedPercentage":81.5,"resetsAt":1797724800}}}`,
			mtime, full[1:]},
		{"above 100 kept, no reset time", domain.ShapeClaudeStatusline,
			`{"rate_limits":{"five_hour":{"used_percentage":130}}}`, mtime, []api.LimitWindowIn{{Minutes: 300, Utilization: 130}}},
		{"unknown window key ignored", domain.ShapeClaudeStatusline,
			`{"rate_limits":{"seven_day_opus":{"used_percentage":5,"resets_at":1797724800},"seven_day":{"used_percentage":81.5,"resets_at":1797724800}}}`,
			mtime, full[1:]},
	}
	for _, c := range cases {
		r, err := Parse(c.shape, []byte(c.file), mtime)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !r.SampledAt.Equal(c.at) || !slices.Equal(r.Windows, c.want) {
			t.Errorf("%s:\n got %v %+v\nwant %v %+v", c.name, r.SampledAt, r.Windows, c.at, c.want)
		}
	}
}

func TestParseMalformed(t *testing.T) {
	for _, f := range []string{``, `not json`, `[1,2]`, `{"rate_limits":[]}`, `{"rate_limits":{"five_hour":{"used_percentage":NaN}}}`} {
		if _, err := Parse(domain.ShapeClaudeStatusline, []byte(f), mtime); err == nil {
			t.Errorf("statusline %q parsed", f)
		}
	}
	if _, err := Parse(domain.ShapePixel, []byte(`{"claude":"x"}`), mtime); err == nil {
		t.Error("pixel with a string claude parsed")
	}
	if _, err := Parse("codex", []byte(`{}`), mtime); err == nil {
		t.Error("unknown shape parsed")
	}
}

type fakeSender struct {
	reqs []api.LimitsRequest
	err  error
}

func (f *fakeSender) SendLimits(_ context.Context, r api.LimitsRequest) (api.LimitsResponse, error) {
	if f.err != nil {
		return api.LimitsResponse{}, f.err
	}
	f.reqs = append(f.reqs, r)
	return api.LimitsResponse{Accepted: len(r.Windows)}, nil
}

func TestReaderShipsOnIdentityChangeOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "statusline.json")
	write := func(s string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	snd := &fakeSender{}
	clock := mtime
	r := &Reader{Sources: []Source{
		{Path: path, Shape: domain.ShapeClaudeStatusline, Meter: domain.MeterAnthropicPlan},
		{Path: filepath.Join(dir, "absent.json"), Shape: domain.ShapePixel, Meter: domain.MeterAnthropicPlan},
	}, Client: snd, Log: slog.New(slog.NewJSONHandler(&logs, nil)), Now: func() time.Time { return clock }}
	ctx := context.Background()

	full := `{"workspace":{"current_dir":"/Users/alice/code/demo-app"},"rate_limits":{"five_hour":{"used_percentage":42,"resets_at":1797562800},"seven_day":{"used_percentage":81,"resets_at":1797724800}}}`
	write(full, mtime)
	for range 3 {
		if err := r.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(snd.reqs) != 1 {
		t.Fatalf("unchanged file shipped %d times", len(snd.reqs))
	}
	b, _ := json.Marshal(snd.reqs[0])
	if strings.Contains(string(b), "alice") || strings.Contains(string(b), dir) {
		t.Errorf("payload carries a path: %s", b)
	}
	if want := `{"meter":"anthropic-plan","sampled_at":"2026-12-18T01:10:00Z","windows":[{"minutes":300,"utilization":42,"resets_at":"2026-12-18T03:00:00Z"},{"minutes":10080,"utilization":81,"resets_at":"2026-12-20T00:00:00Z"}]}`; string(b) != want {
		t.Errorf("payload\n got %s\nwant %s", b, want)
	}

	// Same values, new mtime, inside the heartbeat: nothing leaves the host.
	write(full, mtime.Add(time.Minute))
	clock = mtime.Add(time.Minute)
	_ = r.Sweep(ctx)
	if len(snd.reqs) != 1 {
		t.Fatalf("equal values inside the heartbeat shipped: %+v", snd.reqs[1:])
	}
	// Past the heartbeat the same values ship again: the brain sees it is alive.
	write(full, mtime.Add(heartbeat+time.Minute))
	clock = mtime.Add(heartbeat + time.Minute)
	_ = r.Sweep(ctx)
	if len(snd.reqs) != 2 || snd.reqs[1].SampledAt != "2026-12-18T01:21:00Z" || len(snd.reqs[1].Windows) != 2 {
		t.Fatalf("heartbeat: %+v", snd.reqs)
	}
	// A changed window ships at once, alone: the other one is unchanged.
	write(strings.Replace(full, `"used_percentage":42`, `"used_percentage":43`, 1), mtime.Add(heartbeat+2*time.Minute))
	clock = mtime.Add(heartbeat + 2*time.Minute)
	_ = r.Sweep(ctx)
	if len(snd.reqs) != 3 || len(snd.reqs[2].Windows) != 1 || snd.reqs[2].Windows[0].Minutes != 300 || snd.reqs[2].Windows[0].Utilization != 43 {
		t.Fatalf("changed window: %+v", snd.reqs)
	}

	// A failed ship is retried next sweep, not marked done.
	write(`{"rate_limits":{"seven_day":{"used_percentage":82,"resets_at":1797724800}}}`, mtime.Add(heartbeat+3*time.Minute))
	clock = mtime.Add(heartbeat + 3*time.Minute)
	snd.err = errors.New("brain down")
	if err := r.Sweep(ctx); err == nil {
		t.Fatal("ship error swallowed")
	}
	snd.err = nil
	_ = r.Sweep(ctx) // still inside the source's backoff
	if len(snd.reqs) != 3 {
		t.Fatalf("retried inside the backoff: %+v", snd.reqs[3:])
	}
	clock = clock.Add(r.MaxBackoff + time.Minute)
	_ = r.Sweep(ctx)
	if len(snd.reqs) != 4 || len(snd.reqs[3].Windows) != 1 || snd.reqs[3].Windows[0].Minutes != 10080 {
		t.Fatalf("retry after failure: %+v", snd.reqs)
	}

	// Malformed: logged once per identity, nothing shipped.
	write(`{"rate_limits":`, mtime.Add(heartbeat+4*time.Minute))
	for range 3 {
		_ = r.Sweep(ctx)
	}
	if len(snd.reqs) != 4 || strings.Count(logs.String(), "limits_source_malformed") != 1 {
		t.Errorf("malformed: %d sent, log %s", len(snd.reqs), logs.String())
	}
	if strings.Contains(logs.String(), dir) {
		t.Errorf("log carries the source path: %s", logs.String())
	}
	write(`{"rate_limits":{}}`, mtime.Add(heartbeat+5*time.Minute))
	_ = r.Sweep(ctx)
	if len(snd.reqs) != 4 {
		t.Errorf("an empty reading shipped: %+v", snd.reqs[4:])
	}
}

func TestReaderReadsOnlyOnIdentityChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte(`{"rate_limits":{"five_hour":{"used_percentage":1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	r := &Reader{Sources: []Source{{Path: path, Shape: domain.ShapeClaudeStatusline, Meter: domain.MeterAnthropicPlan}},
		Client: &fakeSender{}, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))}
	r.readFile = func(p string) ([]byte, error) { reads++; return readCapped(p) }
	for range 5 {
		_ = r.Sweep(context.Background())
	}
	if reads != 1 {
		t.Fatalf("read %d times for one identity", reads)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	_ = r.Sweep(context.Background())
	if reads != 2 {
		t.Fatalf("a new identity read %d times in total", reads)
	}
}

type statusSender struct {
	status map[string]int // meter -> brain status; absent means accepted
	calls  map[string]int
}

func (s *statusSender) SendLimits(_ context.Context, r api.LimitsRequest) (api.LimitsResponse, error) {
	s.calls[r.Meter]++
	if st := s.status[r.Meter]; st != 0 {
		return api.LimitsResponse{}, &brainclient.StatusError{Status: st}
	}
	return api.LimitsResponse{}, nil
}

func TestReaderBrainRefusalAndBackoffPerSource(t *testing.T) {
	dir := t.TempDir()
	file := `{"rate_limits":{"five_hour":{"used_percentage":1}}}`
	var srcs []Source
	for _, m := range []domain.Meter{domain.MeterAnthropicPlan, domain.MeterOpenAIPlan} {
		p := filepath.Join(dir, string(m)+".json")
		if err := os.WriteFile(p, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		srcs = append(srcs, Source{Path: p, Shape: domain.ShapeClaudeStatusline, Meter: m})
	}
	var logs bytes.Buffer
	clock := mtime
	snd := &statusSender{status: map[string]int{}, calls: map[string]int{}}
	r := &Reader{Sources: srcs, Client: snd, Log: slog.New(slog.NewJSONHandler(&logs, nil)), Now: func() time.Time { return clock }}
	sweep := func() { _ = r.Sweep(context.Background()) }
	a, o := string(domain.MeterAnthropicPlan), string(domain.MeterOpenAIPlan)

	// A 400 is final for these bytes: logged once, never retried.
	snd.status[a] = 400
	for range 3 {
		sweep()
		clock = clock.Add(time.Minute)
	}
	if snd.calls[a] != 1 || strings.Count(logs.String(), "limits_ship_refused") != 1 {
		t.Errorf("400: %d calls, log %s", snd.calls[a], logs.String())
	}
	if snd.calls[o] != 1 {
		t.Errorf("the other source shipped %d times", snd.calls[o])
	}

	// A 429 is not final, and one source's backoff leaves the other alone.
	for _, p := range []string{srcs[0].Path, srcs[1].Path} {
		if err := os.WriteFile(p, []byte(`{"rate_limits":{"five_hour":{"used_percentage":2}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, clock, clock); err != nil {
			t.Fatal(err)
		}
	}
	snd.status[a] = 429
	before := snd.calls[a]
	sweep() // fails: backs off
	sweep() // inside the backoff
	if snd.calls[a] != before+1 || snd.calls[o] != 2 {
		t.Errorf("429: %d calls (was %d), other source %d", snd.calls[a], before, snd.calls[o])
	}
	snd.status[a] = 0
	clock = clock.Add(2 * time.Minute)
	sweep()
	if snd.calls[a] != before+2 {
		t.Errorf("a 429 was not retried after the backoff: %d", snd.calls[a])
	}
}
