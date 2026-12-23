import { describe, expect, it } from "vitest";
import { STATES, toDetail, toItem, toItems } from "./board";
import type { BoardItem } from "./types";

const row = (over: Partial<BoardItem> = {}): BoardItem => ({
  id: "APP-1", title: "A card", project_slug: "demo-app", column: "backlog", agent: null, tokens: 0, run_id: null, ...over,
});

describe("toItem", () => {
  it("links a source or a pull request only when the address shows its host", () => {
    const url = (u: string) => [toItem(row({ source: { kind: "issue", url: u } }))?.source?.url, toDetail(row({ pr_url: u })).prUrl];
    for (const good of ["https://example.com/a@b?c=d@e", "http://example.com"]) expect(url(good)).toEqual([good, good]);
    for (const bad of ["https://github.com@evil.example/", "https://a:b@evil.example/", "https://:b@evil.example/", "https://github.com\t@evil.example/", "javascript:alert(1)", "https://", "//evil.example"]) expect(url(bad)).toEqual([null, null]);
  });

  it("folds the ten states into six columns and leaves dropped out", () => {
    const col = Object.fromEntries(STATES.map((state) => [state, toItem(row({ state }))?.column ?? null]));
    expect(col).toEqual({
      proposed: "backlog", backlog: "backlog", ready: "ready", running: "running", review: "review",
      landing: "review", watching: "review", done: "done", blocked: "blocked", dropped: null,
    });
    expect(toItems([row({ state: "ready" }), row({ id: "APP-2", state: "dropped" })]).map((t) => t.id)).toEqual(["APP-1"]);
    expect(toItems(null)).toEqual([]);
  });

  it("reads a v0 row, which has only the old column names", () => {
    expect(toItem(row({ column: "wip" }))).toMatchObject({ state: "running", column: "running", kind: "task", priority: 2, dependsOn: [] });
    expect(toItem(row({ column: "todo" }))?.column).toBe("ready");
    expect(toItem(row({ column: null }))?.column).toBe("backlog");
    expect(toItem(row({ state: "someday", column: "review" }))?.state).toBe("review");
  });

  it("tells no run from a run that used no tokens", () => {
    expect(toItem(row())).toMatchObject({ agent: null, runId: null, tokens: null });
    expect(toItem(row({ agent: "reviewer", run_id: "r1" }))).toMatchObject({ agent: "reviewer", runId: "r1", tokens: 0 });
    expect(toItem(row({ agent: "reviewer", run_id: "r1", tokens: 900 }))?.tokens).toBe(900);
  });

  it("lets only a web link become an href", () => {
    const url = (u: string) => toItem(row({ source: { kind: "issue", url: u } }))?.source?.url;
    expect(url("https://example.com/1")).toBe("https://example.com/1");
    expect(url("javascript:alert(1)")).toBeNull();
    expect(url(" https://example.com")).toBeNull();
    expect(url("")).toBeNull();
  });

  it("defaults an unknown priority to P2 and keeps the four real ones", () => {
    expect([0, 1, 2, 3, 7, -1, undefined].map((priority) => toItem(row({ priority }))?.priority)).toEqual([0, 1, 2, 3, 2, 2, 2]);
  });

  it("maps the wire names and drops non-string ids", () => {
    const t = toItem(row({
      state: "blocked", kind: "epic", parent: "APP-0", deps: ["APP-3"], waiting_on: ["APP-4", 5, null],
      body: { goal: "g", out_of_scope: "o" }, block: { kind: "transient", reason: "502", count: 2 },
      questions: [{ seq: 4, text: "which?", at: "2026-12-22T03:10:00Z" }], progress: { done: 1, total: 3 },
      landed_sha: "0f3c9a1", run_after: "2026-12-22T04:00:00Z", created_at: "2026-12-22T01:00:00Z",
    }));
    expect(t).toMatchObject({
      kind: "epic", parent: "APP-0", dependsOn: ["APP-3"], waitingOn: ["APP-4"],
      spec: { goal: "g", context: "", accept: "", outOfScope: "o" }, block: { kind: "transient", reason: "502", count: 2 },
      questions: [{ seq: 4, text: "which?" }], progress: { done: 1, total: 3 }, landedSha: "0f3c9a1",
      runAfter: Date.parse("2026-12-22T04:00:00Z"), createdAt: Date.parse("2026-12-22T01:00:00Z"), updatedAt: 0,
    });
    expect(toItem(row({ run_after: "soon" }))?.runAfter).toBeNull();
  });
});

describe("a list row of the real brain (ULT-C1)", () => {
  it("keeps the state, the question and the dropped dependency, with an empty body", () => {
    const t = toItem({
      id: "DEMO-T1a", title: "The work item as a row", project_slug: "demo-app", column: "blocked", agent: null, tokens: 0, run_id: null,
      kind: "task", parent: "DEMO-T1", state: "blocked", priority: 1, order: 0, deps: ["DEMO-T0"], waiting_on: [], dropped_deps: ["DEMO-T0"],
      body: { goal: "", context: "", accept: "", out_of_scope: "" }, body_omitted: true,
      block: { kind: "needs_input", reason: "Which prefix?", count: 1 }, questions: [{ seq: 9, text: "Which prefix?", at: "2026-12-22T04:28:21.708462Z" }],
    });
    expect(t).toMatchObject({ state: "blocked", stated: true, droppedDeps: ["DEMO-T0"], questions: [{ seq: 9, text: "Which prefix?" }] });
  });
});
