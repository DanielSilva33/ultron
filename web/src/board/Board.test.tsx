// @vitest-environment happy-dom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { UltronAdapter } from "../api/adapter";
import { toDetail, type Item } from "../api/board";
import { createMockAdapter } from "../api/mock";
import { LiveProvider } from "../state/live";
import { run } from "../test/fixtures";
import { item } from "../test/items";
import { Board } from "./Board";
import { BoardView } from "./BoardView";
import { Card } from "./Card";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
});

const mount = async (node: ReactNode) => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root?.render(node));
  return host;
};
const wait = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
const card = (t: Item, over: Partial<Parameters<typeof Card>[0]> = {}) =>
  mount(<Card t={t} to="#/kanban/demo-app/APP-7" project={null} epic={null} epicProgress={null} waitingOn={[]} now={Date.now()} opened={false} working={false} onRun={() => {}} {...over} />);
const text = (h: HTMLElement, sel: string) => [...h.querySelectorAll(sel)].map((e) => e.textContent);

describe("Card", () => {
  it("shows id, priority, title, tokens and branch, and is not draggable", async () => {
    const h = await card(item("APP-7", { state: "review", priority: 0, tokens: 1_500_000, branch: "item/APP-7", agent: "backend-dev", class: "small" }));
    const a = h.querySelector("article.task")!;
    expect(a.getAttribute("data-id")).toBe("APP-7");
    expect(a.getAttribute("draggable")).toBeNull();
    expect(a.querySelector(".ref")?.textContent).toBe("APP-7");
    expect(a.querySelector("h3")?.textContent).toBe("Title of APP-7");
    expect(a.textContent).toContain("P0");
    expect(a.textContent).toContain("small");
    expect(text(h, "footer > *")).toEqual(["1.5M", "item/APP-7"]);
    expect(h.querySelector(".agent-live")).toBeNull();
    expect(h.querySelector(".proj-link")).toBeNull();
  });

  it("opens its newest run from the agent, and shows no agent and no tokens before one names it", async () => {
    const asked: string[] = [];
    let h = await card(item("APP-7", { state: "review", agent: "backend-dev", run_id: "r9", tokens: 0 }), { onRun: (id) => asked.push(id) });
    expect(text(h, "footer > *")).toEqual(["0"]); // a run that used nothing yet is a count, not an unknown
    const open = h.querySelector<HTMLButtonElement>(".card-run")!;
    expect(open.getAttribute("aria-label")).toBe("backend-dev, open its last run");
    await act(async () => open.click());
    expect(asked).toEqual(["r9"]);
    act(() => root?.unmount());
    h = await card(item("APP-8", { state: "ready" }));
    expect(h.querySelector(".card-run, footer")).toBeNull();
  });

  it("marks an agent live only while its run is, and prefers the landed sha over the branch", async () => {
    let h = await card(item("APP-8", { state: "running", agent: "frontend-dev", run_id: "r1" }));
    expect(h.querySelector(".agent-live, .pulse")).toBeNull();
    expect(h.querySelector(".card-run > *")?.getAttribute("title")).toBe("Last run as frontend-dev");
    act(() => root?.unmount());
    h = await card(item("APP-8", { state: "running", agent: "frontend-dev", run_id: "r1" }), { working: true });
    expect(h.querySelector(".agent-live .pulse")).not.toBeNull();
    act(() => root?.unmount());
    h = await card(item("APP-9", { state: "done", branch: "item/APP-9", landed_sha: "0f3c9a1e77" }));
    expect(text(h, "footer > *")).toEqual(["0f3c9a1"]);
    expect(h.textContent).not.toContain("P2");
  });

  it("says why a card waits: proposed, dependency, landing, watching, question, block and retry", async () => {
    const at = "2026-12-22T04:00:00Z";
    const cases: [Item, Partial<Parameters<typeof Card>[0]>, string[]][] = [
      [item("A-1", { state: "proposed" }), {}, ["Proposed: not accepted yet"]],
      [item("A-2", { deps: ["A-8", "A-9"] }), { waitingOn: [{ id: "A-8", blocked: true }, { id: "A-9", blocked: false }] }, ["Waiting on A-8 (blocked) +1"]],
      [item("A-3", { state: "landing" }), {}, ["Landing"]],
      [item("A-4", { state: "watching" }), {}, ["Merged: watched for regressions"]],
      [item("A-5", { state: "blocked", block: { kind: "needs_input", reason: "Which prefix?", count: 1 }, questions: [{ seq: 1, text: "Which prefix?", at }] }), {}, ["Waiting for you", "Needs input Which prefix?"]],
      [item("A-6", { state: "blocked", block: { kind: "transient", reason: "502", count: 3 }, run_after: at }), {}, ["Transient 502", "Retries at"]],
    ];
    for (const [t, over, want] of cases) {
      const h = await card(t, over);
      for (const w of want) expect(h.textContent, t.id).toContain(w);
      act(() => root?.unmount());
    }
    const planned = await card(item("A-10", { kind: "idea", state: "watching" })); // its cards are at work, nothing is merged
    expect(planned.textContent).not.toContain("Merged");
    act(() => root?.unmount());
    const plain = await card(item("A-7", { state: "ready" }));
    expect(plain.querySelector(".status-line, .card-err, .waiting-badge")).toBeNull();
  });

  it("says until when your ok holds, that it ended, and that a session Ultron opened is on it", async () => {
    const now = Date.now();
    const until = (ms: number) => new Date(now + ms).toISOString();
    const lines = async (t: Item, over: Partial<Parameters<typeof Card>[0]> = {}) => {
      const h = await card(t, { now, ...over });
      const got = text(h, ".status-line, .ok-none");
      act(() => root?.unmount());
      return got;
    };
    const live = item("A-1", { state: "ready", lane_until: until(3_600_000) });
    expect(await lines(live)).toEqual([expect.stringMatching(/^Your ok until \w{3} \d\d:\d\d$/)]);
    expect(await lines(live, { now: now + 3_600_000 })).toEqual([expect.stringMatching(/^Your ok ended /)]);
    expect(await lines(item("A-2", { state: "ready" }))).toEqual(["No ok from you yet"]);
    expect(await lines(item("A-3", { state: "running" }))).toEqual([]);
    expect(await lines(item("A-3", { state: "running" }), { opened: true })).toEqual(["A session Ultron opened is on it"]);
  });

  it("puts a question for you under the title, once", async () => {
    const h = await card(item("A-5", { state: "blocked", block: { kind: "needs_input", reason: "Which prefix?", count: 1 }, questions: [{ seq: 1, text: "Which prefix?", at: "2026-12-22T04:00:00Z" }] }));
    expect(h.querySelector("h3 + .card-ask")?.textContent).toBe("Waiting for youNeeds input Which prefix?");
    expect(h.textContent?.split("Which prefix?")).toHaveLength(2);
  });

  it("shows an epic with its progress, and links a source only when it has a web url", async () => {
    let h = await card(item("APP-E", { kind: "epic" }), { epicProgress: { done: 2, total: 5 } });
    expect(h.querySelector("article.task.epic progress")?.getAttribute("value")).toBe("2");
    expect(h.textContent).toContain("2 of 5 done");
    act(() => root?.unmount());
    h = await card(item("APP-2", { source: { kind: "issue", url: "https://example.com/2" } }));
    expect(h.querySelector('a[target="_blank"]')?.getAttribute("href")).toBe("https://example.com/2");
    act(() => root?.unmount());
    h = await card(item("APP-3", { source: { kind: "issue", url: "javascript:alert(1)" } }));
    expect(h.querySelector(".chips-row a")).toBeNull();
    expect(h.textContent).toContain("issue");
  });
});

const ITEMS = [
  item("APP-E", { kind: "epic", state: "running" }),
  item("APP-1", { parent: "APP-E", state: "ready", priority: 2, order: 1 }),
  item("APP-2", { parent: "APP-E", state: "ready", priority: 0, order: 2, title: "Redirect loop guard" }),
  item("BOT-1", { project_slug: "demo-bot", state: "done" }),
];
const NO_RUN = { now: Date.now(), opened: new Set<string>(), working: new Set<string>(), onRun: () => {} };
const ids = (h: HTMLElement, sel = ".task") => [...h.querySelectorAll(sel)].map((e) => e.getAttribute("data-id"));

describe("Board", () => {
  it("draws six columns and queues Ready by priority", async () => {
    const h = await mount(<Board items={ITEMS} scope="all" projects={["demo-app", "demo-bot"]} onScope={() => {}} {...NO_RUN} />);
    expect(text(h, ".board > section.col h2")).toEqual(["Backlog", "Ready", "Running", "Review", "Blocked", "Done"]);
    expect(ids(h, ".col-ready .task")).toEqual(["APP-2", "APP-1"]);
    expect(h.querySelector(".col-ready .count")?.textContent).toBe("2");
    expect(h.querySelector(".col-backlog .col-empty")).not.toBeNull();
    expect(h.querySelector('[data-id="APP-1"] .epic-line')?.textContent).toBe("Title of APP-E");
    expect(h.querySelector('[data-id="APP-E"] progress')?.getAttribute("max")).toBe("2");
  });

  it("names the project on every card only when it shows all of them", async () => {
    let h = await mount(<Board items={ITEMS} scope="all" projects={["demo-app", "demo-bot"]} onScope={() => {}} {...NO_RUN} />);
    expect(h.querySelector('[data-id="BOT-1"] .proj-link')?.getAttribute("href")).toBe("#/kanban/demo-bot");
    expect(h.querySelectorAll(".proj-link")).toHaveLength(ITEMS.length);
    act(() => root?.unmount());
    h = await mount(<Board items={ITEMS.slice(0, 3)} scope="demo-app" projects={["demo-app", "demo-bot"]} onScope={() => {}} {...NO_RUN} />);
    expect(h.querySelectorAll(".proj-link")).toHaveLength(0);
  });

  it("narrows by search and clears", async () => {
    const h = await mount(<Board items={ITEMS} scope="all" projects={["demo-app"]} onScope={() => {}} {...NO_RUN} />);
    const box = h.querySelector<HTMLInputElement>('input[type="search"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(box, "redirect");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(ids(h)).toEqual(["APP-2"]);
    const clear = [...h.querySelectorAll("button")].find((b) => b.textContent?.startsWith("Clear"))!;
    expect(clear.textContent).toBe("Clear · 1 shown");
    await act(async () => clear.click());
    expect(ids(h)).toHaveLength(ITEMS.length);
  });

  it("groups a column under its epics and picks a project from the menu", async () => {
    const picked: string[] = [];
    const h = await mount(<Board items={ITEMS} scope="all" projects={["demo-app", "demo-bot"]} onScope={(s) => picked.push(s)} {...NO_RUN} />);
    const button = (name: string) => [...h.querySelectorAll("button")].find((b) => b.textContent?.startsWith(name))!;
    await act(async () => button("Group by epic").click());
    expect(text(h, ".col-ready .epic-head .ref")).toEqual(["APP-E"]);
    expect(h.querySelector(".col-done .epic-head")?.textContent).toBe("No epic");
    expect(h.querySelector(".epic-line")).toBeNull();
    await act(async () => button("Project").click());
    await act(async () => [...h.querySelectorAll<HTMLElement>('[role="option"]')].find((o) => o.textContent === "demo-bot")!.click());
    expect(picked).toEqual(["demo-bot"]);
  });
});

describe("BoardView", () => {
  it("marks the card whose run is at work, and opens a run the live state does not hold", async () => {
    const now = new Date().toISOString();
    const rows = [item("APP-1", { state: "running", agent: "frontend-dev", run_id: "r-live" }), item("APP-2", { state: "running", agent: "main", run_id: "r-idle" }), item("APP-3", { state: "done", agent: "reviewer", run_id: "r-old" })];
    const live = [run("r-live", { last_seen: now }), run("r-idle", { status: "idle", last_seen: now })];
    const asked: string[] = [];
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      subscribe: () => () => {},
      listRuns: () => Promise.resolve({ runs: live, next: null }),
      getBoard: () => Promise.resolve({ items: rows, cut: [] }),
      getRun: (id) => { asked.push(id); return id === "r-old" ? Promise.resolve(run(id, { agent: "reviewer", item: "APP-3", status: "done", ended_at: now })) : Promise.reject(new Error("gone")); },
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="all" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    expect([...h.querySelectorAll(".agent-live")].map((e) => e.closest(".task")?.getAttribute("data-id"))).toEqual(["APP-1"]);
    await act(async () => h.querySelector<HTMLButtonElement>('[data-id="APP-3"] .card-run')?.click());
    await wait(5);
    expect(asked).toEqual(["r-old"]);
    expect(h.querySelector("dialog h2")?.textContent).toBe("reviewer");
    expect(h.querySelector('[data-field="Item"]')?.textContent).toBe("APP-3");
    await act(async () => h.querySelector("dialog")?.close());
    expect(h.querySelector("dialog")).toBeNull();
  });

  it("says so when a card's run cannot be read", async () => {
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      getBoard: () => Promise.resolve({ items: [item("APP-3", { state: "done", agent: "reviewer", run_id: "r-old" })], cut: [] }),
      getRun: () => Promise.reject(new Error("gone")),
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="all" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    await act(async () => h.querySelector<HTMLButtonElement>(".card-run")?.click());
    expect(h.querySelector('[role="alert"]')?.textContent).toBe("Could not read the run: gone");
  });

  it("keeps the last board when a refresh fails, and says so", async () => {
    // The test decides when the brain goes away, so no assertion races the refresh timer.
    const brain = { down: false, calls: 0 };
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      getBoard: (scope) => {
        brain.calls++;
        return brain.down ? Promise.reject(new Error("brain unreachable")) : Promise.resolve({ items: scope === "demo-app" ? ITEMS.slice(0, 3) : [], cut: ["limit"] });
      },
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="demo-app" refreshMs={10} /></LiveProvider>);
    await wait(5);
    expect(ids(h)).toHaveLength(3);
    expect([...h.querySelectorAll(".board-count")].map((e) => e.textContent)).toEqual(["2 tasks · 2 queued", "Open tasks past the list's limit are not shown"]);
    expect(h.querySelector(".board-stale")).toBeNull();
    brain.down = true;
    const before = brain.calls;
    for (let i = 0; i < 100 && !(brain.calls > before && h.querySelector(".board-stale")); i++) await wait(10);
    expect(ids(h)).toHaveLength(3);
    expect(h.querySelector(".board-stale")?.textContent).toMatch(/^Not refreshed: brain unreachable\. Last answer under a minute ago\.$/);
  });

  it("says so when the first load fails, and offers an empty state for an empty brain", async () => {
    const failing: UltronAdapter = { ...createMockAdapter(), getBoard: () => Promise.reject(new Error("no board")) };
    let h = await mount(<LiveProvider adapter={failing}><BoardView scope="all" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    expect(h.querySelector('[role="alert"]')?.textContent).toBe("no board");
    expect(h.querySelector(".picker")?.textContent).toContain("Project"); // the way out of a filter that fails
    expect(h.querySelector(".board")).toBeNull();
    act(() => root?.unmount());
    const empty: UltronAdapter = { ...createMockAdapter(), getBoard: () => Promise.resolve({ items: [], cut: [] }) };
    h = await mount(<LiveProvider adapter={empty}><BoardView scope="all" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    expect(h.querySelector(".empty-state h2")?.textContent).toBe("No items yet");
  });

  it("merges a project's two spellings, lists no name without a board, and asks in lower case", async () => {
    const asked: string[] = [];
    const base = createMockAdapter();
    const adapter: UltronAdapter = {
      ...base,
      listProjects: async () => { const p = (await base.listProjects())[0]!; return [{ ...p, slug: "Demo-App" }, { ...p, slug: "_other" }]; },
      getBoard: (s) => { asked.push(s); return Promise.resolve({ items: ITEMS.slice(0, 1), cut: [] }); },
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="Demo-App" refreshMs={10_000} /></LiveProvider>);
    await wait(400); // the mock answers projects after its own latency
    expect(asked).toEqual(["demo-app"]);
    act(() => h.querySelector<HTMLButtonElement>(".picker")?.click());
    expect(text(h, '[role="option"]')).toEqual(["All", "demo-app"]);
    act(() => root?.unmount());
    const other = await mount(<LiveProvider adapter={adapter}><BoardView scope="_other" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    expect(asked).toEqual(["demo-app"]);
    expect(other.querySelector('[role="status"]')?.textContent).toContain('"Outside projects" has no board');
    expect(other.querySelector(".picker")).not.toBeNull();
  });

  it("asks for a run again when its agent is pressed after a failed read", async () => {
    let asked = 0;
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      subscribe: () => () => {},
      listRuns: () => Promise.resolve({ runs: [], next: null }),
      getBoard: () => Promise.resolve({ items: [item("APP-7", { state: "review", agent: "backend-dev", run_id: "r9" })], cut: [] }),
      getRun: () => (asked++ ? Promise.resolve(run("r9", { agent: "backend-dev" })) : Promise.reject(new Error("down"))),
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="all" refreshMs={10_000} /></LiveProvider>);
    await wait(5);
    const press = async () => { await act(async () => h.querySelector<HTMLButtonElement>(".card-run")?.click()); await wait(5); };
    await press();
    expect(text(h, '[role="alert"]')).toEqual(["Could not read the run: down"]);
    await press();
    expect(asked).toBe(2);
    expect(h.querySelector('[role="alert"]')).toBeNull();
    expect(h.querySelector(".run-drawer h2")?.textContent).toBe("backend-dev");
  });

  it("never has two board requests in flight", async () => {
    const open: ((p: { items: Item[]; cut: [] }) => void)[] = [];
    const adapter: UltronAdapter = { ...createMockAdapter(), getBoard: () => new Promise((r) => open.push(r)) };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="all" refreshMs={5} /></LiveProvider>);
    await wait(60);
    expect(open).toHaveLength(1);
    await act(async () => open[0]?.({ items: ITEMS.slice(0, 2), cut: [] }));
    await wait(60);
    expect(open).toHaveLength(2);
    expect(ids(h)).toHaveLength(2);
  });
});

describe("BoardView, a session Ultron opened", () => {
  it("reads the holder of each running task once per move, and says nothing of one it could not read", async () => {
    const asked: string[] = [];
    const running = (id: string, holder: string, updated_at = "2026-12-22T04:00:00Z") => ({ id, holder, updated_at });
    let rows = [running("A-1", "lane-1a2b3c4d"), running("A-2", "r1"), running("A-3", "lane-1a2b3c4d")];
    let down = true;
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      subscribe: () => () => {},
      listRuns: () => Promise.resolve({ runs: [], next: null }),
      getBoard: () => Promise.resolve({ items: [item("A-9", { state: "ready" }), ...rows.map((r) => item(r.id, { state: "running", updated_at: r.updated_at }))], cut: [] }),
      getItem: (id) => {
        asked.push(id);
        if (id === "A-3" && down) return Promise.reject(new Error("down"));
        const at = "2026-12-22T04:00:00Z";
        return Promise.resolve(toDetail({ id, title: id, project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "running", events: [{ seq: 1, op: "claim", by: "agent", channel: "api", at, data: { holder: rows.find((r) => r.id === id)?.holder } }] }));
      },
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="demo-app" refreshMs={20} /></LiveProvider>);
    const said = () => [...h.querySelectorAll(".task")].filter((c) => c.querySelector(".status-line.session")).map((c) => c.getAttribute("data-id"));
    await wait(70);
    expect(said()).toEqual(["A-1"]);
    down = false;
    await wait(70);
    expect(said()).toEqual(["A-1", "A-3"]);
    expect([asked.filter((x) => x === "A-1").length, asked.filter((x) => x === "A-2").length, asked.includes("A-9")]).toEqual([1, 1, false]);
    rows = [running("A-1", "r2", "2026-12-22T05:00:00Z"), ...rows.slice(1)]; // it moved: someone else claimed it
    await wait(70);
    expect(said()).toEqual(["A-3"]);
  });

  it("does not name a holder from an earlier answer once the task moved and a read is still pending", async () => {
    const at = "2026-12-22T04:00:00Z";
    let rows = [item("A-1", { state: "running", updated_at: at })];
    const holders: Record<string, string> = { "A-1": "lane-1a2b3c4d" };
    const adapter: UltronAdapter = {
      ...createMockAdapter(),
      subscribe: () => () => {},
      listRuns: () => Promise.resolve({ runs: [], next: null }),
      getBoard: () => Promise.resolve({ items: rows, cut: [] }),
      getItem: (id) => id === "A-2" ? new Promise(() => {}) : Promise.resolve(toDetail({ id, title: id, project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "running", events: [{ seq: 1, op: "claim", by: "agent", channel: "api", at, data: { holder: holders[id] } }] })),
    };
    const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="demo-app" refreshMs={20} /></LiveProvider>);
    const said = () => [...h.querySelectorAll(".task")].filter((c) => c.querySelector(".status-line.session")).map((c) => c.getAttribute("data-id"));
    await wait(70);
    expect(said()).toEqual(["A-1"]);
    rows = [item("A-1", { state: "running", updated_at: at }), item("A-2", { state: "running", updated_at: at })]; // A-2's read never ends
    await wait(70);
    rows = [item("A-1", { state: "review", updated_at: "2026-12-22T05:00:00Z" }), rows[1]!];
    await wait(70);
    holders["A-1"] = "r2";
    rows = [item("A-1", { state: "running", updated_at: "2026-12-22T06:00:00Z" }), rows[1]!]; // claimed again by someone else
    await wait(70);
    expect(said()).toEqual([]);
  });
});

describe("BoardView, an ok that ends while the page is open", () => {
  it("moves the card, the panel and its actions from your ok to its end", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "setTimeout", "clearTimeout", "Date"] });
    try {
      const lane_until = new Date(Date.now() + 10 * 60_000).toISOString();
      const row = { state: "ready", lane_until };
      const adapter: UltronAdapter = {
        ...createMockAdapter(),
        subscribe: () => () => {},
        listRuns: () => Promise.resolve({ runs: [], next: null }),
        getBoard: () => Promise.resolve({ items: [item("APP-1", row)], cut: [] }),
        getItem: () => Promise.resolve(toDetail({ id: "APP-1", title: "APP-1", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "ready", lane_until, events: [] })),
      };
      const h = await mount(<LiveProvider adapter={adapter}><BoardView scope="demo-app" item="APP-1" refreshMs={3_600_000} /></LiveProvider>);
      const tick = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
      const read = () => [h.querySelector(".task .status-line")?.textContent?.split(" ").slice(0, 3).join(" "), h.querySelector(".panel-ok")?.textContent?.split(" ").slice(0, 3).join(" "), [...h.querySelectorAll(".item-actions-row button")].map((b) => b.textContent).join()];
      await tick(5);
      expect(read()).toEqual(["Your ok until", "Your ok until", "Take back your ok,Stop Ultron,Change priority,Drop"]);
      await tick(20 * 60_000);
      expect(read()).toEqual(["Your ok ended", "Your ok ended", "Give your ok,Change priority,Drop"]);
    } finally {
      vi.useRealTimers();
    }
  });
});
