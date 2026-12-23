// @vitest-environment happy-dom
import { afterEach, expect, it } from "vitest";
import type { Limits } from "../api/types";
import { createMockAdapter } from "../api/mock";
import { FIVE_HOUR, SEVEN_DAY, meterGauge } from "../lib/limits";
import { render, unmount } from "../test/render";
import { LimitBar } from "./LimitBar";

afterEach(unmount);

const NOW = Date.parse("2026-12-20T12:00:00Z");
const DAYS_AGO = "2026-12-18T12:00:00Z";
const limits = (resets_at: string | null, utilization: number | null = 40, sampled_at = DAYS_AGO): Limits => ({
  meters: [{ id: "anthropic-plan", sampled_at, windows: [{ minutes: SEVEN_DAY, utilization, resets_at, sampled_at }] }],
});
const words = async (l: Limits | null, minutes: number, compact: boolean) => {
  const h = await render({ ...createMockAdapter(), subscribe: () => () => {} }, <LimitBar minutes={minutes} gauge={meterGauge(l, minutes, NOW)} now={NOW} compact={compact} />);
  const out = [".limit-used", ".limit-reset"].map((s) => h.querySelector(s)?.textContent);
  unmount();
  return out;
};

it("gives the age of a sample two days old, in the sidebar too", async () => {
  for (const compact of [false, true]) {
    const [used, note] = await words(limits("2026-12-21T12:00:00Z"), SEVEN_DAY, compact);
    expect(used).toBe("40% used");
    expect(note).toMatch(/^Resets in 1 d, .* · sampled 2 d ago$/);
  }
});

it("keeps quiet about a fresh sample", async () => {
  const at = (min: number) => words(limits("2026-12-20T14:00:00Z", 40, new Date(NOW - min * 60_000).toISOString()), SEVEN_DAY, false);
  expect((await at(9))[1]).toMatch(/^Resets in 2 h, at \d\d:\d\d$/);
  expect((await at(10))[1]).toMatch(/ · sampled 10 min ago$/);
});

it("tells a window past its reset, no sample and no answer apart", async () => {
  const reset = limits("2026-12-20T11:00:00Z");
  expect(await words(reset, SEVEN_DAY, false)).toEqual(["Reset, no new sample", "sampled 2 d ago"]);
  expect(await words(limits("2026-12-20T11:00:00Z", null), SEVEN_DAY, false)).toEqual(["Reset, no new sample", "sampled 2 d ago"]); // as the brain sends it
  expect(await words(reset, FIVE_HOUR, false)).toEqual(["No sample", undefined]);
  expect(await words(null, FIVE_HOUR, false)).toEqual(["Not known yet", undefined]);
});

it("draws the reading as a named bar: 0% is a reading, and 99.6% rounds up to full", async () => {
  const bar = async (utilization: number, minutes: number) => {
    const sample = new Date(NOW).toISOString();
    const l: Limits = { meters: [{ id: "anthropic-plan", sampled_at: sample, windows: [{ minutes, utilization, resets_at: "2026-12-20T14:00:00Z", sampled_at: sample }] }] };
    const h = await render({ ...createMockAdapter(), subscribe: () => () => {} }, <LimitBar minutes={minutes} gauge={meterGauge(l, minutes, NOW)} now={NOW} />);
    const p = h.querySelector("progress");
    const out = [h.querySelector(".limit-used")?.textContent, p?.getAttribute("value"), p?.getAttribute("max"), p?.getAttribute("aria-label"), h.querySelector(".limit")?.getAttribute("data-level")];
    unmount();
    return out;
  };
  expect(await bar(0, FIVE_HOUR)).toEqual(["0% used", "0", "100", "5-hour limit, used", "nominal"]);
  expect(await bar(99.6, SEVEN_DAY)).toEqual(["100% used", "100", "100", "7-day limit, used", "critical"]);
});
