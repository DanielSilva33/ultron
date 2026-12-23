// @vitest-environment happy-dom
import { act } from "react";
import { afterEach, expect, it } from "vitest";
import { ApiError, type UltronAdapter } from "../api/adapter";
import { createMockAdapter } from "../api/mock";
import type { Project } from "../api/types";
import { run } from "../test/fixtures";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { ProjectDetail } from "./ProjectDetail";

afterEach(unmount);

const base: UltronAdapter = { ...createMockAdapter(), subscribe: () => () => {}, listRuns: () => Promise.resolve({ runs: [], next: null }), getBoard: () => Promise.resolve({ items: [], cut: [] }) };
const show = (over: Partial<UltronAdapter>) => render({ ...base, ...over }, <ProjectDetail slug="demo-app" />);
const card = (h: HTMLElement, id: string) => h.querySelector(`[aria-labelledby="${id}"]`);

it("splits running from recent and counts the board without epics", async () => {
  const now = new Date().toISOString();
  const runs = [run("on", { project_slug: "demo-app", started_at: now, last_seen: now }), run("off", { project_slug: "demo-app", status: "done", started_at: now, last_seen: now, ended_at: now })];
  const items = [item("A-1", { state: "ready" }), item("A-2", { state: "ready" }), item("A-3", { state: "ready", kind: "epic" }), item("A-4", { state: "watching" })];
  const h = await show({ listRuns: () => Promise.resolve({ runs, next: null }), getBoard: () => Promise.resolve({ items, cut: ["limit"] }) });
  const rows = (id: string) => [...(card(h, id)?.querySelectorAll("tr[data-run]") ?? [])].map((r) => r.getAttribute("data-run"));
  expect(rows("pj-now")).toEqual(["on"]);
  expect(rows("pj-recent")).toEqual(["off"]);
  expect([...h.querySelectorAll("[data-column]")].map((c) => c.textContent)).toEqual(["0Backlog", "2Ready", "0Running", "1Review", "0Blocked", "0Done"]);
  expect(h.textContent).toContain("Open tasks past the list's limit are not counted");
  expect(card(h, "pj-spend")?.textContent).toMatch(/% of all projects/);
});

it("says when older done tasks are left out of the count", async () => {
  const h = await show({ getBoard: () => Promise.resolve({ items: [item("A-1", { state: "done" })], cut: ["done"] }) });
  expect(card(h, "pj-board")?.textContent).toContain("Older done tasks are not counted.");
});

it("says nothing runs, a failed board, loading and an unknown project", async () => {
  const h = await show({ getBoard: () => Promise.reject(new Error("no board")) });
  expect(card(h, "pj-now")?.textContent).toContain("Nothing is running here.");
  expect(card(h, "pj-board")?.querySelector('[role="alert"]')?.textContent).toBe("no board");
  unmount();
  expect((await show({ getProject: () => new Promise(() => {}) })).querySelector('[role="status"]')?.textContent).toBe("Loading…");
  unmount();
  expect((await show({ getProject: () => Promise.reject(new ApiError(404, "not_found", "x")) })).textContent).toContain("No project has this name.");
});

it("opens a project that only has items: its board, and no session yet where runs would be", async () => {
  const bare: Project = { slug: "demo-idea", tier: null, first_seen: null, last_seen: null, root_path: null, live_agents: 0, runs_today: 0, spend_today_usd: null, spend_week_usd: null, tokens_week: 0 };
  const over: Partial<UltronAdapter> = {
    listProjects: () => Promise.resolve([bare]),
    getProject: () => Promise.resolve({ project: bare, sessions: [], tool_runs: [] }),
    getBoard: () => Promise.resolve({ items: [item("A-1", { state: "ready" })], cut: [] }),
  };
  const h = await render({ ...base, ...over }, <ProjectDetail slug="demo-idea" />);
  expect(h.querySelector('[data-column="ready"]')?.textContent).toBe("1Ready");
  expect(h.querySelector(".pj-columns")?.getAttribute("href")).toBe("#/kanban/demo-idea");
  expect(card(h, "pj-now")?.textContent).toBe("Running nowNo session yet. The first one that opens in this project shows here.");
  expect(card(h, "pj-recent")?.textContent).toBe("Recent runsNo session yet.");
  expect(h.textContent).not.toMatch(/NaN|null|undefined|Invalid|1970/);
  unmount();
  const now = new Date().toISOString();
  const first = await render({ ...base, ...over, listRuns: () => Promise.resolve({ runs: [run("on", { project_slug: "demo-idea", started_at: now, last_seen: now })], next: null }) }, <ProjectDetail slug="demo-idea" />);
  expect(first.textContent).not.toContain("No session yet");
});

it("shows the board of a project whose folder has capitals, and says why _other has none", async () => {
  const asked: string[] = [];
  const over: Partial<UltronAdapter> = { getProject: async () => base.getProject("demo-app"), getBoard: (s) => { asked.push(s); return Promise.resolve({ items: [item("A-1")], cut: [] }); } };
  const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 400)); });
  const h = await render({ ...base, ...over }, <ProjectDetail slug="Demo-App" />);
  await settle();
  expect(asked).toEqual(["demo-app"]);
  expect(h.querySelector(".pj-columns")?.getAttribute("href")).toBe("#/kanban/demo-app");
  unmount();
  const o = await render({ ...base, ...over }, <ProjectDetail slug="_other" />);
  await settle();
  expect(asked).toEqual(["demo-app"]);
  expect(card(o, "pj-board")?.textContent).toContain("no named project");
  expect(o.querySelector("h1")?.textContent).toBe("Outside projects");
});
