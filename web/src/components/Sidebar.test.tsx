// @vitest-environment happy-dom
import { act } from "react";
import { afterEach, describe, expect, it } from "vitest";
import type { UltronAdapter } from "../api/adapter";
import { createMockAdapter } from "../api/mock";
import type { Limits } from "../api/types";
import { run } from "../test/fixtures";
import { render, unmount } from "../test/render";
import { Sidebar } from "./Sidebar";

afterEach(unmount);

const soon = (min: number) => new Date(Date.now() + min * 60_000 + 5_000).toISOString();
const now = () => new Date().toISOString();
const limits = (five: number | null): Limits => ({
  meters: [{ id: "anthropic-plan", sampled_at: now(), windows: [
    { minutes: 300, utilization: five, resets_at: soon(134), sampled_at: now() },
    { minutes: 10080, utilization: 40, resets_at: soon(3000), sampled_at: now() },
  ] }],
});
const adapter = (over: Partial<UltronAdapter> = {}): UltronAdapter => ({
  ...createMockAdapter(),
  listRuns: () => Promise.resolve({ runs: [run("a", { project_slug: "demo-app", started_at: now(), last_seen: now() })], next: null }),
  getLimits: () => Promise.resolve(limits(62)),
  subscribe: (_e, onState) => { onState?.("open"); return () => {}; },
  ...over,
});
const text = (el: Element | null | undefined) => el?.textContent ?? "";

describe("Sidebar", () => {
  it("marks the current page and counts live agents per project", async () => {
    const el = await render(adapter(), <Sidebar route={{ name: "project", slug: "demo-app" }} mock={false} />);
    const current = [...el.querySelectorAll('[aria-current="page"]')];
    expect(current.map((a) => a.getAttribute("href"))).toEqual(["#/projects/demo-app"]);
    expect(text(current[0]?.querySelector(".side-count"))).toBe("1");
    expect(text(el.querySelector(".side-page"))).toBe("demo-app");
  });

  it("names work outside every project in words, last, and only while it runs", async () => {
    const names = (el: HTMLElement) => [...el.querySelectorAll(".side-projects .side-item span:not(.side-count)")].map(text);
    const [p] = await createMockAdapter({ latencyMs: 0 }).listProjects();
    const listProjects = () => Promise.resolve(["_other", "demo-app", "demo-idea"].map((slug) => ({ ...p!, slug })));
    const other = run("o", { project_slug: "_other", started_at: now(), last_seen: now() });
    const el = await render(adapter({ listProjects, listRuns: () => Promise.resolve({ runs: [other], next: null }) }), <Sidebar route={{ name: "project", slug: "_other" }} mock={false} />);
    expect(names(el)).toEqual(["demo-app", "demo-idea", "Outside projects"]);
    expect(el.querySelector('.side-projects [aria-current="page"]')?.getAttribute("href")).toBe("#/projects/_other");
    expect(text(el.querySelector(".side-page"))).toBe("Outside projects");
    unmount();
    const ended = { ...other, status: "done", ended_at: now() };
    expect(names(await render(adapter({ listProjects, listRuns: () => Promise.resolve({ runs: [ended], next: null }) }), <Sidebar route={{ name: "runs" }} mock={false} />))).toEqual(["demo-app", "demo-idea"]);
  });

  it("says how much of each limit is used and when it resets", async () => {
    const el = await render(adapter(), <Sidebar route={{ name: "overview" }} mock={false} />);
    const [five, seven] = [...el.querySelectorAll(".limit")];
    expect(text(five)).toMatch(/^5-hour limit62% usedResets in 2 h 14 min, at \d\d:\d\d$/);
    expect(five?.querySelector("progress")?.getAttribute("value")).toBe("62");
    expect(text(seven)).toMatch(/^7-day limit40% usedResets in 2 d 2 h, /);
  });

  it("never reads a missing sample as an empty or full limit", async () => {
    const el = await render(adapter({ getLimits: () => Promise.resolve(limits(null)) }), <Sidebar route={{ name: "overview" }} mock={false} />);
    const five = el.querySelector(".limit");
    expect(text(five)).toBe("5-hour limitNo sample");
    expect(five?.querySelector("progress")).toBeNull();
  });

  it("warns as a limit runs out", async () => {
    const el = await render(adapter({ getLimits: () => Promise.resolve(limits(104)) }), <Sidebar route={{ name: "overview" }} mock={false} />);
    expect(el.querySelector(".limit")?.getAttribute("data-level")).toBe("critical");
    expect(text(el.querySelector(".limit-used"))).toBe("100% used");
  });

  it("shows the link state, and the mock badge only on the mock build", async () => {
    const el = await render(adapter({ subscribe: (_e, s) => { s?.("retrying"); return () => {}; } }), <Sidebar route={{ name: "runs" }} mock={false} />);
    expect(text(el.querySelector(".side-state"))).toBe("Reconnecting…");
    expect(text(el)).not.toContain("mock data");
    unmount();
    expect(text(await render(adapter(), <Sidebar route={{ name: "runs" }} mock />))).toContain("mock data");
  });

  it("opens the phone menu, and closes it on Escape with the focus back on its button", async () => {
    const el = await render(adapter(), <Sidebar route={{ name: "runs" }} mock={false} />);
    const b = el.querySelector<HTMLButtonElement>(".side-toggle");
    act(() => b?.click());
    expect(b?.getAttribute("aria-expanded")).toBe("true");
    act(() => { el.querySelector(".side-item")?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(b?.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(b);
  });
});
