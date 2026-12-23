import { describe, expect, it } from "vitest";
import { item } from "../test/items";
import { COLUMNS, dayTime, descendants, epicOf, matches, okClass, okLive, okWords, openDeps, progress, queueCmp } from "./cards";

const epic = item("APP-E", { kind: "epic" });
const sub = item("APP-S", { parent: "APP-E" });
const all = [
  epic,
  sub,
  item("APP-1", { parent: "APP-E", state: "done" }),
  item("APP-2", { parent: "APP-S", state: "running" }),
  item("APP-3", { state: "ready", deps: ["APP-1", "APP-2", "APP-404"] }),
];
const byId = new Map(all.map((t) => [t.id, t]));

describe("cards", () => {
  it("has six columns, in the order work moves", () => {
    expect(COLUMNS.map((c) => c.id)).toEqual(["backlog", "ready", "running", "review", "blocked", "done"]);
  });

  it("finds a card's epic at any depth and survives a parent loop", () => {
    expect(epicOf(byId.get("APP-2")!, byId)?.id).toBe("APP-E");
    expect(epicOf(byId.get("APP-3")!, byId)).toBeNull();
    const a = item("L-1", { parent: "L-2" });
    const b = item("L-2", { parent: "L-1" });
    expect(epicOf(a, new Map([[a.id, a], [b.id, b]]))).toBeNull();
  });

  it("counts an epic's work below it, and prefers the brain's count", () => {
    expect(descendants(all, "APP-E").map((t) => t.id).sort()).toEqual(["APP-1", "APP-2", "APP-S"]);
    expect(progress(all, epic)).toEqual({ done: 1, total: 3 });
    expect(progress(all, item("APP-E", { kind: "epic", progress: { done: 4, total: 9 } }))).toEqual({ done: 4, total: 9 });
  });

  it("matches every word of the query against id and title", () => {
    const t = item("OPS-38", { title: "Host allowlist" });
    expect(matches(t, "")).toBe(true);
    expect(matches(t, "ops-38")).toBe(true);
    expect(matches(t, "allowlist HOST ops")).toBe(true);
    expect(matches(t, "allowlist cookie")).toBe(false);
  });

  it("lists what a card waits for, loaded or not, without dropped or done items", () => {
    expect(openDeps(byId.get("APP-3")!, byId)).toEqual([{ id: "APP-2", blocked: false }]);
    const t = item("APP-9", { state: "ready", deps: ["OPS-7", "GONE-1", "APP-1"], waiting_on: ["GONE-1", "OPS-7"], dropped_deps: ["GONE-1"] });
    expect(openDeps(t, byId)).toEqual([{ id: "OPS-7", blocked: false }]);
  });

  it("orders a queue by priority, then board order, then age", () => {
    const q = [
      item("Q-1", { priority: 2, order: 0 }),
      item("Q-2", { priority: 0, order: 5 }),
      item("Q-3", { priority: 2, order: 0, created_at: "2026-12-01T00:00:00Z" }),
      item("Q-4", { priority: 0, order: 1 }),
    ];
    expect(q.sort(queueCmp).map((t) => t.id)).toEqual(["Q-4", "Q-2", "Q-1", "Q-3"]);
  });
});

describe("your ok", () => {
  const now = new Date(2026, 11, 22, 12, 0).getTime();
  const at = (day: number, h: number, m: number) => new Date(2026, 11, day, h, m);
  const ok = (state: string, until: Date | null, kind = "task") => okWords(item("A-1", { state, kind, lane_until: until?.toISOString() ?? null }), now);
  it("says until when it holds, and that it ended, by the clock it is given", () => {
    expect(ok("ready", at(24, 14, 30))).toBe("Your ok until Thu 14:30");
    expect(ok("running", at(22, 11, 59))).toBe("Your ok ended Tue 11:59");
    const t = item("A-1", { state: "ready", lane_until: at(22, 12, 0).toISOString() });
    expect([okLive(t, now - 1), okLive(t, now)]).toEqual([true, false]); // the end itself is over, as in the brain
    expect([okClass(t, now - 1), okClass(t, now)]).toEqual(["status-line approved", "status-line quiet"]);
  });
  it("adds the date when the weekday alone could mean two days", () => {
    expect(dayTime(at(28, 11, 0).getTime(), now)).toBe("Mon 11:00");
    expect(dayTime(at(29, 14, 30).getTime(), now)).toBe("Tue 29 Dec 14:30");
    expect(dayTime(at(15, 14, 30).getTime(), now)).toBe("Tue 15 Dec 14:30");
  });
  it("says there is none only on a task a session could take", () => {
    expect(["proposed", "backlog", "ready", "running", "review", "blocked", "done"].map((s) => ok(s, null))).toEqual([null, null, "No ok from you yet", null, null, null, null]);
    expect(ok("ready", null, "epic")).toBeNull();
    expect([ok("proposed", at(24, 1, 0)), ok("watching", at(24, 1, 0)), ok("done", at(24, 1, 0))]).toEqual([null, null, null]);
  });
});
