import { describe, expect, it } from "vitest";
import type { StreamEvent } from "../api/types";
import { run } from "../test/fixtures";
import { applyEvent, applySnapshot, isLive, mergeRuns, type LiveState } from "./live";

const empty: LiveState = { runs: [], limits: null };
const tok = (n: number) => ({ input: n, output: n, cache_read: n, cache_write: n });

describe("applyEvent", () => {
  it("start → progress (idle, last_seen) → finish", () => {
    let s = applyEvent(empty, { type: "run.started", at: "t1", run: run("r1") });
    expect(s.runs).toHaveLength(1);
    s = applyEvent(s, { type: "run.progress", at: "t2", run_id: "r1", status: "idle", tokens: tok(9), cost_usd: null, tool_calls: 4, tool_denied: 1, last_seen: "2026-12-17T10:05:00Z" });
    expect(s.runs[0]).toMatchObject({ status: "idle", cost_usd: null, tool_calls: 4, tool_denied: 1, last_seen: "2026-12-17T10:05:00Z" });
    s = applyEvent(s, { type: "run.finished", at: "t3", run_id: "r1", status: "limit_hit", ended_at: "t3" });
    expect(s.runs[0]?.status).toBe("limit_hit");
  });
  it("is idempotent on replays and ignores unknown runs", () => {
    const s1 = applyEvent(empty, { type: "run.started", at: "t", run: run("r1") });
    expect(applyEvent(s1, { type: "run.started", at: "t", run: run("r1") })).toBe(s1);
    expect(applyEvent(s1, { type: "run.finished", at: "t", run_id: "zz", status: "done", ended_at: "t" })).toBe(s1);
    expect(applyEvent(s1, { type: "run.progress", at: "t", run_id: "zz", status: "running", tokens: tok(1), cost_usd: null, tool_calls: 0, tool_denied: 0, last_seen: "t" })).toBe(s1);
  });
  it("a brain restart re-announces a run: row refreshed, never two", () => {
    const s1 = applyEvent(empty, { type: "run.started", at: "t", run: run("r1") });
    const s2 = applyEvent(s1, { type: "run.started", at: "t2", run: run("r1", { last_seen: "2026-12-17T10:09:00Z", tool_calls: 7 }) });
    expect(s2.runs).toHaveLength(1);
    expect(s2.runs[0]?.tool_calls).toBe(7);
  });
  it("leaves state unchanged on an unknown frame type", () => {
    const s1 = applyEvent(empty, { type: "run.started", at: "t", run: run("r1") });
    const odd = { type: "session.renamed", at: "t", whatever: 1 } as unknown as StreamEvent;
    expect(applyEvent(s1, odd)).toBe(s1);
  });
});

describe("snapshots", () => {
  const now = Date.parse("2026-12-17T10:10:00Z");
  it("isLive: running or idle, open, inside 30 min", () => {
    expect(isLive(run("a", { status: "idle" }), now)).toBe(true);
    expect(isLive(run("a", { last_seen: "2026-12-17T09:00:00Z" }), now)).toBe(false);
    expect(isLive(run("a", { status: "done", ended_at: "t" }), now)).toBe(false);
  });
  it("snapshot wins unless the stream saw the run later; live stream-only runs stay", () => {
    const state: LiveState = {
      runs: [run("a", { last_seen: "2026-12-17T10:08:00Z", tool_calls: 5 }), run("b", { tool_calls: 1 }), run("c", { last_seen: "2026-12-17T10:09:00Z" }), run("gone", { last_seen: "2026-12-17T09:00:00Z" })],
      limits: null,
    };
    const snap = [run("a", { last_seen: "2026-12-17T10:01:00Z", tool_calls: 2 }), run("b", { last_seen: "2026-12-17T10:02:00Z", tool_calls: 3 })];
    const out = applySnapshot(state, snap, { meters: [] }, now);
    expect(out.runs.map((r) => [r.id, r.tool_calls])).toEqual([["c", 0], ["a", 5], ["b", 3]]);
    expect(out.limits?.meters).toEqual([]);
  });
  it("a finish survives a snapshot fetched before it (reload in flight)", () => {
    const limits = { meters: [] };
    const before = run("r1", { last_seen: "2026-12-17T10:00:00Z" });
    for (const endedAt of ["2026-12-17T10:05:00Z", "2026-12-17T10:00:00Z"]) {
      let s = applyEvent({ runs: [before], limits: null }, { type: "run.finished", at: endedAt, run_id: "r1", status: "done", ended_at: endedAt });
      s = applySnapshot(s, [before], limits, now);
      expect(s.runs[0], endedAt).toMatchObject({ status: "done", ended_at: endedAt });
      expect(isLive(s.runs[0]!, now)).toBe(false);
    }
  });
  it("mergeRuns keeps one row per id, live first", () => {
    expect(mergeRuns([run("a")], [run("b"), run("a")]).map((r) => r.id)).toEqual(["a", "b"]);
  });
});
