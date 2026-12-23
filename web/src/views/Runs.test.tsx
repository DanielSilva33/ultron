// @vitest-environment happy-dom
import { act } from "react";
import { afterEach, describe, expect, it } from "vitest";
import type { UltronAdapter } from "../api/adapter";
import { createMockAdapter } from "../api/mock";
import type { AgentRun, RunPage } from "../api/types";
import { run } from "../test/fixtures";
import { render, unmount } from "../test/render";
import { Runs } from "./Runs";

afterEach(unmount);

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const live = (id: string, over: Partial<AgentRun> = {}) => run(id, { started_at: ago(200), last_seen: ago(0), ...over });
const ended = (id: string, min: number, over: Partial<AgentRun> = {}) => run(id, { status: "done", started_at: ago(min + 10), last_seen: ago(min), ended_at: ago(min), ...over });
const adapter = (listRuns: UltronAdapter["listRuns"]): UltronAdapter => ({ ...createMockAdapter(), listRuns: (f, s) => (f?.live ? Promise.resolve({ runs: [], next: null }) : listRuns(f, s)), subscribe: () => () => {} });
const show = (page: RunPage) => render(adapter(() => Promise.resolve(page)), <Runs />);
const ids = (h: HTMLElement) => [...h.querySelectorAll("tr[data-run]")].map((r) => r.getAttribute("data-run"));
const click = (h: HTMLElement, name: RegExp) => act(async () => [...h.querySelectorAll("button")].find((b) => name.test(b.textContent ?? ""))?.click());

const ROWS = [
  ended("new", 5, { agent: "reviewer" }),
  live("alive", { agent: "builder" }),
  ended("broken", 30, { status: "failed", agent: "builder" }),
  ended("quiet", 6, { tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0 } }),
  ended("old", 60 * 30, { agent: "reviewer" }),
];

describe("Runs", () => {
  it("puts live runs on top, then the newest, for the last 24 hours", async () => {
    expect(ids(await show({ runs: ROWS, next: null }))).toEqual(["alive", "new", "broken"]);
  });
  it("filters by status and counts each one", async () => {
    const h = await show({ runs: ROWS, next: null });
    await click(h, /^Failed 1$/);
    expect(ids(h)).toEqual(["broken"]);
  });
  it("hides runs that did nothing until asked", async () => {
    const h = await show({ runs: ROWS, next: null });
    expect(h.textContent).toContain("1 runs that did nothing are hidden");
    await click(h, /^Show$/);
    expect(ids(h)).toContain("quiet");
  });
  it("names work outside every project in words, and still asks the brain for _other", async () => {
    const asked: (string | undefined)[] = [];
    const h = await render(adapter((f) => { asked.push(f?.project); return Promise.resolve({ runs: [live("o", { project_slug: "_other" })], next: null }); }), <Runs />);
    expect([...h.querySelectorAll('[data-run="o"] td')].map((c) => c.textContent)).toContain("Outside projects");
    await click(h, /^Project/);
    const options = [...h.querySelectorAll<HTMLElement>('[role="option"]')];
    expect(options.map((o) => o.textContent)).toEqual(["All", "demo-app", "demo-bot", "demo-hud", "demo-idea", "notes", "sandbox", "Outside projects"]);
    await act(async () => options.at(-1)?.click());
    expect(asked.at(-1)).toBe("_other");
    await act(async () => h.querySelector<HTMLButtonElement>('[data-run="o"] .run-open')?.click());
    expect(h.querySelector('dialog a[href="#/projects/_other"]')?.textContent).toBe("Outside projects");
    expect(h.textContent).not.toContain("_other");
  });
  it("shows no money", async () => {
    expect((await show({ runs: ROWS, next: null })).textContent).not.toContain("$");
  });
  it("says loading, a failure and an empty list", async () => {
    const h = await render(adapter(() => new Promise(() => {})), <Runs />);
    expect(h.querySelector('[role="status"]')?.textContent).toBe("Loading…");
    unmount();
    const f = await render(adapter(() => Promise.reject(new Error("brain down"))), <Runs />);
    expect(f.querySelector('[role="alert"]')?.textContent).toBe("brain down");
    unmount();
    expect((await show({ runs: [], next: "c1" })).textContent).toContain("No run matches these filters in loaded runs.");
  });
  it("opens a run, and closing the dialog removes it", async () => {
    const h = await show({ runs: ROWS, next: null });
    await act(async () => h.querySelector<HTMLButtonElement>('[data-run="broken"] .run-open')?.click());
    const d = h.querySelector("dialog");
    expect(d?.open).toBe(true);
    expect(d?.querySelector(".run-end")?.textContent).toBe("Ended with an error.");
    await act(async () => d?.close());
    expect(h.querySelector("dialog")).toBeNull();
  });
});
