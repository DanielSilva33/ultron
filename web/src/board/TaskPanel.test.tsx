// @vitest-environment happy-dom
import { act } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, type UltronAdapter } from "../api/adapter";
import { toDetail } from "../api/board";
import { createMockAdapter } from "../api/mock";
import type { AgentRun, BoardItemDetail } from "../api/types";
import { run } from "../test/fixtures";
import { clearDrafts } from "../state/drafts";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { BoardView } from "./BoardView";

afterEach(() => {
  unmount();
  clearDrafts();
  vi.unstubAllGlobals();
});

const wait = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
const ev = (seq: number, op: string, by: string, data: unknown = {}) => ({ seq, op, by, channel: "api", at: "2026-12-17T10:00:00Z", data });
const wire = (over: Partial<BoardItemDetail> = {}): BoardItemDetail => ({ id: "APP-7", title: "Export the log", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "proposed", origin_trust: "agent", ...over });

async function open(d: BoardItemDetail | (() => Promise<never>), over: Partial<UltronAdapter> = {}, refreshMs = 10_000) {
  const adapter: UltronAdapter = {
    ...createMockAdapter(),
    subscribe: () => () => {},
    listRuns: () => Promise.resolve({ runs: [], next: null }),
    getBoard: () => Promise.resolve({ items: [item("APP-7"), item("APP-1", { state: "running" }), item("APP-9", { deps: ["APP-7"] })], cut: [] }),
    getItem: typeof d === "function" ? d : () => Promise.resolve(toDetail(d)),
    ...over,
  };
  const h = await render(adapter, <BoardView scope="demo-app" item="APP-7" refreshMs={refreshMs} />);
  await wait(5);
  return h.querySelector<HTMLDialogElement>("dialog.task-panel")!;
}
const section = (p: Element, name: string) => p.querySelector(`section[aria-label="${name}"]`);
const hrefs = (e: Element | null) => [...(e?.querySelectorAll("a") ?? [])].map((a) => a.getAttribute("href"));
const press = (p: Element, name: string) => act(async () => [...p.querySelectorAll("button")].find((b) => b.textContent === name)?.click());

describe("TaskPanel", () => {
  it("shows the task, why it waits, its spec, its neighbours both ways and its journal", async () => {
    const p = await open(wire({
      state: "backlog", class: "small", checks: ["check"], body: { goal: "Line one\nline two", accept: "It works" }, deps: ["APP-1", "HUD-2"], waiting_on: ["APP-1", "HUD-2"],
      source: { kind: "issue", external_id: "42", url: "https://example.com/42" }, events: [ev(1, "propose", "agent", { title: "x", goal: "x" }), ev(2, "approve", "operator")],
    }));
    expect(p.open).toBe(true);
    expect(p.querySelector("h2")?.textContent).toBe("Export the log");
    expect(p.querySelector(".panel-why")?.textContent).toBe("It waits for APP-1 and HUD-2.");
    expect(section(p, "Goal")?.querySelector(".panel-text")?.textContent).toBe("Line one\nline two");
    expect(hrefs(section(p, "Waits for"))).toEqual(["#/kanban/demo-app/APP-1", "#/kanban/demo-app/HUD-2"]);
    expect(section(p, "Waits for")?.textContent).toContain("Not on this board");
    expect(hrefs(section(p, "Holds back"))).toEqual(["#/kanban/demo-app/APP-9"]);
    expect([...p.querySelectorAll(".journal-text")].map((e) => e.textContent)).toEqual(["Approved by you.", "Proposed by an agent."]);
    expect(p.querySelector('[data-field="Source"] a')?.getAttribute("href")).toBe("https://example.com/42");
  });

  it("says in one line what the site showed after the send, and nothing it does not know", async () => {
    const live = (result: string) => ({ sha: "b2".repeat(20), result, at: "2026-12-17T10:00:00Z" });
    for (const [result, words] of [["pass", "No ar e testado"], ["fail", "No ar, o teste falhou"], ["never", "Não chegou ao ar"], ["unchecked", "Não deu para conferir"]] as const) {
      const p = await open(wire({ state: "done", live: live(result) }));
      const lines = p.querySelectorAll("[data-live]");
      expect(lines).toHaveLength(1);
      expect(lines[0]!.querySelector('[lang="pt-BR"]')?.textContent).toBe(words);
      expect(lines[0]!.querySelector("code")?.textContent).toBe("b2b2b2b");
      expect(lines[0]!.querySelector("time")?.getAttribute("datetime")).toBe("2026-12-17T10:00:00.000Z");
    }
    for (const none of [null, undefined, live("later")]) expect((await open(wire({ state: "done", live: none }))).querySelector("[data-live]")).toBeNull();
  });

  it("links to the project under the folder's own case, and under the item's when no session was seen there", async () => {
    const [p0] = await createMockAdapter({ latencyMs: 0 }).listProjects();
    const link = async (slug: string) => {
      const p = await open(wire(), { listProjects: () => Promise.resolve([{ ...p0!, slug }]) });
      const a = p.querySelector("a.panel-project");
      expect(a?.textContent).toBe("demo-app");
      unmount();
      return a?.getAttribute("href");
    };
    expect(await link("Demo-App")).toBe("#/projects/Demo-App");
    expect(await link("Demo-Other")).toBe("#/projects/demo-app");
  });

  it("lists only the runs the board counts, sums them, and opens one over the panel", async () => {
    const tokens = (n: number) => ({ input: n, output: 0, cache_read: 0, cache_write: 0 });
    const rows: AgentRun[] = [
      run("r2", { item: "APP-7", agent: "reviewer", status: "done", ended_at: "2026-12-17T10:30:00Z", tokens: tokens(1000) }),
      run("r1", { item: "APP-7", agent: "backend-dev", status: "failed", ended_at: "2026-12-17T10:10:00Z", tokens: tokens(500) }),
      run("rx", { item: "APP-77", tokens: tokens(9000) }),
      run("ry", { item: "APP-7", item_unlinked: true, tokens: tokens(9000) }),
    ];
    const asked: unknown[] = [];
    const p = await open(wire({ state: "running" }), {
      listRuns: (f) => {
        if (f?.q) asked.push([f.q, f.cursor]);
        return Promise.resolve(f?.cursor ? { runs: rows.slice(1), next: null } : { runs: rows.slice(0, 1), next: "c2" });
      },
    });
    expect(asked).toEqual([["APP-7", undefined], ["APP-7", "c2"]]);
    expect([...p.querySelectorAll("[data-run]")].map((e) => e.getAttribute("data-run"))).toEqual(["r2", "r1"]);
    expect(p.querySelector('[data-run="r1"]')?.textContent).toMatch(/backend-dev.*Failed.*500 tokens.*opus 5\.5.*took 10m/);
    expect(p.querySelector(".run-sum")?.textContent).toBe("2 runs, 1.5k tokens, cache included");
    await act(async () => p.querySelector<HTMLButtonElement>('[data-run="r1"]')?.click());
    await wait(5);
    expect(document.querySelector(".run-drawer h2")?.textContent).toBe("backend-dev");
    expect(p.open).toBe(true);
  });

  it("shows hostile text as text: no markup, no script link, and says an agent wrote it", async () => {
    const evil = '<img src=x onerror="alert(1)"><script>alert(1)</script> [x](javascript:alert(1)) https://ok.example/a';
    const p = await open(wire({
      title: evil, state: "blocked", block: { kind: "capability", reason: evil, count: 1 }, pr_url: "javascript:alert(1)", source: { kind: evil, url: "javascript:alert(1)" },
      body: { goal: evil, accept: evil, context: evil, out_of_scope: evil },
      events: [ev(1, "propose", "agent", { title: evil, goal: evil }), ev(2, "claim", "agent", { holder: evil }), ev(3, "block", "agent", { block_kind: "needs_input", reason: evil })],
    }));
    expect(p.querySelector("img, script")).toBeNull();
    expect(p.querySelector("h2")?.textContent).toBe(evil);
    expect(new Set(hrefs(p).filter((x) => !x?.startsWith("#/")))).toEqual(new Set(["https://ok.example/a"]));
    expect([...p.querySelectorAll('a[target="_blank"]')].every((a) => a.getAttribute("rel") === "noreferrer")).toBe(true);
    expect([...p.querySelectorAll(".panel-mark")].map((e) => e.textContent)).toEqual(["Title and text written by an agent", "Reason written by an agent"]);
    expect(p.querySelector("pre")?.textContent).toBe("ultron item unblock APP-7"); // nothing of the item's text gets into a command
  });

  it("marks each text by its own author when they differ", async () => {
    const p = await open(wire({ state: "backlog", body: { goal: "g", accept: "a" }, events: [ev(1, "propose", "agent", { title: "T", goal: "x", accept: "a" }), ev(2, "set", "operator", { goal: "g" })] }));
    expect(p.querySelector(".panel-body > .panel-mark")?.textContent).toBe("Title written by an agent");
    expect(section(p, "Goal")?.querySelector(".panel-mark")).toBeNull();
    expect(section(p, "Accept")?.querySelector(".panel-mark")?.textContent).toBe("Written by an agent");
  });

  it("marks why it is blocked by who stopped it last, not by who filed it", async () => {
    const stop = (seq: number, by: string) => ev(seq, "block", by, { block_kind: "capability", reason: "No access" });
    const block = { kind: "capability", reason: "No access", count: 1 };
    const add = ev(1, "add", "operator", { title: "T" });
    const mark = async (...events: ReturnType<typeof ev>[]) => {
      const p = await open(wire({ origin_trust: "operator", state: "blocked", block, events }));
      const words = p.querySelector(".panel-block .panel-mark")?.textContent ?? null;
      expect(p.querySelector(".panel-block")?.textContent).toContain("No access");
      unmount();
      return words;
    };
    expect(await mark(add, stop(2, "operator"), stop(3, "agent"))).toBe("Reason written by an agent");
    expect(await mark(add, stop(2, "brain"))).toBe("Reason written by Ultron");
    expect(await mark(add, stop(2, "agent"), stop(3, "operator"))).toBeNull();
  });

  it("does not mark what a person wrote", async () => {
    const p = await open(wire({ origin_trust: "operator", state: "backlog", body: { goal: "g" }, events: [ev(1, "add", "operator", { title: "T", goal: "g" })] }));
    expect(p.querySelector(".panel-mark")).toBeNull();
  });
});

describe("TaskPanel actions", () => {
  it("offers the command the task waits on, and copies exactly it", async () => {
    const wrote: string[] = [];
    vi.stubGlobal("navigator", { clipboard: { writeText: (s: string) => (wrote.push(s), Promise.resolve()) } });
    const p = await open(wire());
    expect([...p.querySelectorAll(".item-actions-row button")].map((b) => b.textContent)).toEqual(["Approve", "Change priority", "Drop"]);
    expect(p.querySelector("pre")?.textContent).toBe("ultron item approve APP-7");
    expect(section(p, "Actions")?.textContent).toContain("on the Mac");
    await press(p, "Copy command");
    expect(wrote).toEqual(["ultron item approve APP-7"]);
    expect(p.querySelector(".command-foot")?.textContent).toContain("not sent yet");
  });

  it("says the stop, like the ok, needs the project on the lane's list", async () => {
    const p = await open(wire({ state: "ready", lane_until: new Date(Date.now() + 7_200_000).toISOString() }));
    await press(p, "Stop Ultron");
    expect(p.querySelector(".item-action")?.textContent).toContain("Its project must be on the lane's list.");
  });

  it("asks for an answer before it gives the command", async () => {
    const p = await open(wire({ state: "blocked", block: { kind: "needs_input", reason: "Which?", count: 1 }, events: [ev(1, "block", "agent", { block_kind: "needs_input", reason: "Which?" })] }));
    expect(section(p, "Questions")?.textContent).toContain("Which?");
    expect(p.querySelector("pre")).toBeNull();
    const box = p.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(box, "it's DEMO");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(p.querySelector("pre")?.textContent).toBe("ultron item unblock APP-7 --answer 'it'\\''s DEMO'");
  });

  it("keeps a typed answer across a refresh, and never offers it to the next question", async () => {
    const ask = (seq: number, reason: string) => ev(seq, "block", "agent", { block_kind: "needs_input", reason });
    const at = (...events: ReturnType<typeof ev>[]) => toDetail(wire({ state: "blocked", block: { kind: "needs_input", reason: "?", count: 1 }, events }));
    let now = at(ask(1, "Which?"));
    let reads = 0;
    const p = await open(wire(), { getItem: () => (reads++, Promise.resolve(now)) }, 20);
    const box = () => p.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(box(), "the first");
      box().dispatchEvent(new Event("input", { bubbles: true }));
    });
    const before = reads;
    await wait(60);
    expect(reads).toBeGreaterThan(before);
    expect(box().value).toBe("the first");
    now = at(ask(1, "Which?"), ev(2, "unblock", "operator", { answer: "the first" }), ask(3, "And when?"));
    await wait(60);
    expect(p.querySelector(".question.open")?.textContent).toContain("And when?");
    expect(box().value).toBe("");
    expect(p.querySelector("pre")).toBeNull();
  });

  it("gives a priority command only for another priority, and says so when the browser cannot copy", async () => {
    vi.stubGlobal("navigator", {});
    const p = await open(wire({ state: "ready", priority: 2 }));
    expect(p.querySelector("pre")).toBeNull(); // nothing waits on a person: no action is open
    await press(p, "Change priority");
    expect(p.textContent).toContain("It is P2 now.");
    await press(p, "P0 Urgent");
    expect(p.querySelector("pre")?.textContent).toBe("ultron item set APP-7 --priority 0");
    await press(p, "Copy command");
    expect(p.querySelector(".command-foot")?.textContent).toContain("copy it by hand");
  });

  it("offers your ok, its end and the stop of the project, each by where the ok stands", async () => {
    const ok = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString();
    const seen = async (over: Partial<BoardItemDetail>, name?: string) => {
      const p = await open(wire(over));
      if (name) await press(p, name);
      const got = [[...p.querySelectorAll(".item-actions-row button")].map((b) => b.textContent), p.querySelector("pre")?.textContent, p.querySelector(".panel-ok")?.textContent?.replace(/\w{3} \d\d:\d\d$/, "TIME")];
      unmount();
      return got;
    };
    expect(await seen({ state: "ready" }, "Give your ok")).toEqual([["Give your ok", "Change priority", "Drop"], "ultron lane approve APP-7 --for 72h", "No ok from you yet"]);
    const live = ["Take back your ok", "Stop Ultron", "Change priority", "Drop"];
    expect(await seen({ state: "ready", lane_until: ok(2) }, "Take back your ok")).toEqual([live, "ultron lane revoke APP-7", "Your ok until TIME"]);
    expect(await seen({ state: "ready", lane_until: ok(2) }, "Stop Ultron")).toEqual([live, "ultron lane stop demo-app", "Your ok until TIME"]);
    expect(await seen({ state: "ready", lane_until: ok(-2) })).toEqual([["Give your ok", "Change priority", "Drop"], undefined, "Your ok ended TIME"]);
    // Taken back or over while a session works: it can still be stopped.
    const claimed = { state: "running", events: [ev(1, "claim", "agent", { holder: "lane-1a2b3c4d" })] };
    expect((await seen(claimed))[0]).toEqual(["Give your ok", "Stop Ultron", "Change priority", "Drop"]);
    expect((await seen({ kind: "epic", state: "ready" }))[0]).toEqual(["Change priority", "Drop"]);
  });

  it("puts the open question first and whole, its answer next, and the answered ones after", async () => {
    const long = `Which one? ${"word ".repeat(90)}end`;
    const ask = (seq: number, reason: string) => ev(seq, "block", "agent", { block_kind: "needs_input", reason });
    const p = await open(wire({ state: "blocked", block: { kind: "needs_input", reason: long, count: 1 }, lane_until: new Date(Date.now() + 3_600_000).toISOString(), events: [ask(1, "Old?"), ev(2, "unblock", "operator", { answer: "yes" }), ask(3, long)] }));
    expect(p.querySelector(".question.open .panel-text")?.textContent).toBe(long);
    const order = [...p.querySelectorAll('section[aria-label="Questions"], .panel-why, .panel-ok, .item-actions, section[aria-label="Earlier questions"]')].map((e) => e.getAttribute("aria-label") ?? e.className.split(" ")[0]);
    expect(order).toEqual(["Questions", "panel-why", "panel-ok", "Actions", "Earlier questions"]);
    expect(section(p, "Earlier questions")?.textContent).toContain("Old?");
    expect(p.querySelector(".question.open textarea")).not.toBeNull();
    expect(p.querySelector('.item-actions-row button[aria-expanded="true"]')).toBeNull();
  });

  it("offers nothing on a task that is over", async () => {
    for (const [state, words] of [["done", "Done"], ["dropped", "Dropped"]] as const) {
      const p = await open(wire({ state }));
      expect(section(p, "Actions")).toBeNull();
      expect(p.querySelector(".panel-head")?.textContent).toContain(words);
      unmount();
    }
  });
});

describe("TaskPanel states", () => {
  it("tells a missing task from a brain that did not answer, and from one that has not yet", async () => {
    let p = await open(() => Promise.reject(new ApiError(404, "not_found", "no such resource")));
    expect(p.querySelector("h2")?.textContent).toBe("No task APP-7");
    expect(p.querySelector('[role="alert"]')).toBeNull();
    unmount();
    p = await open(() => Promise.reject(new ApiError(503, "unavailable", "down")));
    expect(p.querySelector('[role="alert"]')?.textContent).toContain("Could not read the task: down");
    unmount();
    p = await open(() => new Promise<never>(() => {}));
    expect(p.querySelector('[role="status"]')?.textContent).toBe("Loading…");
    expect(p.querySelector("h2")?.textContent).toBe("Title of APP-7"); // the board already knows it
  });

  it("keeps the last answer when a refresh fails, and says it is old", async () => {
    let n = 0;
    const p = await open(wire(), { getItem: () => (n++ ? Promise.reject(new Error("the brain did not answer in time")) : Promise.resolve(toDetail(wire()))) }, 20);
    await wait(60);
    expect(p.querySelector("h2")?.textContent).toBe("Export the log");
    expect(p.querySelector(".board-stale")?.textContent).toContain("Not refreshed: the brain did not answer in time.");
  });

  it("still shows the task when its runs cannot be read", async () => {
    const p = await open(wire(), { listRuns: (f) => (f?.q ? Promise.reject(new Error("no runs")) : Promise.resolve({ runs: [], next: null })) });
    expect(section(p, "Runs")?.querySelector('[role="alert"]')?.textContent).toBe("Could not read its runs: no runs");
    expect(section(p, "Runs")?.textContent).not.toContain("No agent has worked");
    expect(section(p, "Journal")).not.toBeNull();
  });

  it("does not say a claimed task has no run at work while its runs load, or when they cannot be read", async () => {
    const runs = (q: () => Promise<never>): Partial<UltronAdapter> => ({ listRuns: (f) => (f?.q ? q() : Promise.resolve({ runs: [], next: null })) });
    let p = await open(wire({ state: "running" }), runs(() => new Promise<never>(() => {})));
    expect(p.querySelector(".panel-why")?.textContent).toBe("An agent claimed it. Its runs are still loading.");
    unmount();
    p = await open(wire({ state: "running" }), runs(() => Promise.reject(new Error("down"))));
    expect(p.querySelector(".panel-why")?.textContent).toBe("An agent claimed it. Whether it is at work now is not known: its runs could not be read.");
  });

  it("does not call the tasks around it none while the board is not read, or was cut", async () => {
    const around = (over: Partial<UltronAdapter>, d: Partial<BoardItemDetail> = {}) => open(wire({ deps: ["APP-1"], ...d }), over);
    const none = /no task on this board|None on this board|Not on this board/;
    for (const kind of ["task", "epic"] as const) {
      const what = kind === "epic" ? "are in it" : "wait for it";
      const deps = kind === "epic" ? [] : ["APP-1"];
      let p = await around({ getBoard: () => new Promise<never>(() => {}) }, { kind, deps });
      expect(p.textContent).not.toMatch(none);
      expect(p.textContent).toContain(`Loading the board, to see which tasks ${what}…`);
      unmount();
      p = await around({ getBoard: () => Promise.reject(new Error("HTTP 503")) }, { kind, deps });
      expect(p.textContent).not.toMatch(none);
      expect([...p.querySelectorAll('[role="alert"]')].map((e) => e.textContent)).toEqual([`Which tasks ${what} is not known: HTTP 503`]);
      unmount();
      p = await around({ getBoard: () => Promise.resolve({ items: [item("APP-7")], cut: ["limit"] }) }, { kind, deps: ["APP-1"] });
      expect(p.textContent).not.toMatch(none);
      expect(p.textContent).toContain(kind === "epic" ? "None among the tasks this board has loaded. Open tasks past the list's limit are not shown." : "Not among the tasks this board has loaded");
      unmount();
      p = await around({ getBoard: () => Promise.resolve({ items: [item("APP-7")], cut: [] }) }, { kind, deps: [] });
      expect(p.textContent).toMatch(none);
      unmount();
    }
  });

  it("says that the board around the task is old when its refresh fails", async () => {
    let n = 0;
    const p = await open(wire(), { getBoard: () => (n++ ? Promise.reject(new Error("down")) : Promise.resolve({ items: [item("APP-9", { deps: ["APP-7"] })], cut: [] })) }, 20);
    await wait(60);
    expect(hrefs(section(p, "Holds back"))).toEqual(["#/kanban/demo-app/APP-9"]);
    expect(p.querySelector(".board-stale")?.textContent).toContain("Board not refreshed: down.");
  });

  it("says no agent worked on it only when every run was searched and the board counts none", async () => {
    const search = (next: string | null): Partial<UltronAdapter> => ({ listRuns: (f) => Promise.resolve({ runs: f?.q ? [run("rx", { item: "APP-77" })] : [], next: f?.q ? next : null }) });
    const said = async (next: string | null, run_id: string | null) => {
      const p = await open(wire({ state: "ready", run_id }), search(next));
      const words = section(p, "Runs")?.querySelector("p")?.textContent;
      unmount();
      return words;
    };
    expect(await said("more", null)).toBe("None found among the newest runs searched. Older ones were not read.");
    expect(await said("more", "r1")).toBe("It has runs, but none among the newest ones searched. Older ones were not read.");
    expect(await said(null, "r1")).toBe("The board counts a run for it, but the search did not find it.");
    expect(await said(null, null)).toBe("No agent has worked on it yet.");
  });
});
