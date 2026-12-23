// @vitest-environment happy-dom
import { act, type ReactNode } from "react";
import { afterEach, describe, expect, it } from "vitest";
import type { StreamState, UltronAdapter } from "../api/adapter";
import type { BoardPage } from "../api/board";
import { createMockAdapter } from "../api/mock";
import { Sidebar } from "../components/Sidebar";
import { run } from "../test/fixtures";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { Overview } from "./Overview";
import { Persona } from "./Persona";
import { ProjectDetail } from "./ProjectDetail";
import { Runs } from "./Runs";

// A screen may say "nothing" only when the brain answered and the answer was empty.

afterEach(unmount);

const never = () => new Promise<never>(() => {});
const wait = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
const base: UltronAdapter = {
  ...createMockAdapter(),
  listRuns: () => Promise.resolve({ runs: [], next: null }),
  listProjects: () => Promise.resolve([]),
  getLimits: () => Promise.resolve({ meters: [] }),
  getBoard: () => Promise.resolve({ items: [], cut: [] }),
  subscribe: () => () => {},
};
const block = (h: HTMLElement, title: string) => [...h.querySelectorAll(".home-block")].find((b) => b.querySelector("h2")?.textContent === title)?.textContent;
const side = <Sidebar route={{ name: "overview" }} mock={false} />;
const show = (over: Partial<UltronAdapter>, node: ReactNode) => render({ ...base, ...over }, node);

describe("while the first answer is pending", () => {
  it("the sphere is connecting, not idle", async () => {
    const h = await show({ listRuns: never }, <Persona />);
    expect(h.querySelector(".ultron-state")?.textContent).toBe("Connecting");
    expect(h.querySelector(".ultron-detail")?.textContent).toBe("The brain has not answered yet.");
  });
  it("the sidebar says loading, not that there are no projects", async () => {
    expect((await show({ listProjects: never }, side)).querySelector(".side-empty")?.textContent).toBe("Loading…");
  });
  it("the sphere says the board is unknown", async () => {
    expect((await show({ getBoard: never }, <Persona />)).querySelector(".ultron-detail")?.textContent).toBe("No agent is running. What waits on you is not known.");
  });
});

describe("after a failed first load", () => {
  it("the sidebar claims neither an empty list nor a connection in progress", async () => {
    const h = await show({ listProjects: () => Promise.reject(new Error("down")) }, side);
    expect(h.querySelector(".side-empty")?.textContent).toBe("Not known: the brain did not answer.");
    expect(h.querySelector(".side-state")?.textContent).toBe("Could not connect");
  });
});

describe("Ultron's page, on a board that cannot say what waits", () => {
  const words = (h: HTMLElement) => [h.querySelector(".ultron-state")?.textContent, ...[...h.querySelectorAll(".ultron-detail")].map((e) => e.textContent)];
  const UNKNOWN = "No agent is running. What waits on you is not known.";
  const CUT = "Open tasks past the list's limit are not counted.";
  it("does not count an old board, and says how old it is", async () => {
    const board = { down: false };
    const waits = [item("A-1", { state: "review" })];
    const h = await show({ getBoard: () => (board.down ? Promise.reject(new Error("no board")) : Promise.resolve({ items: waits, cut: [] })) }, <Persona refreshMs={10} />);
    expect(words(h)).toEqual(["Waiting on you", "1 item needs you. No agent is running."]);
    board.down = true;
    await wait(60);
    expect(words(h)).toEqual(["Idle", UNKNOWN, "Not refreshed: no board. Last answer under a minute ago."]);
    board.down = false;
    await wait(60);
    expect(words(h)).toEqual(["Waiting on you", "1 item needs you. No agent is running."]);
  });
  it("takes no zero from a cut board, and keeps what the part it has says", async () => {
    let h = await show({ getBoard: () => Promise.resolve({ items: [item("A-1")], cut: ["limit"] }) }, <Persona />);
    expect(words(h)).toEqual(["Idle", UNKNOWN, CUT]);
    unmount();
    h = await show({ getBoard: () => Promise.resolve({ items: [item("A-1", { state: "review" })], cut: ["limit"] }) }, <Persona />);
    expect(words(h)).toEqual(["Waiting on you", "1 item needs you. No agent is running.", CUT]);
    unmount();
    h = await show({ getBoard: () => Promise.resolve({ items: [item("A-1")], cut: ["done"] }) }, <Persona />);
    expect(words(h)).toEqual(["Idle", "No agent is running."]);
  });
  it("says why when the board never loaded", async () => {
    const h = await show({ getBoard: () => Promise.reject(new Error("no board")) }, <Persona />);
    expect(words(h)).toEqual(["Idle", UNKNOWN, "Could not read the board: no board"]);
  });
  it("claims no last state when the first load failed", async () => {
    const h = await show({ listRuns: () => Promise.reject(new Error("down")) }, <Persona />);
    expect(words(h)).toEqual(["Offline", "The brain does not answer. It has not sent any state yet."]);
  });
});

describe("when a refresh fails", () => {
  /** Every stream open asks for a new snapshot, so the test drives the refresh. */
  function brain() {
    const b: { down: boolean; stream?: (s: StreamState) => void } = { down: false };
    const over: Partial<UltronAdapter> = {
      getLimits: () => (b.down ? Promise.reject(new Error("db down")) : Promise.resolve({ meters: [] })),
      subscribe: (_e, s) => { b.stream = s; return () => {}; },
    };
    return { b, over };
  }
  it("the sidebar gives the age of the last answer, though the stream is live", async () => {
    const { b, over } = brain();
    const h = await show(over, side);
    await act(async () => b.stream?.("open"));
    expect(h.querySelector(".side-state")?.textContent).toBe("Live");
    b.down = true;
    await act(async () => b.stream?.("open"));
    expect(h.querySelector(".side-state")?.textContent).toBe("Live, last refresh under a minute ago");
    expect(h.querySelector(".side-empty")?.textContent).toBe("None at the last refresh.");
    b.down = false;
    await act(async () => b.stream?.("open"));
    expect(h.querySelector(".side-state")?.textContent).toBe("Live");
  });
  const OLD = "Not refreshed: db down. Last answer under a minute ago.";
  it.each<[string, ReactNode, string, string]>([
    ["Runs", <Runs />, ".metric", `Running now0${OLD}`],
    ["the project page", <ProjectDetail slug="demo-app" />, '[aria-labelledby="pj-now"]', `Running nowNothing ran here at the last answer.${OLD}`],
    ["Ultron", <Persona />, ".ultron-detail + .ultron-detail", OLD],
  ])("%s says its numbers are old, and stops when they are not", async (_name, node, at, words) => {
    const { b, over } = brain();
    const h = await show(over, node);
    expect(h.textContent).not.toContain("Not refreshed");
    b.down = true;
    await act(async () => b.stream?.("open"));
    expect(h.querySelector(at)?.textContent).toBe(words);
    b.down = false;
    await act(async () => b.stream?.("open"));
    expect(h.textContent).not.toContain("Not refreshed");
  });
  it("Home marks its runs and its board as old", async () => {
    const { b, over } = brain();
    const board = { down: false };
    const h = await show({ ...over, getBoard: () => (board.down ? Promise.reject(new Error("no board")) : base.getBoard("all")) }, <Overview refreshMs={10} />);
    expect(block(h, "Waits on you")).toBe("Waits on youNothing waits on you.");
    b.down = board.down = true;
    await act(async () => b.stream?.("open"));
    await wait(60);
    expect(block(h, "Running now")).toBe("Running nowNo agent was running at the last answer.Not refreshed: db down. Last answer under a minute ago.");
    expect(block(h, "Waits on you")).toBe("Waits on youNothing waited on you at the last answer.Not refreshed: no board. Last answer under a minute ago.");
  });
});

it("Home never calls a short list empty", async () => {
  const cut: BoardPage["cut"] = ["limit"];
  const h = await show({ getBoard: () => Promise.resolve({ items: [item("A-1")], cut }) }, <Overview />);
  expect(block(h, "Waits on you")).toBe("Waits on youNothing in the tasks shown waits on you.Open tasks past the list's limit are not shown.");
  expect(block(h, "Up next")).toContain("No task shown is queued.");
  expect(h.querySelector("header p")?.textContent).toBe("0 running · 0 or more waiting on you");
});

it("Runs counts every agent at work, whatever the filters say, and no idle one", async () => {
  const now = new Date().toISOString();
  const runs = ["a", "b", "c"].map((id) => run(id, { agent: "builder", started_at: now, last_seen: now, status: id === "c" ? "idle" : "running" }));
  const h = await show({ listRuns: (f) => Promise.resolve({ runs: f?.q ? [] : runs, next: null }) }, <Runs />);
  const input = h.querySelector<HTMLInputElement>('input[type="search"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, "reviewer");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(h.querySelectorAll("tr[data-run]")).toHaveLength(0);
  expect(h.textContent).toContain("Running now2all projects");
});
