import { afterEach, describe, expect, it, vi } from "vitest";
import type { Limits } from "../api/types";
import { FIVE_HOUR, PLAN_METER, SEVEN_DAY, meterGauges, meterWindow, nextReset, scheduleReset, resetWords, spanWords, windowLabel, windowName } from "./limits";

const at = "2026-12-18T01:10:00Z";
const NOW = Date.parse(at);
const limits: Limits = {
  meters: [
    { id: "anthropic-plan", sampled_at: at, windows: [
      { minutes: FIVE_HOUR, utilization: null, resets_at: "2026-12-18T01:00:00Z", sampled_at: at },
      { minutes: SEVEN_DAY, utilization: 81.5, resets_at: null, sampled_at: at },
    ] },
    { id: "openai-plan", sampled_at: at, windows: [{ minutes: SEVEN_DAY, utilization: 130, resets_at: at, sampled_at: at }] },
  ],
};

describe("meterWindow", () => {
  it("reads a window as a ratio", () => {
    expect(meterWindow(limits, SEVEN_DAY, NOW)).toEqual({ utilization: 0.815, resets_at: null });
    expect(meterWindow(limits, SEVEN_DAY, NOW - 1, "openai-plan")?.utilization).toBe(1.3);
  });
  it("treats a stale or absent window as no sample", () => {
    expect(meterWindow(limits, FIVE_HOUR, NOW)).toBeNull();
    expect(meterWindow(limits, FIVE_HOUR, NOW, "openai-plan")).toBeNull();
    expect(meterWindow({ meters: [] }, SEVEN_DAY, NOW)).toBeNull();
    expect(meterWindow(null, SEVEN_DAY, NOW)).toBeNull();
  });
  it("nulls a window once its reset has passed, and keeps one without a reset", () => {
    const l: Limits = { meters: [{ id: "anthropic-plan", sampled_at: at, windows: [
      { minutes: FIVE_HOUR, utilization: 50, resets_at: "2026-12-18T02:00:00Z", sampled_at: at },
      { minutes: SEVEN_DAY, utilization: 60, resets_at: null, sampled_at: at },
    ] }] };
    const reset = Date.parse("2026-12-18T02:00:00Z");
    expect(meterWindow(l, FIVE_HOUR, reset - 1)?.utilization).toBe(0.5);
    expect(meterWindow(l, FIVE_HOUR, reset + 1)).toBeNull();
    expect(meterWindow(l, SEVEN_DAY, reset + 1e12)?.utilization).toBe(0.6);
  });
});

describe("windowLabel", () => {
  it("names the window in its largest whole unit", () => {
    expect(windowLabel(FIVE_HOUR)).toBe("5h");
    expect(windowLabel(SEVEN_DAY)).toBe("7d");
    expect(windowLabel(1440)).toBe("1d");
    expect(windowLabel(120)).toBe("2h");
    expect(windowLabel(90)).toBe("90m");
    expect(windowLabel(0)).toBe("0m");
  });
});

describe("meterGauges", () => {
  it("renders every meter, one gauge per window present", () => {
    const g = meterGauges(limits, NOW - 1);
    expect(g.map((m) => [m.id, m.windows.map((w) => w.label)])).toEqual([["anthropic-plan", ["5h", "7d"]], ["openai-plan", ["7d"]]]);
    expect(g[1]!.windows[0]!.reading?.utilization).toBe(1.3);
  });
  it("marks a stale window with no reading", () => {
    const [plan] = meterGauges(limits, NOW);
    expect(plan!.windows[0]).toMatchObject({ label: "5h", reading: null, stale: true });
    expect(plan!.windows[1]!.reading?.utilization).toBe(0.815);
    expect(meterGauges(limits, NOW + 1)[1]!.windows[0]).toMatchObject({ reading: null, stale: true }); // past its reset in the browser
  });
  it("sorts windows by minutes and shows unsampled plan windows when there are no meters", () => {
    const l: Limits = { meters: [{ id: "x", sampled_at: at, windows: [
      { minutes: SEVEN_DAY, utilization: 1, resets_at: null, sampled_at: at },
      { minutes: 90, utilization: 2, resets_at: null, sampled_at: at },
    ] }] };
    expect(meterGauges(l, NOW)[0]!.windows.map((w) => w.label)).toEqual(["90m", "7d"]);
    for (const empty of [null, { meters: [] }]) {
      expect(meterGauges(empty, NOW)).toEqual([{ id: PLAN_METER, sampled_at: null, windows: [
        { minutes: FIVE_HOUR, label: "5h", sampled_at: null, reading: null, stale: false },
        { minutes: SEVEN_DAY, label: "7d", sampled_at: null, reading: null, stale: false },
      ] }]);
    }
  });
});

describe("plain words", () => {
  const MIN = 60_000;
  it("says a span in its two largest units", () => {
    expect([30_000, 14 * MIN, 134 * MIN, 120 * MIN, 1440 * MIN + 185 * MIN].map(spanWords)).toEqual(["under a minute", "14 min", "2 h 14 min", "2 h", "1 d 3 h"]);
  });
  it("says when a window resets, with the weekday only past a day", () => {
    const at = (ms: number) => new Date(Date.UTC(2026, 11, 22, 12) + ms).toISOString();
    const now = Date.UTC(2026, 11, 22, 12);
    expect(resetWords(at(134 * MIN), now)).toMatch(/^Resets in 2 h 14 min, at \d\d:\d\d$/);
    expect(resetWords(at(2 * 1440 * MIN), now)).toMatch(/^Resets in 2 d, [A-Z][a-z]{2} \d\d:\d\d$/);
    expect(resetWords(null, now)).toBe("Reset time unknown");
  });
  it("names a window by its length", () => {
    expect([300, 10080, 90].map(windowName)).toEqual(["5-hour", "7-day", "90-minute"]);
  });
});

describe("reset scheduling", () => {
  afterEach(() => vi.useRealTimers());
  const l: Limits = { meters: [
    { id: "anthropic-plan", sampled_at: at, windows: [
      { minutes: FIVE_HOUR, utilization: 1, resets_at: "2026-12-18T03:00:00Z", sampled_at: at },
      { minutes: SEVEN_DAY, utilization: 1, resets_at: "2026-12-20T00:00:00Z", sampled_at: at },
    ] },
    { id: "openai-plan", sampled_at: at, windows: [
      { minutes: SEVEN_DAY, utilization: 1, resets_at: "2026-12-18T02:00:00Z", sampled_at: at },
      { minutes: FIVE_HOUR, utilization: 1, resets_at: "2026-12-18T00:00:00Z", sampled_at: at }, // already past
    ] },
  ] };

  it("finds the earliest future reset", () => {
    expect(nextReset(l, NOW)).toBe(Date.parse("2026-12-18T02:00:00Z"));
    expect(nextReset({ meters: [] }, NOW)).toBeNull();
    expect(nextReset(null, NOW)).toBeNull();
  });
  it("fires one timer just after that reset, and cancels", () => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    const fire = vi.fn();
    scheduleReset(l, NOW, fire);
    expect(vi.getTimerCount()).toBe(1);
    vi.advanceTimersByTime(3_000_000 - 1);
    expect(fire).not.toHaveBeenCalled();
    vi.advanceTimersByTime(2);
    expect(fire).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);

    const cancel = scheduleReset(l, NOW, fire);
    cancel();
    expect(vi.getTimerCount()).toBe(0);
    expect(scheduleReset({ meters: [] }, NOW, fire)).toBeTypeOf("function");
    expect(vi.getTimerCount()).toBe(0);
  });
});
