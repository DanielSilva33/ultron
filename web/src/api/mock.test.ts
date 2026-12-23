import { afterEach, describe, expect, it, vi } from "vitest";
import { openDeps } from "../board/cards";
import { costOf, createMockAdapter, filterRuns, totalTokens } from "./mock";
import type { StreamEvent } from "./types";

const NOW = Date.parse("2026-12-17T15:00:00Z");
const clock = () => NOW;

describe("mock adapter", () => {
  afterEach(() => vi.useRealTimers());

  it("is deterministic per seed", async () => {
    const a = await createMockAdapter({ now: clock }).listRuns();
    const b = await createMockAdapter({ now: clock }).listRuns();
    expect(a).toEqual(b);
    const c = await createMockAdapter({ now: clock, seed: 1 }).listRuns();
    expect(c).not.toEqual(a);
  });

  it("has placeholder items, live runs and coherent totals", async () => {
    const m = createMockAdapter({ now: clock });
    const [{ runs }, projects, { items: board }] = await Promise.all([m.listRuns({ limit: 200 }), m.listProjects(), m.getBoard("all")]);
    expect(board.map((b) => b.id)).toEqual(expect.arrayContaining(["APP-50", "APP-93", "HUD-00"]));
    const live = runs.filter((r) => r.ended_at === null);
    expect(live.some((r) => r.status === "idle" && r.kind === "main")).toBe(true);
    expect(live.length).toBeGreaterThanOrEqual(4);
    expect(projects.reduce((s, p) => s + p.live_agents, 0)).toBe(live.length);
    for (const r of runs) expect(r.cost_usd).toBeCloseTo(costOf(r.model ?? "", r.tokens), 4);
    // As the brain says it: an item's newest run, and the tokens of all of them.
    const every = [...runs, ...(await m.listRuns({ limit: 200, cursor: "200" })).runs];
    const ran = board.filter((b) => b.runId);
    expect(ran.length).toBeGreaterThan(4);
    for (const b of ran) {
      const mine = every.filter((r) => r.item === b.id);
      expect([b.id, b.agent, b.runId, b.tokens]).toEqual([b.id, mine[0]?.agent, mine[0]?.id, mine.reduce((s, r) => s + totalTokens(r.tokens), 0)]);
    }
    expect(board.filter((b) => !b.runId).every((b) => b.agent === null && b.tokens === null)).toBe(true);
    expect(await m.getRun(ran[0]!.runId!)).toMatchObject({ item: ran[0]!.id });
    await expect(m.getRun("nope")).rejects.toThrow("no such resource");
  });

  it("filters runs and sorts newest first", async () => {
    const { runs } = await createMockAdapter({ now: clock }).listRuns({ limit: 200 });
    const f = filterRuns(runs, { project: "demo-app", status: "done", q: "app-", limit: 200 }).runs;
    expect(f.length).toBeGreaterThan(0);
    expect(f.every((r) => r.project_slug === "demo-app" && r.status === "done" && r.item?.startsWith("APP-"))).toBe(true);
    for (let i = 1; i < f.length; i++) expect(Date.parse(f[i - 1]!.started_at)).toBeGreaterThanOrEqual(Date.parse(f[i]!.started_at));
    expect(filterRuns(runs, { limit: 3 }).runs).toHaveLength(3);
  });

  it("pages by cursor like the brain, without overlap", async () => {
    const m = createMockAdapter({ now: clock });
    const p1 = await m.listRuns({ limit: 10 });
    expect(p1.runs).toHaveLength(10);
    expect(p1.next).not.toBeNull();
    const p2 = await m.listRuns({ limit: 10, cursor: p1.next ?? "" });
    expect(p2.runs.map((r) => r.id).filter((id) => p1.runs.some((r) => r.id === id))).toEqual([]);
    expect((await m.listRuns()).runs).toHaveLength(50);
  });

  it("returns copies, 404s unknown projects", async () => {
    const m = createMockAdapter({ now: clock });
    const [r1] = (await m.listRuns({ limit: 1 })).runs;
    r1!.agent = "tampered";
    const [r2] = (await m.listRuns({ limit: 1 })).runs;
    expect(r2!.agent).not.toBe("tampered");
    await expect(m.getProject("nope")).rejects.toMatchObject({ status: 404, code: "not_found" });
    const d = await m.getProject("demo-app");
    expect(d.tool_runs.some((t) => t.cmd_head === null && t.exit_code === null)).toBe(true);
    expect(d.sessions.length).toBeGreaterThan(0);
  });

  it("the queue and the cards agree on what waits", async () => {
    const { items } = await createMockAdapter({ now: clock }).getBoard("all");
    const byId = new Map(items.map((t) => [t.id, t]));
    const waits = items.filter((t) => t.waitingOn.length > 0);
    expect(waits.map((t) => t.id)).toContain("OPS-38");
    for (const t of items) expect(openDeps(t, byId).map((d) => d.id), t.id).toEqual(t.waitingOn);
  });

  it("ticks: progress grows tokens monotonically; stops on close", async () => {
    vi.useFakeTimers();
    const m = createMockAdapter({ now: clock, tickMs: 100 });
    const events: StreamEvent[] = [];
    const close = m.subscribe((e) => events.push(e));
    vi.advanceTimersByTime(1_000);
    close();
    const n = events.length;
    vi.advanceTimersByTime(1_000);
    expect(events.length).toBe(n);
    const progress = events.filter((e) => e.type === "run.progress");
    expect(progress.length).toBeGreaterThan(0);
    const byRun = new Map<string, number>();
    for (const e of progress) {
      const t = totalTokens(e.tokens);
      expect(t).toBeGreaterThanOrEqual(byRun.get(e.run_id) ?? 0);
      byRun.set(e.run_id, t);
    }
  });
});
