// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { leavePanel, markPanel } from "./panelHistory";

// The real walk through the history is in e2e/smoke.mjs: happy-dom has none.
describe("panelHistory", () => {
  let state: unknown = null;
  const went: number[] = [];
  beforeEach(() => {
    state = null;
    went.length = 0;
    vi.stubGlobal("history", { get state() { return state; }, replaceState: (s: unknown) => (state = s), go: (n: number) => went.push(n) });
  });
  afterEach(() => vi.unstubAllGlobals());

  it("counts a chain from its board or its link, and keeps an entry's first mark", () => {
    const first = markPanel(null);
    expect(first).toEqual({ step: 0, board: true });
    expect(markPanel({ step: 7, board: false })).toEqual(first); // Back or a reload to this entry
    state = null;
    expect(markPanel(first)).toEqual({ step: 1, board: true });
    state = null;
    expect(markPanel(undefined)).toEqual({ step: 0, board: false });
  });

  it("goes under the whole chain, also when the last link is not drawn yet", () => {
    state = { panel: { step: 2, board: true } };
    leavePanel("#/kanban", null);
    state = null;
    leavePanel("#/kanban", { step: 0, board: true });
    state = null;
    leavePanel("#/kanban", { step: 0, board: false });
    expect(went).toEqual([-3, -2, -1]);
    window.dispatchEvent(new Event("popstate")); // spends the listener the last one left
    expect(window.location.hash).toBe("#/kanban");
  });
});
