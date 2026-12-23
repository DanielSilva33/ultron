import { describe, expect, it } from "vitest";
import { run } from "../test/fixtures";
import { matchesRun, overlayRuns, runsEmptyText } from "./runs";


describe("runs", () => {
  it("matches on every filter field, q case-insensitive", () => {
    const r = run("r1");
    expect(matchesRun(r, {})).toBe(true);
    expect(matchesRun(r, { q: "app-50" })).toBe(true);
    expect(matchesRun(r, { q: "hud" })).toBe(false);
    expect(matchesRun(r, { project: "demo-hud" })).toBe(false);
    expect(matchesRun(r, { status: "done" })).toBe(false);
    expect(matchesRun(run("m", { model: null }), { q: "opus" })).toBe(false);
  });
  it("live filter: running or idle, open, seen inside the window", () => {
    const fresh = new Date().toISOString();
    expect(matchesRun(run("a", { status: "idle", last_seen: fresh }), { live: true })).toBe(true);
    expect(matchesRun(run("b", { last_seen: "2020-01-01T00:00:00Z" }), { live: true })).toBe(false);
    expect(matchesRun(run("c", { status: "done", ended_at: fresh, last_seen: fresh }), { live: true })).toBe(false);
  });
  it("overlay: live values win, finished runs leave a running filter, new runs join", () => {
    const fetched = [run("a"), run("b")];
    const live = [run("a", { status: "done" }), run("b", { cost_usd: 9 }), run("c", { started_at: "2026-12-17T11:00:00Z" }), run("old", { started_at: "2026-12-16T00:00:00Z" })];
    const out = overlayRuns(fetched, live, { status: "running" });
    expect(out.map((r) => r.id)).toEqual(["c", "b"]);
    expect(out[1]?.cost_usd).toBe(9);
  });
});

describe("runsEmptyText", () => {
  it("scopes a miss to the loaded runs while older pages remain", () => {
    expect(runsEmptyText(true)).toBe("No run matches these filters in loaded runs.");
    expect(runsEmptyText(false)).toBe("No run matches these filters.");
  });
});
