/// <reference types="node" />
import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./adapter";
import { getEventListeners } from "node:events";
import { CLIENT_HEADER, createHttpAdapter, parseEvent, relativeBase, runQuery, sleep } from "./http";
import type { TokenStore } from "./token";
import { validToken } from "./token";
import { loadSnapshot } from "../lib/sync";

type Fetch = typeof globalThis.fetch;
const TOKEN = "tok_0123456789abcdef";
const HIS = "ult_" + "owner_test";

function memTokens(t: string | null): TokenStore & { value: string | null } {
  const s = { value: t, get: () => s.value, set: (v: string) => void (s.value = v), clear: () => void (s.value = null) };
  return s;
}

const envelope = (status: number, code: string, message: string, headers?: HeadersInit) =>
  Response.json({ error: { code, message }, request_id: "req_1" }, { status, headers });

describe("http adapter", () => {
  it("sends bearer + client header, same origin; unwraps the projects envelope", async () => {
    const spy = vi.fn<Fetch>(async () => Response.json({ projects: [{ slug: "demo-app", host: "mac-1" }] }));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy });
    expect(await a.listProjects()).toEqual([{ slug: "demo-app", host: "mac-1" }]);
    const [url, init] = spy.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("/v1/projects");
    const h = init.headers as Headers;
    expect(h.get("Authorization")).toBe(`Bearer ${TOKEN}`);
    expect(h.get(CLIENT_HEADER)).toBe("web");
    expect(init.credentials).toBe("omit");
  });
  it("puts the client header on every request there is, and never the agent's token on what only the owner may do", async () => {
    const spy = vi.fn<Fetch>(async (url) => Response.json(String(url).startsWith("/v1/board") ? [] : { events: [] }));
    const owner = memTokens(null);
    const a = createHttpAdapter({ owner, tokens: memTokens(TOKEN), fetch: spy });
    const calls: { [K in Exclude<keyof typeof a, "kind">]: () => unknown } = {
      listProjects: () => a.listProjects(), getProject: () => a.getProject("p"), listRuns: () => a.listRuns(), getRun: () => a.getRun("r"),
      getLimits: () => a.getLimits(), getBoard: () => a.getBoard("all"), getItem: () => a.getItem("APP-7"), subscribe: () => a.subscribe(() => {})(),
      ownerSession: () => a.ownerSession(), openOwner: () => a.openOwner("c0de"), closeOwner: () => a.closeOwner(),
      answerItem: () => a.answerItem("APP-7", "yes", 3), sendIdea: () => a.sendIdea("demo-app", "An idea"),
    };
    const seen: Record<string, unknown[]> = {};
    for (const [name, call] of Object.entries(calls)) {
      spy.mockClear();
      owner.set(name === "ownerSession" || name === "closeOwner" ? HIS : "");
      if (!owner.get()) owner.clear();
      await call();
      expect(spy, name).toHaveBeenCalledTimes(1);
      const [url, init] = spy.mock.calls[0] as unknown as [string, RequestInit];
      const h = init.headers as Headers;
      expect(h.get(CLIENT_HEADER), name).toBe("web");
      seen[name] = [init.method ?? "GET", url, init.body, h.get("Authorization")];
    }
    expect(seen.answerItem).toEqual(["POST", "/v1/items/APP-7/answer", '{"answer":"yes","question":3}', null]);
    expect(seen.sendIdea).toEqual(["POST", "/v1/ideas", '{"project":"demo-app","text":"An idea"}', null]);
    expect(seen.openOwner).toEqual(["POST", "/v1/owner/session", '{"code":"c0de"}', null]);
    expect(seen.closeOwner).toEqual(["DELETE", "/v1/owner/session", undefined, `Bearer ${HIS}`]);
    expect(seen.ownerSession).toEqual(["GET", "/v1/owner/session", undefined, `Bearer ${HIS}`]);
    expect(seen.getItem).toEqual(["GET", "/v1/items/APP-7", undefined, `Bearer ${TOKEN}`]);
  });
  it("keeps the token of the link, reads by it before the agent's, and forgets it on the way out", async () => {
    const [tokens, owner] = [memTokens(TOKEN), memTokens(null)];
    const spy = vi.fn<Fetch>(async () => Response.json({ token: HIS, until: "2026-04-02T03:04:05Z" }));
    const a = createHttpAdapter({ tokens, owner, fetch: spy });
    await a.openOwner("c0de");
    expect(owner.get()).toBe(HIS);
    const by = () => ((spy.mock.lastCall as unknown as [string, RequestInit])[1].headers as Headers).get("Authorization");
    spy.mockImplementation(async () => Response.json([]));
    await a.getBoard("all");
    expect(by()).toBe(`Bearer ${HIS}`);
    spy.mockRejectedValue(new TypeError("Failed to fetch"));
    await expect(a.closeOwner()).rejects.toThrow();
    expect([by(), owner.get(), tokens.get()]).toEqual([`Bearer ${HIS}`, null, TOKEN]);
    spy.mockClear();
    await a.closeOwner();
    expect([await a.ownerSession(), spy.mock.calls.length]).toEqual([{ owner: false }, 0]);
  });
  it("keeps both tokens when a send is refused, and drops the one a refused read carried", async () => {
    const [tokens, owner] = [memTokens(TOKEN), memTokens(HIS)];
    const onUnauthorized = vi.fn();
    const a = createHttpAdapter({ tokens, owner, onUnauthorized, fetch: async () => envelope(401, "unauthorized", "no") });
    await expect(a.answerItem("APP-7", "yes", 3)).rejects.toMatchObject({ status: 401 });
    await expect(a.openOwner("old")).rejects.toMatchObject({ status: 401 });
    expect([tokens.get(), owner.get(), onUnauthorized.mock.calls.length]).toEqual([TOKEN, HIS, 0]);
    await expect(a.getLimits()).rejects.toMatchObject({ status: 401 });
    expect([tokens.get(), owner.get()]).toEqual([TOKEN, null]);
    await expect(a.getLimits()).rejects.toMatchObject({ status: 401 });
    expect([tokens.get(), onUnauthorized.mock.calls]).toEqual([null, [["owner"], ["agent"]]]);
  });
  it("drops his token when the brain does not know it any more, not one that another tab just got", async () => {
    const owner = memTokens(HIS);
    const onUnauthorized = vi.fn();
    let between = () => {};
    const a = createHttpAdapter({ tokens: memTokens(null), owner, onUnauthorized, fetch: async () => (between(), Response.json({ owner: false })) });
    between = () => owner.set("ult_owner_new");
    expect((await a.ownerSession()).owner).toBe(false);
    expect(owner.get()).toBe("ult_owner_new");
    between = () => {};
    await a.ownerSession();
    expect([owner.get(), onUnauthorized.mock.lastCall]).toEqual([null, ["owner"]]);
  });
  it("goes on with the agent's token when his stream ends for good", async () => {
    const [tokens, owner] = [memTokens(TOKEN), memTokens(HIS)];
    const by: (string | null)[] = [];
    const a = createHttpAdapter({ tokens, owner, fetch: async (_, init) => {
      by.push((init?.headers as Headers).get("Authorization"));
      return by.length === 1 ? envelope(401, "unauthorized", "no") : new Response(new ReadableStream());
    } });
    const opened = await new Promise<string>((done) => { const stop = a.subscribe(() => {}, (s) => s !== "connecting" && (done(s), queueMicrotask(() => stop()))); });
    expect([opened, by]).toEqual(["open", [`Bearer ${HIS}`, `Bearer ${TOKEN}`]]);
  });
  it("asks for one project by name and says when rows were left out", async () => {
    const rows = [
      { id: "APP-1", title: "a", project_slug: "demo-app", column: "todo", agent: null, tokens: 0, run_id: null },
      { id: "BOT-1", title: "b", project_slug: "demo-bot", column: "wip", agent: null, tokens: 0, run_id: null },
    ];
    const spy = vi.fn<Fetch>(async (u) => String(u).includes("project=") ? Response.json(rows.slice(1), { headers: { "X-Ultron-Truncated": "done" } }) : Response.json(rows));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy });
    const all = await a.getBoard("all");
    expect(all.cut).toEqual([]);
    expect(all.items.map((t) => `${t.id}:${t.column}`)).toEqual(["APP-1:ready", "BOT-1:running"]);
    const one = await a.getBoard("demo-bot");
    expect(one.items.map((t) => t.id)).toEqual(["BOT-1"]);
    expect(one.cut).toEqual(["done"]);
    expect(spy.mock.calls.map((c) => String(c[0]))).toEqual(["/v1/board", "/v1/board?project=demo-bot"]);
  });
  it("reads one item with its journal, and keeps only web links", async () => {
    const row = {
      id: "APP-1", title: "a", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "dropped", pr_url: "javascript:alert(1)",
      source: { kind: "issue", external_id: "7", url: "https://example.com/7" }, checks: null, events: [{ seq: 3, op: "drop", by: "operator", channel: "api", at: "2026-12-17T10:00:00Z", data: null }],
    };
    const spy = vi.fn<Fetch>(async () => Response.json(row));
    const t = await createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy }).getItem("APP-1");
    expect(String(spy.mock.calls[0]?.[0])).toBe("/v1/items/APP-1");
    expect(t).toMatchObject({ state: "dropped", column: null, prUrl: null, sourceId: "7", checks: [], source: { kind: "issue", url: "https://example.com/7" } });
    expect(t.events).toEqual([{ seq: 3, op: "drop", by: "operator", at: Date.parse("2026-12-17T10:00:00Z"), data: {} }]);
  });
  it("takes one run out of its detail", async () => {
    const spy = vi.fn<Fetch>(async () => Response.json({ run: { id: "a/b" }, cwd: null, events: [] }));
    expect(await createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy }).getRun("a/b")).toEqual({ id: "a/b" });
    expect(String(spy.mock.calls[0]?.[0])).toBe("/v1/runs/a%2Fb");
  });
  it("asks for a board in lower case, and never for a name the route refuses", async () => {
    const spy = vi.fn<Fetch>(async () => Response.json([], { headers: { "X-Ultron-Truncated": "limit,done" } }));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy });
    expect((await a.getBoard("Demo-App")).cut).toEqual(["limit", "done"]);
    await expect(a.getBoard("_other")).rejects.toThrow("has no board");
    expect(spy.mock.calls.map((c) => String(c[0]))).toEqual(["/v1/board?project=demo-app"]);
  });

  it("gives up on a brain that accepts and never answers", async () => {
    const hang: Fetch = (_u, init) => new Promise((_, no) => init?.signal?.addEventListener("abort", () => no(init.signal?.reason)));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: hang, timeoutMs: 5 });
    await expect(a.getLimits(new AbortController().signal)).rejects.toThrow("the brain did not answer in time");
  });

  it("gives up in the same words on a brain that stops halfway through a body", async () => {
    const half: Fetch = async (_u, init) => new Response(new ReadableStream({
      start(c) {
        c.enqueue(new TextEncoder().encode('{"meters":'));
        init?.signal?.addEventListener("abort", () => c.error(init.signal?.reason));
      },
    }));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: half, timeoutMs: 5 });
    await expect(a.getLimits(new AbortController().signal)).rejects.toThrow("the brain did not answer in time");
    const gone = new AbortController();
    const left = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: half }).getLimits(gone.signal);
    gone.abort();
    await expect(left).rejects.toMatchObject({ name: "AbortError" });
  });

  it("defaults null lists to empty ones", async () => {
    const bodies: Record<string, unknown> = {
      "/v1/projects": { projects: null },
      "/v1/board": null,
      "/v1/runs": null,
      "/v1/projects/demo-app": { project: { slug: "demo-app" }, sessions: null, tool_runs: null },
    };
    const spy = vi.fn<Fetch>(async (u) => Response.json(bodies[String(u)]));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy });
    expect(await a.listProjects()).toEqual([]);
    expect(await a.getBoard("all")).toEqual({ items: [], cut: [] });
    expect(await a.listRuns()).toEqual({ runs: [], next: null });
    expect(await a.getProject("demo-app")).toMatchObject({ sessions: [], tool_runs: [] });
  });
  it("the first load asks only for what a screen shows, so spend cannot take Home down", async () => {
    const body: Record<string, unknown> = { "/v1/projects": { projects: [] }, "/v1/runs": [], "/v1/limits": { meters: [] } };
    const spy = vi.fn<Fetch>(async (u) => {
      const v = body[String(u).split("?")[0]!];
      return v ? Response.json(v) : envelope(500, "internal", "db down");
    });
    await expect(loadSnapshot(createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy }))).resolves.toMatchObject({ runs: [], projects: [] });
    expect(spy.mock.calls.map((c) => String(c[0])).sort()).toEqual(["/v1/limits", "/v1/projects", "/v1/runs?limit=200", "/v1/runs?live=1&limit=200"]);
  });
  it("builds run queries the brain accepts and encodes slugs", async () => {
    expect(runQuery({ project: "demo-app", status: "idle", q: "  APP-50 ", limit: 50 })).toBe("?project=demo-app&status=idle&q=APP-50&limit=50");
    expect(runQuery({ q: "   " })).toBe("");
    expect(runQuery({ status: "killed" })).toBe("?status=killed");
    expect(runQuery({ limit: 300, live: true, cursor: "c2" })).toBe("?live=1&limit=200&cursor=c2");
    const spy = vi.fn<Fetch>(async () => Response.json({}));
    await createHttpAdapter({ owner: memTokens(null), tokens: memTokens(null), fetch: spy }).getProject("a/b");
    expect(spy.mock.calls[0]?.[0]).toBe("/v1/projects/a%2Fb");
  });
  it("pages runs with the X-Next-Cursor header", async () => {
    const spy = vi.fn<Fetch>(async () => Response.json([{ id: "r1" }], { headers: { "X-Next-Cursor": "abc" } }));
    const a = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy });
    expect(await a.listRuns({ limit: 1 })).toEqual({ runs: [{ id: "r1" }], next: "abc" });
    await a.listRuns({ limit: 1, cursor: "abc" });
    expect(spy.mock.calls[1]?.[0]).toBe("/v1/runs?limit=1&cursor=abc");
  });
  it("maps the error envelope to code + message", async () => {
    const spy = vi.fn<Fetch>(async () => envelope(400, "invalid_query", 'unknown parameter "x"'));
    const err = await createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy }).listRuns().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 400, code: "invalid_query", message: 'unknown parameter "x"', requestId: "req_1" });
  });
  it("401 clears the token and asks for a new one", async () => {
    const tokens = memTokens(TOKEN);
    const onUnauthorized = vi.fn();
    const spy = vi.fn<Fetch>(async () => envelope(401, "unauthorized", "bad token"));
    const err = await createHttpAdapter({ owner: memTokens(null), tokens, fetch: spy, onUnauthorized }).getLimits().catch((e: unknown) => e);
    expect(err).toMatchObject({ status: 401, code: "unauthorized", message: "bad token" });
    expect(tokens.value).toBeNull();
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });
  it("accepts only same-origin path bases", () => {
    expect(relativeBase(undefined)).toBe("");
    expect(relativeBase("/ultron")).toBe("/ultron");
    for (const bad of ["https://evil.test", "//evil.test", "/\\evil.test", "evil.test", "/a/", "javascript:x"]) {
      expect(() => createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), baseUrl: bad })).toThrow(/same-origin/);
    }
  });
  it("validates tokens", () => {
    expect(validToken("short")).toBe(false);
    expect(validToken(TOKEN)).toBe(true);
    expect(validToken("tok_0123456789ab def")).toBe(false);
  });
});

describe("stream", () => {
  const sse = (body: string) => new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
  const started = '{"type":"run.started","at":"t","run":{"id":"r1"}}';

  it("reads /v1/stream with the bearer; skips comments, unknown and malformed frames; no Last-Event-ID", async () => {
    const body = `: connected\nretry: 3000\n\nid: 1\ndata: ${started}\n\n: ping\n\nid: 2\ndata: {"type":"session.renamed","at":"t"}\n\nid: 3\ndata: not json\n\n`;
    const urls: string[] = [];
    const spy = vi.fn<Fetch>(async (u, init) => {
      urls.push(String(u));
      expect((init?.headers as Headers).get("Accept")).toBe("text/event-stream");
      expect((init?.headers as Headers).get("Authorization")).toBe(`Bearer ${TOKEN}`);
      return sse(urls.length === 1 ? body : "");
    });
    const events: unknown[] = [];
    const states: string[] = [];
    vi.useFakeTimers();
    try {
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: () => 1 })
        .subscribe((e) => events.push(e), (s) => states.push(s));
      // The brain's "retry: 3000" sets the reconnect delay.
      await vi.advanceTimersByTimeAsync(2_900);
      expect(urls).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(200);
      expect(urls).toHaveLength(2);
      close();
    } finally {
      vi.useRealTimers();
    }
    expect(urls[0]).toBe("/v1/stream");
    expect(events).toEqual([JSON.parse(started)]);
    expect(states.slice(0, 3)).toEqual(["connecting", "open", "retrying"]);
    expect((spy.mock.calls[1]?.[1]?.headers as Headers).get("Last-Event-ID")).toBeNull();
  });
  it("401 on the stream closes it and asks for a token", async () => {
    const onUnauthorized = vi.fn();
    const spy = vi.fn<Fetch>(async () => envelope(401, "unauthorized", "bad token"));
    const states: string[] = [];
    createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, onUnauthorized }).subscribe(() => undefined, (s) => states.push(s));
    await vi.waitFor(() => expect(states.at(-1)).toBe("closed"));
    expect(spy).toHaveBeenCalledOnce();
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });
  it("503 too_many_streams backs off for Retry-After before retrying", async () => {
    vi.useFakeTimers();
    try {
      let calls = 0;
      const spy = vi.fn<Fetch>(async () => (++calls === 1 ? envelope(503, "too_many_streams", "stream subscriber limit reached", { "Retry-After": "5" }) : sse("")));
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: () => 10 }).subscribe(() => undefined);
      await vi.advanceTimersByTimeAsync(4_900);
      expect(calls).toBe(1);
      await vi.advanceTimersByTimeAsync(110);
      expect(calls).toBeGreaterThanOrEqual(2);
      close();
    } finally {
      vi.useRealTimers();
    }
  });
  it("503 too_many_streams reports busy, never retrying", async () => {
    vi.useFakeTimers();
    try {
      const states: string[] = [];
      const spy = vi.fn<Fetch>(async () => envelope(503, "too_many_streams", "stream subscriber limit reached", { "Retry-After": "5" }));
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: () => 10 }).subscribe(() => undefined, (s) => states.push(s));
      await vi.advanceTimersByTimeAsync(12_000);
      close();
      expect(states).toContain("busy");
      expect(states).not.toContain("retrying");
    } finally {
      vi.useRealTimers();
    }
  });
  it("a 503 without the too_many_streams code is retrying, never busy", async () => {
    vi.useFakeTimers();
    try {
      const states: string[] = [];
      const spy = vi.fn<Fetch>(async () => envelope(503, "unavailable", "database is down", { "Retry-After": "5" }));
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: () => 10 }).subscribe(() => undefined, (s) => states.push(s));
      await vi.advanceTimersByTimeAsync(12_000);
      close();
      expect(states).toContain("retrying");
      expect(states).not.toContain("busy");
    } finally {
      vi.useRealTimers();
    }
  });
  it("an open that carries no frame does not reset the backoff", async () => {
    vi.useFakeTimers();
    try {
      const attempts: number[] = [];
      const spy = vi.fn<Fetch>(async () => sse(": connected\n\n"));
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: (a) => (attempts.push(a), 1) }).subscribe(() => undefined);
      await vi.advanceTimersByTimeAsync(50);
      close();
      expect(attempts.slice(0, 4)).toEqual([0, 1, 2, 3]);
    } finally {
      vi.useRealTimers();
    }
  });
  it("a delivered frame resets the backoff", async () => {
    vi.useFakeTimers();
    try {
      const attempts: number[] = [];
      const spy = vi.fn<Fetch>(async () => sse(`id: 1\ndata: ${started}\n\n`));
      const close = createHttpAdapter({ owner: memTokens(null), tokens: memTokens(TOKEN), fetch: spy, backoffMs: (a) => (attempts.push(a), 1) }).subscribe(() => undefined);
      await vi.advanceTimersByTimeAsync(50);
      close();
      expect(attempts.slice(0, 3)).toEqual([0, 0, 0]);
    } finally {
      vi.useRealTimers();
    }
  });
  it("sleep leaves no abort listener behind once its timer fires", async () => {
    const ctrl = new AbortController();
    vi.useFakeTimers();
    try {
      const p = sleep(10, ctrl.signal);
      expect(getEventListeners(ctrl.signal, "abort")).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(10);
      await p;
    } finally {
      vi.useRealTimers();
    }
    expect(getEventListeners(ctrl.signal, "abort")).toHaveLength(0);
  });
  it("parseEvent drops frames without their payload", () => {
    expect(parseEvent('{"type":"run.started","at":"t"}')).toBeNull();
    expect(parseEvent('{"type":"run.started","at":"t","run":{}}')).toBeNull();
    expect(parseEvent('{"type":"tool.finished","at":"t","tool_run":{"id":"x"}}')).toBeNull(); // no screen reads it
    expect(parseEvent('{"type":"run.finished","at":"t","run_id":"x"}')).toMatchObject({ type: "run.finished" });
    expect(parseEvent("[]")).toBeNull();
    expect(parseEvent("null")).toBeNull();
  });
});
