// @vitest-environment happy-dom
import { afterEach, describe, expect, it } from "vitest";
import type { UltronAdapter } from "../api/adapter";
import type { Item } from "../api/board";
import { createMockAdapter } from "../api/mock";
import type { AgentRun } from "../api/types";
import { run } from "../test/fixtures";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { Overview } from "./Overview";

afterEach(unmount);

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const never = new Promise<never>(() => {});
interface Data { live?: AgentRun[]; failed?: AgentRun[]; killed?: AgentRun[]; items?: Item[] }
const adapter = (d: Data = {}, over: Partial<UltronAdapter> = {}): UltronAdapter => ({
  ...createMockAdapter(),
  listRuns: (f) => Promise.resolve({ runs: f?.live ? (d.live ?? []) : f?.status === "failed" ? (d.failed ?? []) : f?.status === "killed" ? (d.killed ?? []) : [], next: null }),
  getLimits: () => Promise.resolve({ meters: [] }),
  getBoard: () => Promise.resolve({ items: d.items ?? [], cut: [] }),
  subscribe: () => () => {},
  ...over,
});
const block = (el: HTMLElement, title: string) => [...el.querySelectorAll(".home-block")].find((b) => b.querySelector("h2")?.textContent === title);
const codes = (el: HTMLElement, title: string) => [...(block(el, title)?.querySelectorAll(".home-code") ?? [])].map((x) => x.textContent);
const text = (el: HTMLElement, title: string) => block(el, title)?.querySelector(".empty")?.textContent;

describe("Home", () => {
  it("asks its questions in order", async () => {
    const el = await render(adapter({ items: [item("A-1", { state: "ready" })] }), <Overview />);
    expect([...el.querySelectorAll("h2")].map((h) => h.textContent)).toEqual(["Running now", "Waits on you", "Up next", "Limits", "Broke in the last 24 hours"]);
  });

  it("says so when a block is empty", async () => {
    const el = await render(adapter({ items: [item("A-1")] }), <Overview />);
    expect(["Running now", "Waits on you", "Up next", "Broke in the last 24 hours"].map((t) => text(el, t))).toEqual([
      "No agent is running.", "Nothing waits on you.", "The queue is empty.", "Nothing broke.",
    ]);
    expect(block(el, "Limits")?.textContent).toContain("5-hour limitNo sample");
  });

  it("lists running agents with their item and project", async () => {
    const el = await render(adapter({ live: [run("a", { agent: "backend-dev", item: "APP-7", started_at: ago(20), last_seen: ago(0) }), run("m", { status: "idle", item: "M-1", started_at: ago(30), last_seen: ago(0) })] }), <Overview />);
    expect(codes(el, "Running now")).toEqual(["APP-7", "M-1"]);
    expect(block(el, "Running now")?.textContent).toContain("20 min");
    expect(el.querySelector("header p")?.textContent).toBe("1 running · 0 waiting on you");
  });

  it("names work outside every project in words", async () => {
    const el = await render(adapter({ live: [run("o", { project_slug: "_other", started_at: ago(20), last_seen: ago(0) })] }), <Overview />);
    expect(block(el, "Running now")?.textContent).toContain("Outside projects · ");
  });

  it("puts only what a person can move under Waits on you, questions first", async () => {
    const items = [
      item("P-1", { state: "proposed" }),
      item("R-1", { state: "review" }),
      item("B-1", { state: "blocked", block: { kind: "approval", reason: "Needs a yes", count: 1 } }),
      item("B-2", { state: "blocked", block: { kind: "dependency", reason: "waits for R-1", count: 1 } }),
      item("B-3", { state: "blocked", block: { kind: "transient", reason: "retries", count: 1 } }),
      item("Q-1", { state: "running", questions: [{ seq: 1, text: "Which port?", at: ago(1) }] }),
      item("L-1", { state: "landing" }),
    ];
    const el = await render(adapter({ items }), <Overview />);
    expect(codes(el, "Waits on you")).toEqual(["Q-1", "B-1", "R-1", "P-1"]);
    expect(block(el, "Waits on you")?.textContent).toContain("Which port?");
  });

  it("shows a question whole and links to its answer; the other rows stay one line", async () => {
    const long = `Which port? ${"word ".repeat(90)}end`;
    const items = [item("Q-1", { state: "blocked", block: { kind: "needs_input", reason: long, count: 1 }, questions: [{ seq: 1, text: long, at: ago(1) }] }), item("R-1", { state: "review" })];
    const b = block(await render(adapter({ items }), <Overview />), "Waits on you")!;
    expect([...b.querySelectorAll(".home-note.whole")].map((e) => e.textContent)).toEqual([long]);
    expect([...b.querySelectorAll("li a")].map((e) => e.getAttribute("href"))).toEqual(["#/kanban/demo-app/Q-1", "#/kanban/demo-app"]);
  });

  it("orders the queue and leaves out what waits for another item", async () => {
    const items = [item("N-2", { state: "ready", priority: 2 }), item("N-1", { state: "ready", priority: 0 }), item("N-3", { state: "ready", priority: 0, waiting_on: ["N-2"] })];
    expect(codes(await render(adapter({ items }), <Overview />), "Up next")).toEqual(["N-1", "N-2"]);
  });

  it("leaves Up next out when the brain reports no queue", async () => {
    const el = await render(adapter({ items: [item("V-1", { state: undefined, column: "blocked" })] }), <Overview />);
    expect(block(el, "Up next")).toBeUndefined();
    expect(codes(el, "Waits on you")).toEqual(["V-1"]);
  });

  it("lists what broke in the last day and nothing older", async () => {
    const failed = [run("old", { status: "failed", item: "OLD-1", ended_at: ago(1500) }), run("new", { status: "failed", item: "NEW-1", ended_at: ago(60) })];
    const el = await render(adapter({ failed }), <Overview />);
    expect(codes(el, "Broke in the last 24 hours")).toEqual(["NEW-1"]);
    expect(block(el, "Broke in the last 24 hours")?.textContent).toContain("1 h ago");
  });

  it("lists a killed run the snapshot does not hold", async () => {
    const el = await render(adapter({ killed: [run("k", { status: "killed", item: "K-1", ended_at: ago(30) })] }), <Overview />);
    expect(codes(el, "Broke in the last 24 hours")).toEqual(["K-1"]);
  });

  it("caps a long block and links to the rest", async () => {
    const el = await render(adapter({ items: Array.from({ length: 9 }, (_, i) => item(`R-${i}`, { state: "review" })) }), <Overview />);
    expect(codes(el, "Waits on you")).toHaveLength(6);
    expect(block(el, "Waits on you")?.querySelector(".home-more")?.textContent).toBe("See all 9");
  });

  it("shows loading, never an empty answer, while a source is pending", async () => {
    const base = adapter();
    const el = await render({ ...base, getBoard: () => never, listRuns: (f, s) => (f?.status ? never : base.listRuns(f, s)) }, <Overview />);
    expect([text(el, "Waits on you"), text(el, "Broke in the last 24 hours")]).toEqual(["Loading…", "Loading…"]);
  });

  it("names a source that failed and keeps the other blocks", async () => {
    const base = adapter();
    const down = () => Promise.reject(new Error("db down"));
    const el = await render({ ...base, getBoard: down, listRuns: (f, s) => (f?.status ? down() : base.listRuns(f, s)) }, <Overview />);
    expect(text(el, "Waits on you")).toBe("Could not read the board: db down");
    expect(text(el, "Broke in the last 24 hours")).toBe("Could not read the runs: db down");
    expect(text(el, "Running now")).toBe("No agent is running.");
  });

  it("offers a retry when the brain is unreachable", async () => {
    const el = await render(adapter({}, { getLimits: () => Promise.reject(new Error("refused")) }), <Overview />);
    expect(el.querySelector('[role="alert"]')?.textContent).toContain("refused");
    expect(el.querySelector('[role="alert"] button')?.textContent).toBe("Try again");
  });
});
