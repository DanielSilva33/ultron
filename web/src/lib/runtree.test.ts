import { describe, expect, it } from "vitest";
import { run, T0 } from "../test/fixtures";
import { bucketOf, chipCounts, inRange, isNoise, matchesChip } from "./runtree";

const NOW = Date.parse(T0) + 60_000;
const ended = (over = {}) => ({ status: "done", ended_at: T0, ...over });
const ZERO = { input: 0, output: 0, cache_read: 0, cache_write: 0 };

describe("buckets and chips", () => {
  it("live beats the stored status; limit hits and stale runs count as failed", () => {
    expect(bucketOf(run("a"), NOW)).toBe("live");
    expect(bucketOf(run("b", ended()), NOW)).toBe("done");
    expect(bucketOf(run("c", ended({ status: "killed" })), NOW)).toBe("killed");
    expect(bucketOf(run("d", ended({ status: "limit_hit" })), NOW)).toBe("failed");
    expect(bucketOf(run("e"), NOW + 31 * 60_000)).toBe("failed");
  });

  it("counts denied across buckets", () => {
    const rows = [run("a", { tool_denied: 2 }), run("b", ended({ tool_denied: 1 })), run("c", ended({ status: "killed" }))];
    expect(chipCounts(rows, NOW)).toEqual({ live: 1, done: 1, killed: 1, failed: 0, denied: 2 });
    expect(rows.filter((r) => matchesChip(r, "denied", NOW)).map((r) => r.id)).toEqual(["a", "b"]);
    expect(rows.filter((r) => matchesChip(r, "killed", NOW)).map((r) => r.id)).toEqual(["c"]);
  });
});

describe("inRange", () => {
  const old = run("old", ended({ ended_at: "2026-12-15T10:00:00Z" }));
  it("keeps live runs whatever their age, finished runs by their end", () => {
    expect(inRange(run("l", { started_at: "2026-12-01T00:00:00Z" }), "24h", NOW)).toBe(true);
    expect(inRange(old, "24h", NOW)).toBe(false);
    expect(inRange(old, "7d", NOW)).toBe(true);
    expect(inRange(run("x", ended({ ended_at: "2026-11-01T00:00:00Z" })), "all", NOW)).toBe(true);
  });
});

describe("isNoise", () => {
  it("flags an untyped killed subagent and a finished zero-token run", () => {
    expect(isNoise(run("a", ended({ agent: "subagent", status: "killed" })), NOW)).toBe(true);
    expect(isNoise(run("b", ended({ tokens: ZERO })), NOW)).toBe(true);
  });

  it("keeps typed kills, denials, token-bearing runs and anything live", () => {
    expect(isNoise(run("a", ended({ status: "killed" })), NOW)).toBe(false);
    expect(isNoise(run("b", ended({ tokens: ZERO, tool_denied: 1 })), NOW)).toBe(false);
    expect(isNoise(run("c", ended()), NOW)).toBe(false);
    expect(isNoise(run("d", { tokens: ZERO }), NOW)).toBe(false);
    expect(isNoise(run("e", ended({ agent: "subagent", kind: "main", status: "killed" })), NOW)).toBe(false);
  });

  it("never hides a failed or limit-hit run, even with no tokens", () => {
    expect(isNoise(run("f", ended({ status: "failed", tokens: ZERO })), NOW)).toBe(false);
    expect(isNoise(run("g", ended({ status: "limit_hit", tokens: ZERO })), NOW)).toBe(false);
  });
});
