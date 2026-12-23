// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { UNSAID } from "./story";
import { ApiError, type UltronAdapter } from "../api/adapter";
import { toDetail, type ItemDetail } from "../api/board";
import { createMockAdapter } from "../api/mock";
import type { BoardItemDetail } from "../api/types";
import { clearDrafts } from "../state/drafts";
import { item } from "../test/items";
import { render, unmount } from "../test/render";
import { key, press, type, wait } from "../test/type";
import { BoardView } from "./BoardView";

afterEach(() => {
  unmount();
  clearDrafts();
});

const ev = (seq: number, op: string, by: string, data: unknown = {}) => ({ seq, op, by, channel: "web", at: "2026-12-17T10:00:00Z", data });
const ask = (seq: number, reason: string, block_kind = "needs_input") => ev(seq, "block", "agent", { block_kind, reason });
const wire = (over: Partial<BoardItemDetail>): ItemDetail =>
  toDetail({ id: "APP-7", title: "Export the log", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "blocked", block: { kind: "needs_input", reason: "Which?", count: 1 }, origin_trust: "agent", ...over });
const waits = (over: Partial<BoardItemDetail> = {}) => wire({ events: [ask(1, "Which?")], ...over });
const answered = (answer: string, next = { who: "lane", text: "Ultron takes it up at its next free turn, unless a usage limit holds it." }) =>
  wire({ state: "ready", block: null, events: [ask(1, "Which?"), ev(2, "unblock", "operator", { answer })], next });

async function open(over: Partial<UltronAdapter> = {}, refreshMs = 10_000) {
  const adapter: UltronAdapter = {
    ...createMockAdapter({ owner: true }),
    subscribe: () => () => {},
    listRuns: () => Promise.resolve({ runs: [], next: null }),
    getBoard: () => Promise.resolve({ items: [item("APP-7")], cut: [] }),
    getItem: () => Promise.resolve(waits()),
    ...over,
  };
  const h = await render(adapter, <BoardView scope="demo-app" item="APP-7" refreshMs={refreshMs} />);
  await wait();
  return h.querySelector<HTMLDialogElement>("dialog.task-panel")!;
}
const box = (p: Element) => p.querySelector("textarea")!;
const button = (p: Element, name: string) => [...p.querySelectorAll("button")].find((b) => b.textContent === name);
const alert = (p: Element) => p.querySelector('.send-form [role="alert"]')?.textContent ?? null;
const refuse = (status: number, code: string) => vi.fn(() => Promise.reject(new ApiError(status, code, "refused")));

describe("the answer of the owner", () => {
  it("is the first thing under the title, and sends only a text", async () => {
    const p = await open();
    expect(p.querySelector(".panel-body > h2 + section .question.open textarea")).not.toBeNull();
    expect(button(p, "Send")?.disabled).toBe(true);
    await type(box(p), "  \n ");
    expect(button(p, "Send")?.disabled).toBe(true);
    await type(box(p), "x".repeat(4001));
    expect(button(p, "Send")?.disabled).toBe(true);
    expect(alert(p)).toBe("Too long: 4001 of 4000 characters.");
    expect(p.querySelector("pre")).toBeNull(); // no command in a browser that is his
  });

  it("says nothing of a send before the brain does, and takes a second press for the same one", async () => {
    let give: (t: ItemDetail) => void = () => {};
    const answerItem = vi.fn(() => new Promise<ItemDetail>((r) => { give = r; }));
    const p = await open({ answerItem });
    await type(box(p), " the first ");
    await press(p, "Send");
    await press(p, "Sending…");
    await key(box(p), { key: "Enter", metaKey: true });
    expect(answerItem.mock.calls).toEqual([["APP-7", "the first", 1]]);
    expect(p.querySelector(".answer, .next-line")).toBeNull();
    expect(box(p).readOnly).toBe(true);
    give(answered("the first"));
    await wait();
    expect(p.querySelector(".answer .panel-text")?.textContent).toBe("the first");
    expect(p.querySelector(".answer time")?.getAttribute("datetime")).toBe("2026-12-17T10:00:00.000Z");
    expect(p.querySelector("textarea")).toBeNull();
  });

  it.each([["lane", "Ultron takes it up at its next free turn, unless a usage limit holds it.", "approved"], ["session", "The open session was waiting for it and takes it up now.", "approved"], ["nobody", "Nobody is working on this project: open a session.", "changes"]])(
    "says who takes it up: %s", async (who, text, look) => {
      const p = await open({ answerItem: () => Promise.resolve(answered("a", { who, text })) });
      await type(box(p), "a");
      await key(box(p), { key: "Enter", ctrlKey: true });
      await wait();
      const line = p.querySelector(".next-line")!;
      expect([line.textContent, line.getAttribute("role"), line.classList.contains(look)]).toEqual([text, "status", true]);
      expect(document.activeElement).toBe(line);
      expect(p.textContent).not.toContain("An agent takes it when its turn comes");
    });

  it("does not go back to the open question when an older refresh lands after the answer", async () => {
    const p = await open({ answerItem: () => Promise.resolve(answered("a")) }, 20);
    await type(box(p), "a");
    await press(p, "Send");
    await wait(60);
    expect(p.querySelector("textarea")).toBeNull();
    expect(p.querySelector(".next-line")).not.toBeNull();
  });

  it("shows the new question and keeps the text when the question changed", async () => {
    let now = waits();
    const answerItem = vi.fn((_id: string, _answer: string, q: number) => (q === 1 ? refuse(409, "stale_question")() : Promise.resolve(answered("x"))));
    const p = await open({ answerItem, getItem: () => Promise.resolve(now) });
    await type(box(p), "mine");
    now = waits({ events: [ask(1, "Which?"), ev(2, "unblock", "operator", { answer: "from elsewhere" }), ask(3, "And when?")] });
    await press(p, "Send");
    await wait();
    expect(p.querySelector(".question.open")?.textContent).toContain("And when?");
    expect(box(p).value).toBe("mine");
    expect(alert(p)).toContain("The question changed while you wrote");
    // The old text goes to the new question only after he said so.
    await key(box(p), { key: "Enter", metaKey: true });
    expect(answerItem).toHaveBeenCalledTimes(1);
    expect(alert(p)).toBeNull();
    await press(p, "Send");
    expect(answerItem.mock.lastCall).toEqual(["APP-7", "mine", 3]);
  });

  it("does not take a keystroke under the new question for his yes to it", async () => {
    let now = waits();
    const answerItem = vi.fn((_id: string, _answer: string, q: number) => (q === 1 ? refuse(409, "stale_question")() : Promise.resolve(answered("x"))));
    const p = await open({ answerItem, getItem: () => Promise.resolve(now) });
    await type(box(p), "yes");
    now = waits({ events: [ask(1, "Which?"), ev(2, "unblock", "operator", { answer: "from elsewhere" }), ask(3, "And when?")] });
    await press(p, "Send");
    await wait();
    await type(box(p), "yes!");
    expect(alert(p)).toContain("The question changed while you wrote");
    await key(box(p), { key: "Enter", metaKey: true });
    expect(answerItem).toHaveBeenCalledTimes(1);
    await press(p, "Send");
    expect(answerItem.mock.lastCall).toEqual(["APP-7", "yes!", 3]);
  });

  it("has no box for a question that the board could not take, and names the commands", async () => {
    const p = await open({ getItem: () => Promise.resolve(waits({ events: [ask(1, UNSAID)] })) });
    expect(p.querySelector("textarea")).toBeNull();
    expect([...p.querySelectorAll(".question.open pre")].map((c) => c.textContent)).toEqual(["ultron lane status", "ultron item unblock APP-7 --answer 'your answer'"]);
  });

  it.each([
    ["approval", "Is it fine?", "Any answer lets it go on, a no too. To stop it, use Drop."],
    ["needs_input", "hold @abc123: CLAUDE.md Answer yes to land it, or say what to change.", "A yes lands it. Any other answer lets it go on with your words. To stop it, use Drop."],
    ["needs_input", "Which?", null],
  ])("says what an answer does: %s %s", async (kind, reason, says) => {
    const p = await open({ getItem: () => Promise.resolve(waits({ block: { kind, reason, count: 1 }, events: [ev(1, "block", "agent", { block_kind: kind, reason })] })) });
    expect(p.querySelector(".answer-does")?.textContent ?? null).toBe(says);
  });

  it("keeps the text, and says so, when it was answered from elsewhere", async () => {
    let now = waits();
    const p = await open({ answerItem: refuse(409, "stale_question"), getItem: () => Promise.resolve(now) });
    await type(box(p), "mine");
    now = answered("from elsewhere");
    await press(p, "Send");
    await wait();
    expect(p.querySelector(".answer .panel-text")?.textContent).toBe("from elsewhere");
    expect(p.querySelector(".panel-block")?.textContent).toContain("Not sent: this question no longer waits.mine");
    await press(p, "Discard my text");
    expect(p.textContent).not.toContain("Not sent");
  });

  it("keeps a text refused as a secret, and one the brain did not confirm", async () => {
    let p = await open({ answerItem: refuse(422, "secret_detected") });
    await type(box(p), "the brain refuses this one");
    await press(p, "Send");
    await wait();
    expect(alert(p)).toMatch(/^Not sent: it looks like it holds a password or a key/);
    expect(box(p).value).toBe("the brain refuses this one");
    unmount();
    clearDrafts();
    p = await open({ answerItem: () => Promise.reject(new TypeError("Failed to fetch")) });
    await type(box(p), "a");
    await press(p, "Send");
    await wait();
    expect(alert(p)).toMatch(/did not confirm it, so it may not have arrived/);
    expect(box(p).value).toBe("a");
    expect(p.querySelector(".next-line")).toBeNull();
  });

  it("takes an answer for sent when only its confirmation was lost", async () => {
    let now = waits();
    const p = await open({ answerItem: () => ((now = answered("a")), Promise.reject(new TypeError("Failed to fetch"))), getItem: () => Promise.resolve(now) });
    await type(box(p), "a");
    await press(p, "Send");
    await wait();
    expect(p.querySelector(".next-line")).not.toBeNull();
    expect(p.textContent).not.toContain("Not sent");
  });

  it("keeps the text when the panel closes, also one that is still on its way", async () => {
    let lose: (e: Error) => void = () => {};
    const over = { answerItem: () => new Promise<ItemDetail>((_, r) => { lose = r; }) };
    let p = await open(over);
    await type(box(p), "half a thought");
    unmount();
    p = await open(over);
    expect(box(p).value).toBe("half a thought");
    await press(p, "Send");
    unmount();
    p = await open(over);
    expect(button(p, "Sending…")).toBeDefined();
    lose(new ApiError(422, "secret_detected", "x"));
    await wait();
    expect(alert(p)).toContain("Not sent");
    expect(box(p).value).toBe("half a thought");
  });

  it("answers an approval the same way", async () => {
    const answerItem = vi.fn(() => Promise.resolve(answered("yes")));
    const p = await open({ answerItem, getItem: () => Promise.resolve(waits({ block: { kind: "approval", reason: "Merge?", count: 1 }, events: [ask(4, "Merge?", "approval")] })) });
    await type(box(p), "yes");
    await press(p, "Send");
    expect(answerItem).toHaveBeenCalledWith("APP-7", "yes", 4);
  });
});

describe("a browser that is not his", () => {
  it("names the one command that makes it his, and still gives the command of the answer", async () => {
    const answerItem = vi.fn();
    const p = await open({ ownerSession: () => Promise.resolve({ owner: false }), answerItem });
    expect(p.querySelector(".not-yours p")?.textContent).toBe("To answer from here, run ultron board open once on this Mac.");
    expect(button(p, "Send")).toBeUndefined();
    await type(box(p), "it's me");
    await key(box(p), { key: "Enter", metaKey: true });
    expect(answerItem).not.toHaveBeenCalled();
    expect(p.querySelector("pre")?.textContent).toBe("ultron item unblock APP-7 --answer 'it'\\''s me'");
  });

  it("finds out when a send is refused, and keeps the text", async () => {
    let owner = true;
    const p = await open({ ownerSession: () => Promise.resolve({ owner }), answerItem: () => ((owner = false), refuse(401, "unauthorized")()) });
    await type(box(p), "mine");
    await press(p, "Send");
    await wait();
    expect(alert(p)).toContain("does not know this browser as yours");
    expect(p.querySelector(".not-yours")).not.toBeNull();
    expect(box(p).value).toBe("mine");
  });

  it("offers neither way while the brain has not said whose it is", async () => {
    const p = await open({ ownerSession: () => Promise.reject(new TypeError("Failed to fetch")) });
    await type(box(p), "mine");
    expect(button(p, "Send")?.disabled).toBe(true);
    expect(p.querySelector(".not-yours")).toBeNull();
  });
});
