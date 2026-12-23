import { describe, expect, it } from "vitest";
import { OFFLINE_AFTER_MS, brainReachable, markRetrying, nextRetryingSince, retryingSinceOf } from "./persona";

describe("brain reachability", () => {
  // Fake clock: each stream state arrives at a chosen time.
  const feed = (steps: [number, "retrying" | "open" | "busy" | "connecting"][]) =>
    steps.reduce<number | null>((since, [t, s]) => nextRetryingSince(since, s, t), null);

  it("goes offline only after retrying has lasted 10 s without a break", () => {
    const since = feed([[0, "retrying"], [4_000, "retrying"]]);
    expect(since).toBe(0);
    expect(brainReachable("ready", "retrying", since, OFFLINE_AFTER_MS - 1)).toBe(true);
    expect(brainReachable("ready", "retrying", since, OFFLINE_AFTER_MS)).toBe(false);
  });

  it("a reopen resets the clock; connecting does not", () => {
    expect(feed([[0, "retrying"], [6_000, "open"], [8_000, "retrying"]])).toBe(8_000);
    expect(feed([[0, "retrying"], [3_000, "connecting"], [5_000, "retrying"]])).toBe(0);
  });

  it("a 503 stream cap never counts as offline", () => {
    const since = feed([[0, "retrying"], [1_000, "busy"], [2_000, "busy"]]);
    expect(since).toBeNull();
    expect(brainReachable("ready", "busy", since, 60_000)).toBe(true);
  });

  it("a closed stream or a load error is offline at once", () => {
    expect(brainReachable("ready", "closed", null, 0)).toBe(false);
    expect(brainReachable("error", "open", null, 0)).toBe(false);
  });
});

describe("retrying clock per sync run", () => {
  it("a retry or an adapter swap starts the clock over", () => {
    const [first, second] = [{}, {}];
    const mark = markRetrying({ epoch: null, since: null }, first, "retrying", 1_000);
    expect(retryingSinceOf(mark, first)).toBe(1_000);
    expect(markRetrying(mark, first, "retrying", 9_000).since).toBe(1_000);
    // The new run has reported nothing yet: the old clock must not read as offline.
    expect(retryingSinceOf(mark, second)).toBeNull();
    expect(brainReachable("loading", "retrying", retryingSinceOf(mark, second), 1_000 + OFFLINE_AFTER_MS)).toBe(true);
    expect(markRetrying(mark, second, "retrying", 20_000)).toEqual({ epoch: second, since: 20_000 });
  });
});
