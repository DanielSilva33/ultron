import { describe, expect, it } from "vitest";
import { formatDuration, formatModel, formatPct, formatRelative, formatTokens, meterLevel } from "./format";

describe("format", () => {
  it("renders null and NaN as an em dash, never null or NaN", () => {
    const outs = [
      formatTokens(null), formatDuration(null), formatPct(null),
      formatModel(null), formatRelative(null, 0),
    ];
    expect(new Set(outs)).toEqual(new Set(["—"]));
  });
  it("tokens", () => {
    expect(formatTokens(0)).toBe("0");
    expect(formatTokens(999)).toBe("999");
    expect(formatTokens(1000)).toBe("1k");
    expect(formatTokens(12_400)).toBe("12.4k");
    expect(formatTokens(3_200_000)).toBe("3.2M");
    expect(formatTokens(456_000_000)).toBe("456M");
    expect(formatTokens(1.5e9)).toBe("1.5B");
    expect(formatTokens(-1)).toBe("—");
    expect(formatTokens(Number.NaN)).toBe("—");
  });
  it("usd", () => {
  });
  it("pct clamps", () => {
    expect(formatPct(0.424)).toBe("42%");
    expect(formatPct(1.3)).toBe("100%");
    expect(formatPct(-0.2)).toBe("0%");
  });
  it("duration", () => {
    expect(formatDuration(45_000)).toBe("45s");
    expect(formatDuration(723_000)).toBe("12m 03s");
    expect(formatDuration(4 * 3_600_000 + 7 * 60_000)).toBe("4h 07m");
    expect(formatDuration(2 * 86_400_000 + 3_600_000)).toBe("2d 01h");
    expect(formatDuration(-5)).toBe("0s");
  });
  it("relative", () => {
    const now = Date.parse("2026-12-17T10:00:00Z");
    expect(formatRelative("2026-12-17T09:59:58Z", now)).toBe("now");
    expect(formatRelative("2026-12-17T09:59:18Z", now)).toBe("42s ago");
    expect(formatRelative("2026-12-17T09:55:00Z", now)).toBe("5m ago");
    expect(formatRelative("2026-12-17T07:00:00Z", now)).toBe("3h ago");
    expect(formatRelative("2026-12-15T10:00:00Z", now)).toBe("2d ago");
  });
  it("model", () => {
    expect(formatModel("claude-opus-5-5")).toBe("opus 5.5");
    expect(formatModel("claude-sonnet-5")).toBe("sonnet 5");
    expect(formatModel("gpt-x")).toBe("gpt-x");
  });
  it("meter level: warm from 80%", () => {
    expect(meterLevel(0.79)).toBe("nominal");
    expect(meterLevel(0.8)).toBe("elevated");
    expect(meterLevel(0.9)).toBe("critical");
  });
});
