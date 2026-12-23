// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, type UltronAdapter } from "../api/adapter";
import { toDetail, type ItemDetail } from "../api/board";
import { createMockAdapter } from "../api/mock";
import type { BoardItem, BoardItemDetail } from "../api/types";
import { clearDrafts } from "../state/drafts";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { key, press, type, wait } from "../test/type";
import { ProjectDetail } from "../views/ProjectDetail";
import { BoardView } from "./BoardView";

afterEach(() => {
  unmount();
  clearDrafts();
  window.location.hash = "";
});

const TEXT = "Show who changed a text\n\nTwice a week I am asked.";
const idea = (over: Partial<BoardItemDetail> = {}): BoardItemDetail => ({
  id: "IDEA-3", title: "Show who changed a text", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, kind: "idea", state: "ready", priority: 1, origin_trust: "operator",
  body: { context: TEXT }, events: [{ seq: 1, op: "add", by: "operator", channel: "web", at: "2026-12-17T10:00:00Z", data: { title: "x", context: TEXT } }], ...over,
});
const card = (id: string, state: string, over: Partial<BoardItem> = {}) => item(id, { parent: "IDEA-3", state, ...over });

function stub(over: Partial<UltronAdapter> = {}): UltronAdapter {
  return {
    ...createMockAdapter({ owner: true }),
    subscribe: () => () => {},
    listRuns: () => Promise.resolve({ runs: [], next: null }),
    getBoard: () => Promise.resolve({ items: [item("APP-1")], cut: [] }),
    ...over,
  };
}
async function dialog(over: Partial<UltronAdapter> = {}, scope = "demo-app") {
  const h = await render(stub(over), <BoardView scope={scope} refreshMs={10_000} />);
  await wait();
  await press(h, "New idea");
  return { h, d: h.querySelector<HTMLDialogElement>("dialog")! };
}
const box = (d: Element) => d.querySelector("textarea")!;
const alert = (d: Element) => d.querySelector('[role="alert"]')?.textContent ?? null;

describe("New idea", () => {
  it("sends the text to the board's project, once, and opens the idea, already on the board", async () => {
    let give: (t: ItemDetail) => void = () => {};
    const sendIdea = vi.fn(() => new Promise<ItemDetail>((r) => { give = r; }));
    const { h, d } = await dialog({ sendIdea });
    expect(document.activeElement).toBe(box(d));
    await type(box(d), ` ${TEXT} `);
    await key(box(d), { key: "Enter", metaKey: true });
    await press(d, "Sending…");
    expect(sendIdea.mock.calls).toEqual([["demo-app", TEXT]]);
    expect(h.querySelector('[data-id="IDEA-3"]')).toBeNull();
    give(toDetail(idea()));
    await wait();
    expect(h.querySelector("dialog")).toBeNull();
    expect(h.querySelector('[data-id="IDEA-3"]')?.textContent).toMatch(/Idea.*Show who changed a text.*No cards yet/);
    expect(window.location.hash).toBe("#/kanban/demo-app/IDEA-3");
  });

  it("asks for a project on the board of all of them, and keeps the text meanwhile", async () => {
    const sendIdea = vi.fn(() => Promise.resolve(toDetail(idea())));
    const { d } = await dialog({ sendIdea }, "all");
    await type(box(d), "An idea");
    await press(d, "Send");
    expect(alert(d)).toBe("Choose a project first.");
    expect(sendIdea).not.toHaveBeenCalled();
    await press(d, "ProjectChoose one▾");
    await press(d, "demo-app");
    expect([alert(d), box(d).value]).toEqual([null, "An idea"]);
    await press(d, "Send");
    expect(sendIdea.mock.calls).toEqual([["demo-app", "An idea"]]);
    expect(window.location.hash).toBe("#/kanban/all/IDEA-3");
  });

  it("keeps the text over a refusal, a brain that is away, and a close", async () => {
    let e: Error = new ApiError(422, "secret_detected", "x");
    const { h, d } = await dialog({ sendIdea: () => Promise.reject(e) });
    await type(box(d), "password: x");
    await press(d, "Send");
    expect(alert(d)).toMatch(/^Not sent: it looks like it holds a password/);
    e = new TypeError("Failed to fetch");
    await press(d, "Send");
    expect(alert(d)).toMatch(/may not have arrived\. Look for it on the board/);
    d.close();
    await wait();
    expect(h.querySelector("dialog")).toBeNull();
    await press(h, "New idea");
    expect(box(h).value).toBe("password: x");
  });

  it("gives the command that makes a browser his in place of a button that cannot work", async () => {
    const { d } = await dialog({ ownerSession: () => Promise.resolve({ owner: false }) });
    expect(d.querySelector(".not-yours")?.textContent).toContain("run ultron board open once on this Mac.");
    expect([...d.querySelectorAll("button")].some((b) => b.textContent === "Send")).toBe(false);
  });

  it("is on a project's page too, for that project", async () => {
    const sendIdea = vi.fn(() => Promise.resolve(toDetail(idea())));
    const h = await render(stub({ sendIdea }), <ProjectDetail slug="demo-app" />);
    await wait();
    await press(h, "New idea");
    await type(box(h), "An idea");
    await press(h.querySelector("dialog")!, "Send");
    expect(sendIdea.mock.calls).toEqual([["demo-app", "An idea"]]);
    expect(window.location.hash).toBe("#/kanban/demo-app/IDEA-3");
  });
});

describe("an idea", () => {
  const see = async (d: BoardItemDetail, items: ReturnType<typeof item>[]) => {
    const own = item("IDEA-3", { ...d });
    const h = await render(stub({ getItem: () => Promise.resolve(toDetail(d)), getBoard: () => Promise.resolve({ items: [own, ...items], cut: [] }) }), <BoardView scope="demo-app" item="IDEA-3" refreshMs={10_000} />);
    await wait();
    return { on: h.querySelector('.task[data-id="IDEA-3"]')!, panel: h.querySelector("dialog.task-panel")! };
  };
  const bar = (e: Element) => e.querySelector("progress");

  it("with no cards yet shows his words, and who takes it up", async () => {
    const { on, panel } = await see(idea({ next: { who: "nobody", text: "Nobody is working on this project: start its loop." } }), []);
    expect(panel.querySelector('section[aria-label="Your idea"] .panel-text')?.textContent).toBe(TEXT);
    expect(panel.querySelector(".next-line")?.textContent).toBe("Nobody is working on this project: start its loop.");
    expect(panel.querySelector(".panel-why")?.textContent).toBe("Not turned into cards yet.");
    expect([bar(on), bar(panel)]).toEqual([null, null]);
    expect(panel.querySelector(".panel-mark")).toBeNull();
  });

  it("whose work is in cards that were there says so, and that nobody has to take it up", async () => {
    const { panel } = await see(idea({ state: "watching", next: { who: "lane", text: "The loop takes it up at its next free turn." } }), []);
    expect(panel.querySelector(".panel-why")?.textContent).toBe("Its work is in cards that were there already. It is done when they are.");
    expect(panel.querySelector(".next-line")).toBeNull();
  });

  it("with cards lists them with one progress line, and each card names it", async () => {
    const { on, panel } = await see(idea({ state: "running" }), [card("APP-1", "done"), card("APP-2", "ready"), card("APP-3", "running")]);
    for (const at of [on, panel]) {
      expect(at.querySelectorAll("progress")).toHaveLength(1);
      expect([bar(at)?.value, bar(at)?.max]).toEqual([1, 3]);
    }
    expect([...on.querySelectorAll(".card-cards a")].map((a) => a.getAttribute("href"))).toEqual(["#/kanban/demo-app/APP-1", "#/kanban/demo-app/APP-2", "#/kanban/demo-app/APP-3"]);
    expect(panel.querySelector(".panel-why")?.textContent).toBe("Turned into 3 cards. It is done when they are.");
    expect(on.closest(".board")?.querySelector('[data-id="APP-2"] .epic-line')?.textContent).toBe("Show who changed a text");
    expect(on.closest(".ds")?.querySelector(".board-count")?.textContent).toBe("3 tasks · 1 queued");
  });

  it("done says why", async () => {
    const { on, panel } = await see(idea({ state: "done" }), [card("APP-1", "done")]);
    expect(panel.querySelector(".panel-why")?.textContent).toBe("Done: each of its cards is done or dropped.");
    expect(on.textContent).not.toContain("No cards yet");
  });
});
