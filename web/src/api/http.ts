import { ApiError, type StreamState, type UltronAdapter } from "./adapter";
import { SseParser } from "./sse";
import type { TokenKind, TokenStore } from "./token";
import { itemSlug } from "../lib/slug";
import { toCut, toDetail, toItems } from "./board";
import type { AgentRun, BoardItem, BoardItemDetail, Limits, OwnerSession, Project, ProjectDetail, RunFilter, StreamEvent } from "./types";

type FetchFn = typeof fetch;

export interface HttpAdapterOptions {
  /** The agent token. */
  tokens: TokenStore;
  /** The owner's, of `ultron board open`. */
  owner: TokenStore;
  /** Path prefix on this origin ("" or "/x"). Anything with a scheme or host is rejected: a token never leaves the origin. */
  baseUrl?: string;
  fetch?: FetchFn;
  /** A read was refused, and the token it carried is gone. */
  onUnauthorized?: (by: TokenKind) => void;
  backoffMs?: (attempt: number) => number;
  timeoutMs?: number;
}

// Custom header the brain requires on every call (CSRF/DNS-rebinding check).
export const CLIENT_HEADER = "X-Ultron-Client";
const TRUNCATED_HEADER = "X-Ultron-Truncated";
export const NEXT_CURSOR_HEADER = "X-Next-Cursor";
export const MAX_RUN_LIMIT = 200;
/** A request with no answer by then has failed: a silent brain must not read as "still loading". */
export const TIMEOUT_MS = 15_000;
/** The brain rejects a run search longer than this (service/read.go). */
export const MAX_RUN_Q = 64;

export function relativeBase(base: string | undefined): string {
  if (!base) return "";
  if (!/^(\/[A-Za-z0-9._~-]+)+$/.test(base)) throw new Error("baseUrl must be a same-origin path such as /ultron");
  return base;
}

/** Only the parameters /v1/runs accepts, each once. A value goes as it is: dropping a filter would show unfiltered runs. */
export function runQuery(f: RunFilter = {}): string {
  const p = new URLSearchParams();
  if (f.project) p.set("project", f.project);
  if (f.status) p.set("status", f.status);
  if (f.model) p.set("model", f.model);
  if (f.q?.trim()) p.set("q", f.q.trim());
  if (f.live) p.set("live", "1");
  if (f.limit) p.set("limit", String(Math.min(MAX_RUN_LIMIT, Math.max(1, Math.floor(f.limit)))));
  if (f.cursor) p.set("cursor", f.cursor);
  const s = p.toString();
  return s ? `?${s}` : "";
}

const EVENT_FIELD: Record<StreamEvent["type"], string> = {
  "run.started": "run",
  "run.progress": "run_id",
  "run.finished": "run_id",
  "limits.updated": "limits",
};

/** One SSE data payload → a known event, or null (malformed, unknown type, missing payload). */
export function parseEvent(data: string): StreamEvent | null {
  let v: unknown;
  try {
    v = JSON.parse(data);
  } catch {
    return null;
  }
  if (typeof v !== "object" || v === null) return null;
  const o = v as Record<string, unknown>;
  const field = typeof o.type === "string" && Object.hasOwn(EVENT_FIELD, o.type) ? EVENT_FIELD[o.type as StreamEvent["type"]] : null;
  if (!field || o[field] === undefined || (field === "run" && typeof (o.run as AgentRun | null)?.id !== "string")) return null;
  return o as unknown as StreamEvent;
}

export const defaultBackoff = (attempt: number) => Math.min(15_000, 1_000 * 2 ** attempt);

/** A stream that stayed open this long counts as healthy: the next drop retries from the start. */
const STABLE_MS = 10_000;

export function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const done = () => (clearTimeout(t), signal.removeEventListener("abort", done), resolve());
    const t = setTimeout(done, ms);
    signal.addEventListener("abort", done, { once: true });
  });
}

export function createHttpAdapter(opts: HttpAdapterOptions): UltronAdapter {
  const base = relativeBase(opts.baseUrl);
  const doFetch: FetchFn = opts.fetch ?? ((...a) => globalThis.fetch(...a));
  const backoff = opts.backoffMs ?? defaultBackoff;

  interface Signed { by: TokenKind; token: string | null; init: { headers: Headers; credentials: "omit" } }

  /** The owner's token, or the agent's when there is none. What only the owner may do never carries the agent's. */
  function signed(accept: string, ownerOnly: boolean, extra?: Record<string, string>): Signed {
    const h = new Headers({ Accept: accept, [CLIENT_HEADER]: "web", ...extra });
    const his = opts.owner.get();
    const agent = his || ownerOnly ? null : opts.tokens.get();
    const token = his ?? agent;
    if (token) h.set("Authorization", `Bearer ${token}`);
    return { by: agent ? "agent" : "owner", token, init: { headers: h, credentials: "omit" } };
  }

  /** Another tab may have put a new token there since: that one stays. */
  function refused({ by, token }: Signed): void {
    const kept = by === "owner" ? opts.owner : opts.tokens;
    if (kept.get() === token) kept.clear();
    opts.onUnauthorized?.(by);
  }

  // Envelope: {"error":{"code","message"},"request_id"}.
  /** `read`: what signed it, when a refusal means that the page may not read any more. */
  async function fail(res: Response, read?: Signed): Promise<never> {
    let code = "http_error";
    let message = res.statusText || `HTTP ${res.status}`;
    let requestId: string | undefined = res.headers.get("X-Request-Id") ?? undefined;
    try {
      const body = (await res.json()) as { error?: { code?: unknown; message?: unknown }; request_id?: unknown };
      if (typeof body.error?.code === "string") code = body.error.code;
      if (typeof body.error?.message === "string") message = body.error.message;
      if (typeof body.request_id === "string") requestId = body.request_id;
    } catch {
      // non-JSON error body: keep the status text
    }
    if (res.status === 401 && read) refused(read);
    throw new ApiError(res.status, code, message, requestId);
  }

  /** The body and the headers. The clock covers the body too: a brain may stop halfway through it. */
  async function request<T>(path: string, signal?: AbortSignal, owner?: { method: "GET" | "POST" | "DELETE"; body?: unknown }): Promise<{ body: T; headers: Headers }> {
    const sign = signed("application/json", !!owner, owner?.body === undefined ? undefined : { "Content-Type": "application/json" });
    const late = AbortSignal.timeout(opts.timeoutMs ?? TIMEOUT_MS);
    try {
      const res = await doFetch(`${base}${path}`, {
        ...sign.init, method: owner?.method ?? "GET", signal: signal ? AbortSignal.any([signal, late]) : late,
        ...(owner?.body !== undefined && { body: JSON.stringify(owner.body) }),
      });
      if (!res.ok) return await fail(res, owner ? undefined : sign);
      return { body: (res.status === 204 ? undefined : await res.json()) as T, headers: res.headers };
    } catch (e) {
      throw late.aborted && !signal?.aborted && !(e instanceof ApiError) ? new Error("the brain did not answer in time") : e;
    }
  }

  const get = async <T>(path: string, signal?: AbortSignal): Promise<T> => (await request<T>(path, signal)).body;

  return {
    kind: "http",
    // Defensive: a list the brain sends as null still renders as [].
    listProjects: async (s) => (await get<{ projects: Project[] | null }>("/v1/projects", s)).projects ?? [],
    async getProject(slug, s) {
      const d = await get<ProjectDetail>(`/v1/projects/${encodeURIComponent(slug)}`, s);
      return { ...d, sessions: d.sessions ?? [], tool_runs: d.tool_runs ?? [] };
    },
    async listRuns(f, s) {
      const res = await request<AgentRun[] | null>(`/v1/runs${runQuery(f)}`, s);
      return { runs: res.body ?? [], next: res.headers.get(NEXT_CURSOR_HEADER) || null };
    },
    getRun: async (id, s) => (await get<{ run: AgentRun }>(`/v1/runs/${encodeURIComponent(id)}`, s)).run,
    getLimits: (s) => get<Limits>("/v1/limits", s),
    async getBoard(project, s) {
      const slug = itemSlug(project);
      if (!slug) throw new Error(`"${project}" has no board`);
      const res = await request<BoardItem[] | null>(slug === "all" ? "/v1/board" : `/v1/board?project=${encodeURIComponent(slug)}`, s);
      return { items: toItems(res.body), cut: toCut(res.headers.get(TRUNCATED_HEADER)) };
    },
    getItem: async (id, s) => toDetail(await get<BoardItemDetail>(`/v1/items/${encodeURIComponent(id)}`, s)),
    async ownerSession(s) {
      const token = opts.owner.get();
      if (!token) return { owner: false };
      const { body } = await request<OwnerSession>("/v1/owner/session", s, { method: "GET" });
      if (!body.owner) refused({ ...signed("", true), token });
      return body;
    },
    openOwner: async (code) => opts.owner.set((await request<{ token: string }>("/v1/owner/session", undefined, { method: "POST", body: { code } })).body.token),
    async closeOwner() {
      if (!opts.owner.get()) return;
      const sent = request("/v1/owner/session", undefined, { method: "DELETE" });
      opts.owner.clear(); // whatever the brain says: without it nobody is him here
      await sent;
    },
    answerItem: async (id, answer, question) =>
      toDetail((await request<BoardItemDetail>(`/v1/items/${encodeURIComponent(id)}/answer`, undefined, { method: "POST", body: { answer, question } })).body),
    sendIdea: async (project, text) => toDetail((await request<BoardItemDetail>("/v1/ideas", undefined, { method: "POST", body: { project, text } })).body),
    subscribe(onEvent, onState) {
      const ctrl = new AbortController();
      let attempt = 0;
      let serverRetry = 0; // the brain's "retry:" hint, in ms
      const state = (s: StreamState) => onState?.(s);

      // Frame ids are per brain process and never replayed, so no Last-Event-ID:
      // the consumer refetches snapshots on every reopen instead.
      const loop = async () => {
        while (!ctrl.signal.aborted) {
          if (attempt === 0) state("connecting");
          let wait = 0;
          let busy = false;
          let openedAt = 0;
          try {
            const sign = signed("text/event-stream", false, { "Cache-Control": "no-cache" });
            const res = await doFetch(`${base}/v1/stream`, { ...sign.init, signal: ctrl.signal });
            if (res.status === 401) {
              await fail(res, sign).catch(() => {});
              if (!opts.owner.get() && !opts.tokens.get()) return state("closed");
              continue; // each refusal takes a token away, so this ends
            }
            const body = res.ok ? res.body : null;
            if (!body) {
              // 503 too_many_streams carries Retry-After: honour it, then back off as usual.
              wait = Number(res.headers.get("Retry-After")) * 1000 || 0;
              const err = await fail(res).catch((e: unknown) => e);
              // Busy means the brain is up and at its stream cap; any other 503 is a brain in trouble.
              busy = res.status === 503 && err instanceof ApiError && err.code === "too_many_streams";
              throw err;
            }
            openedAt = Date.now();
            state("open");
            const parser = new SseParser();
            const reader = body.pipeThrough(new TextDecoderStream()).getReader();
            for (;;) {
              const { value, done } = await reader.read();
              if (done) break;
              for (const msg of parser.feed(value)) {
                const ev = parseEvent(msg.data);
                if (!ev) continue;
                attempt = 0; // a real frame: the brain is healthy, not a connect-and-drop loop
                onEvent(ev);
              }
              serverRetry = parser.retryMs ?? serverRetry;
            }
          } catch {
            if (ctrl.signal.aborted) break;
          }
          if (ctrl.signal.aborted) break;
          if (openedAt && Date.now() - openedAt >= STABLE_MS) attempt = 0;
          state(busy ? "busy" : "retrying");
          await sleep(Math.max(wait, serverRetry, backoff(attempt++)), ctrl.signal);
        }
        state("closed");
      };
      void loop();
      return () => ctrl.abort();
    },
  };
}
