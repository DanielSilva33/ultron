package ingest

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type fakeUsage struct {
	host string
	rows []domain.UsageRow
	dup  map[string]bool // message ids already stored
	gate int64           // > 0: every new row above it is a crossing
}

func (f *fakeUsage) ProjectUsage(_ context.Context, host, _ string, rows []domain.UsageRow) (domain.IngestResult, error) {
	f.host, f.rows = host, rows
	res := domain.IngestResult{}
	for _, r := range rows {
		if f.dup[r.MessageID] {
			res.Duplicate++
			continue
		}
		res.Accepted++
		res.NewIDs = append(res.NewIDs, r.MessageID)
		if f.gate > 0 && domain.CallCtx(r) > f.gate {
			res.Notices = append(res.Notices, domain.CtxNotice{MessageID: r.MessageID, Session: r.Session, Ctx: domain.CallCtx(r), Threshold: f.gate})
		}
	}
	return res, nil
}

type fakeCtxNotifier struct{ got [][]domain.CtxNotice }

func (n *fakeCtxNotifier) CtxNotices(ns []domain.CtxNotice) { n.got = append(n.got, ns) }

// TE-03a: crossings go to the feed, except from a backfill.
func TestIngestUsageForwardsCtxNotices(t *testing.T) {
	n := &fakeCtxNotifier{}
	s := Service{U: &fakeUsage{dup: map[string]bool{}, gate: 1}, Now: func() time.Time { return now }, CtxNotify: n}
	req := api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: []api.UsageRow{usageRow("msg_a")}}
	if _, err := s.IngestUsage(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 1 || len(n.got[0]) != 1 || n.got[0][0].MessageID != "msg_a" {
		t.Fatalf("live: %+v", n.got)
	}
	req.Rows, req.Backfill = []api.UsageRow{usageRow("msg_b")}, true
	if _, err := s.IngestUsage(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 1 {
		t.Errorf("backfill reached the feed: %+v", n.got)
	}
}

func TestIngestUsageNotifiesNewRowsOnce(t *testing.T) {
	n := &fakeNotifier{}
	f := &fakeUsage{dup: map[string]bool{"msg_old": true}}
	s := Service{U: f, Now: func() time.Time { return now }, Notify: n}
	other := usageRow("msg_other")
	other.Session = "other-session"
	rows := []api.UsageRow{usageRow("msg_old"), usageRow("msg_a"), usageRow("msg_b"), other}
	if _, err := s.IngestUsage(context.Background(), api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows}); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 1 || len(n.calls[0].runs) != 2 {
		t.Errorf("one id per run, new rows only: %+v", n.calls)
	}
	n.calls = nil
	f.dup["msg_a"], f.dup["msg_b"], f.dup["msg_other"] = true, true, true
	if _, err := s.IngestUsage(context.Background(), api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows}); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 0 {
		t.Errorf("a replayed batch notified: %+v", n.calls)
	}
}

func usageRow(id string) api.UsageRow {
	return api.UsageRow{MessageID: id, Model: "claude-opus-x", Session: "0b6c7e0e-1111-2222-3333-444455556666",
		TS: "2026-12-17T11:00:00.130Z", Input: 2, Output: 388, CacheCreation: 41688, CacheRead: 20735}
}

func TestIngestUsageRejectsBadRowsAndKeepsGoodOnes(t *testing.T) {
	f := &fakeUsage{}
	s := Service{U: f, Now: func() time.Time { return now }}
	mut := func(m func(*api.UsageRow)) api.UsageRow {
		r := usageRow("msg_bad")
		m(&r)
		return r
	}
	sub := usageRow("msg_sub")
	sub.Agent = "a7666ce084c46b221"
	sub.Harness, sub.Backend = "codex", "openai"
	rows := []api.UsageRow{
		usageRow("msg_ok"),
		mut(func(r *api.UsageRow) { r.MessageID = "" }),
		mut(func(r *api.UsageRow) { r.MessageID = "msg with space" }),
		mut(func(r *api.UsageRow) { r.Model = "<synthetic>" }),
		mut(func(r *api.UsageRow) { r.Session = "" }),
		mut(func(r *api.UsageRow) { r.Agent = "a/../b c" }),
		mut(func(r *api.UsageRow) { r.TS = "yesterday" }),
		mut(func(r *api.UsageRow) { r.TS = "2030-01-01T00:00:00Z" }),
		mut(func(r *api.UsageRow) { r.Output = -1 }),
		mut(func(r *api.UsageRow) { r.CacheRead = 1 << 50 }),
		mut(func(r *api.UsageRow) { r.Harness = "gemini-cli" }),
		mut(func(r *api.UsageRow) { r.Backend = "vllm" }),
		sub,
	}
	res, err := s.IngestUsage(context.Background(), api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejected) != len(rows)-2 || res.Accepted != 2 {
		t.Fatalf("res %+v", res)
	}
	if len(f.rows) != 2 || f.rows[0].MessageID != "msg_ok" || f.rows[1].Agent != sub.Agent ||
		f.rows[1].Harness != domain.HarnessCodex || f.rows[1].Backend != domain.BackendOpenAI || f.rows[0].Harness != "" || f.rows[0].Output != 388 ||
		!f.rows[0].TS.Equal(time.Date(2026, 12, 17, 11, 0, 0, 130e6, time.UTC)) {
		t.Fatalf("rows %+v", f.rows)
	}
}

func TestIngestUsageRefusesBadEnvelope(t *testing.T) {
	s := Service{U: &fakeUsage{}}
	for name, r := range map[string]api.UsageRequest{
		"host":      {Host: "bad host", HostKind: "mac"},
		"host_kind": {Host: "mac-1", HostKind: "phone"},
		"many rows": {Host: "mac-1", HostKind: "mac", Rows: make([]api.UsageRow, api.MaxUsageRows+1)},
	} {
		if _, err := s.IngestUsage(context.Background(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

func TestIngestUsageBackfillIsSilent(t *testing.T) {
	n := &fakeNotifier{}
	s := Service{U: &fakeUsage{dup: map[string]bool{}}, Now: func() time.Time { return now }, Notify: n}
	req := api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: []api.UsageRow{usageRow("msg_a")}, Backfill: true}
	if res, err := s.IngestUsage(context.Background(), req); err != nil || res.Accepted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(n.calls) != 0 {
		t.Errorf("backfilled usage notified: %+v", n.calls)
	}
}

// A ctx the brain cannot store is dropped, never the row: its tokens land
// and ctx stays NULL for a later re-ship.
func TestIngestUsageValidatesCtx(t *testing.T) {
	f := &fakeUsage{}
	var logs strings.Builder
	s := Service{U: f, Now: func() time.Time { return now }, Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	with := func(id string, c *api.UsageCtx) api.UsageRow {
		r := usageRow(id)
		r.Ctx = c
		return r
	}
	rows := []api.UsageRow{
		with("msg_chain", &api.UsageCtx{Method: "chain", System: 10, Assistant: 5}),
		with("msg_none", &api.UsageCtx{Method: "none"}),
		with("msg_plain", nil),
		with("msg_method", &api.UsageCtx{Method: "delta", System: 1}),
		with("msg_neg", &api.UsageCtx{Method: "chain", Tools: -1}),
		with("msg_big", &api.UsageCtx{Method: "chain", Brief: 1 << 31}),
		with("msg_nonecounts", &api.UsageCtx{Method: "none", Lessons: 3}),
	}
	res, err := s.IngestUsage(context.Background(), api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows})
	if err != nil || res.Accepted != 7 || len(res.Rejected) != 0 || len(f.rows) != 7 {
		t.Fatalf("res %+v err %v", res, err)
	}
	for _, r := range f.rows[3:] {
		if r.Ctx != nil || r.CacheRead == 0 && r.Input == 0 {
			t.Fatalf("%s kept ctx %+v or lost tokens", r.MessageID, r.Ctx)
		}
	}
	if !strings.Contains(logs.String(), `"msg":"usage_ctx_dropped","host":"mac-1","count":4`) {
		t.Fatalf("logs %s", logs.String())
	}
	if c := f.rows[0].Ctx; c == nil || c.Method != domain.CtxChain || c.N[domain.CtxSystem] != 10 || c.N[domain.CtxAssistant] != 5 || c.Sum() != 15 {
		t.Fatalf("chain ctx %+v", c)
	}
	if f.rows[1].Ctx == nil || f.rows[1].Ctx.Method != domain.CtxNone || f.rows[2].Ctx != nil {
		t.Fatalf("none/plain %+v %+v", f.rows[1].Ctx, f.rows[2].Ctx)
	}
}

// TE-01b: a bad share drops the ctx and a bad version drops the version,
// never the row.
func TestIngestUsageValidatesProvenance(t *testing.T) {
	f := &fakeUsage{}
	s := Service{U: f, Now: func() time.Time { return now }}
	pm := func(n int64) *int64 { return &n }
	with := func(id, version string, c *api.UsageCtx) api.UsageRow {
		r := usageRow(id)
		r.HarnessVersion, r.Ctx = version, c
		return r
	}
	rows := []api.UsageRow{
		with("msg_ok", "2.1.345", &api.UsageCtx{Method: "chain", System: 1, ResolvedPM: pm(512)}),
		with("msg_old_edge", "", &api.UsageCtx{Method: "chain", System: 1}),
		with("msg_pm_big", "2.1.345", &api.UsageCtx{Method: "chain", System: 1, ResolvedPM: pm(1001)}),
		with("msg_pm_neg", "2.1.345", &api.UsageCtx{Method: "chain", System: 1, ResolvedPM: pm(-1)}),
		with("msg_pm_wide", "2.1.345", &api.UsageCtx{Method: "chain", System: 1, ResolvedPM: pm(66036)}), // 500 as an int16
		with("msg_pm_none", "2.1.345", &api.UsageCtx{Method: "none", ResolvedPM: pm(100)}),
		with("msg_bad_version", "2.1.345; drop", &api.UsageCtx{Method: "chain", System: 1, ResolvedPM: pm(900)}),
		with("msg_long_version", strings.Repeat("1", 33), nil),
	}
	res, err := s.IngestUsage(context.Background(), api.UsageRequest{Host: "mac-1", HostKind: "mac", Rows: rows})
	if err != nil || res.Accepted != len(rows) || len(f.rows) != len(rows) {
		t.Fatalf("res %+v err %v", res, err)
	}
	got := map[string]domain.UsageRow{}
	for _, r := range f.rows {
		got[r.MessageID] = r
	}
	if r := got["msg_ok"]; r.HarnessVersion != "2.1.345" || r.Ctx == nil || r.Ctx.ResolvedPM == nil || *r.Ctx.ResolvedPM != 512 {
		t.Fatalf("ok row %+v %+v", r, r.Ctx)
	}
	if r := got["msg_old_edge"]; r.HarnessVersion != "" || r.Ctx == nil || r.Ctx.ResolvedPM != nil {
		t.Fatalf("old edge row %+v %+v", r, r.Ctx)
	}
	for _, id := range []string{"msg_pm_big", "msg_pm_neg", "msg_pm_wide", "msg_pm_none"} {
		if r := got[id]; r.Ctx != nil || r.HarnessVersion != "2.1.345" || r.CacheRead == 0 {
			t.Fatalf("%s kept a bad share: %+v %+v", id, r, r.Ctx)
		}
	}
	for _, id := range []string{"msg_bad_version", "msg_long_version"} {
		if r := got[id]; r.HarnessVersion != "" || r.CacheRead == 0 {
			t.Fatalf("%s kept a bad version: %+v", id, r)
		}
	}
	if c := got["msg_bad_version"].Ctx; c == nil || c.ResolvedPM == nil || *c.ResolvedPM != 900 {
		t.Fatalf("a bad version dropped the ctx: %+v", c)
	}
}

// TE-01f: a TTL split out of bounds or over the cache writes is dropped,
// never the row.
func TestParseUsageCacheSplit(t *testing.T) {
	maxTS := time.Now().Add(time.Hour)
	base := api.UsageRow{MessageID: "m1", Model: "claude-opus-x", Session: "s1", TS: "2026-12-18T10:00:00Z", CacheCreation: 10}
	for _, tc := range []struct {
		in   *api.CacheSplit
		want *domain.CacheSplit
	}{
		{nil, nil},
		{&api.CacheSplit{W5m: 4, W1h: 6}, &domain.CacheSplit{W5m: 4, W1h: 6}},
		{&api.CacheSplit{W5m: -1, W1h: 6}, nil},
		{&api.CacheSplit{W1h: 2e12}, nil},
		{&api.CacheSplit{W5m: 3, W1h: 6}, &domain.CacheSplit{W5m: 3, W1h: 6}}, // short of the writes: kept
		{&api.CacheSplit{W5m: 5, W1h: 6}, nil},                                // over the 10 written
	} {
		r := base
		r.CacheSplit = tc.in
		got, err := parseUsage(r, maxTS)
		if err != nil || (got.CacheSplit == nil) != (tc.want == nil) || tc.want != nil && *got.CacheSplit != *tc.want {
			t.Errorf("%+v: got %+v %v", tc.in, got.CacheSplit, err)
		}
	}
}
