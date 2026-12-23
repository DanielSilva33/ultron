import type { AgentRun, BoardItem, BoardItemDetail } from "./types";

// The board's own model. GET /v1/board rows (types.ts BoardItem) become Items
// here and nowhere else, so a change of the wire shape is a change of toItem.

export const STATES = ["proposed", "backlog", "ready", "running", "review", "landing", "watching", "done", "blocked", "dropped"] as const;
export type ItemState = (typeof STATES)[number];
export type Column = "backlog" | "ready" | "running" | "review" | "blocked" | "done";
export type Priority = 0 | 1 | 2 | 3;

export interface Item {
  id: string;
  project: string;
  title: string;
  kind: "task" | "epic" | "idea";
  parent: string | null;
  state: ItemState;
  column: Column;
  /** The brain sent a state: it has a real queue. A v0 brain only reports what runs or is blocked. */
  stated: boolean;
  priority: Priority;
  order: number;
  createdAt: number;
  updatedAt: number;
  dependsOn: string[];
  /** Items the queue says this one waits for, by id. */
  waitingOn: string[];
  /** Dependencies someone dropped. */
  droppedDeps: string[];
  touches: string[];
  spec: { goal: string; context: string; accept: string; outOfScope: string };
  source: { kind: string; url: string | null } | null;
  class: string | null;
  block: { kind: string; reason: string; count: number } | null;
  questions: { seq: number; text: string }[];
  /** Epics only, when the brain derived it. */
  progress: { done: number; total: number } | null;
  /** The newest run and its agent; null until a run names the item. */
  agent: string | null;
  runId: string | null;
  /** Every run of the item; null when none names it, which is not zero. */
  tokens: number | null;
  branch: string | null;
  landedSha: string | null;
  /** Epoch ms of the next automatic retry, or null. */
  runAfter: number | null;
  /** Epoch ms your ok ends or ended, or null when there is none. */
  laneUntil: number | null;
}

/** The six columns the ten states fold into. Dropped items are on no column. */
const FOLD: Record<ItemState, Column | null> = {
  proposed: "backlog", backlog: "backlog", ready: "ready", running: "running", review: "review",
  landing: "review", watching: "review", done: "done", blocked: "blocked", dropped: null,
};

/** A v0 brain has no state, only its old column names. */
const V0: Record<string, ItemState> = { todo: "ready", wip: "running", review: "review", done: "done", blocked: "blocked" };

const isState = (s: unknown): s is ItemState => STATES.includes(s as ItemState);
const ms = (iso: string | null | undefined) => (iso ? Date.parse(iso) || 0 : 0);
const strings = (a: unknown[] | null | undefined) => (a ?? []).filter((x): x is string => typeof x === "string");
/** Only a web link may become an href, and not one that hides its host behind a user name (`https://bank@evil`). */
export function webUrl(u: string | undefined): string | null {
  if (!u || !/^https?:\/\//i.test(u) || !URL.canParse(u)) return null;
  const { username, password } = new URL(u);
  return username || password ? null : u;
}

/** A wire row as an Item, or null for a dropped one: it is on no column. */
export function toItem(w: BoardItem): Item | null {
  const { column, ...rest } = rowOf(w);
  return column && { ...rest, column };
}

function rowOf(w: BoardItem): Omit<Item, "column"> & { column: Column | null } {
  const state: ItemState = isState(w.state) ? w.state : (V0[w.column ?? ""] ?? "backlog");
  const column = FOLD[state];
  const p = w.priority;
  return {
    id: w.id,
    project: w.project_slug,
    title: w.title,
    kind: w.kind === "epic" || w.kind === "idea" ? w.kind : "task",
    parent: w.parent ?? null,
    state,
    column,
    stated: isState(w.state),
    priority: p === 0 || p === 1 || p === 3 ? p : 2,
    order: w.order ?? 0,
    createdAt: ms(w.created_at),
    updatedAt: ms(w.updated_at),
    dependsOn: strings(w.deps),
    waitingOn: strings(w.waiting_on),
    droppedDeps: strings(w.dropped_deps),
    touches: strings(w.touches),
    spec: { goal: w.body?.goal ?? "", context: w.body?.context ?? "", accept: w.body?.accept ?? "", outOfScope: w.body?.out_of_scope ?? "" },
    source: w.source ? { kind: w.source.kind, url: webUrl(w.source.url) } : null,
    class: w.class ?? null,
    block: w.block ?? null,
    questions: (w.questions ?? []).map((q) => ({ seq: q.seq, text: q.text })),
    progress: w.progress ?? null,
    agent: w.agent,
    runId: w.run_id,
    tokens: w.run_id || w.tokens > 0 ? w.tokens : null,
    branch: w.branch ?? null,
    landedSha: w.landed_sha ?? null,
    runAfter: w.run_after ? ms(w.run_after) || null : null,
    laneUntil: ms(w.lane_until) || null,
  };
}

/** One journal line. `data` is as it was journaled: any field may be missing. */
export interface ItemEvent {
  seq: number;
  op: string;
  by: string;
  at: number;
  data: Record<string, unknown>;
}

/** One item with its spec, its journal and the fields only its panel shows. */
export interface ItemDetail extends Omit<Item, "column"> {
  /** Null when it was dropped. */
  column: Column | null;
  /** Who created it: "operator", "agent" or "code". */
  origin: string;
  checks: string[];
  specRef: string | null;
  sourceId: string;
  prUrl: string | null;
  landedAt: number | null;
  live: { sha: string; result: string; at: number } | null;
  events: ItemEvent[];
  /** Who takes it from here, in the brain's words; null when it does not say. */
  next: Next | null;
}

export interface Next {
  who: string;
  text: string;
}

export function toDetail(w: BoardItemDetail): ItemDetail {
  return {
    ...rowOf(w),
    origin: w.origin_trust ?? "",
    checks: strings(w.checks),
    specRef: w.spec_ref || null,
    sourceId: w.source?.external_id ?? "",
    prUrl: webUrl(w.pr_url ?? undefined),
    landedAt: ms(w.landed_at) || null,
    live: w.live ? { sha: w.live.sha, result: w.live.result, at: ms(w.live.at) } : null,
    events: (w.events ?? []).map((e) => ({ seq: e.seq, op: e.op, by: e.by, at: ms(e.at), data: typeof e.data === "object" && e.data !== null ? (e.data as Record<string, unknown>) : {} })),
    next: w.next?.text ? { who: w.next.who, text: w.next.text } : null,
  };
}

/** The runs a board counts for an item, newest first. `more`: older ones exist that were not read. */
export interface ItemRuns {
  runs: AgentRun[];
  more: boolean;
}

export const toItems = (rows: BoardItem[] | null): Item[] => (rows ?? []).flatMap((w) => toItem(w) ?? []);

/** What a board answer left out (header X-Ultron-Truncated): open items past the row limit, or older done ones. */
export type Cut = "limit" | "done";

/** A value this build does not know counts as "limit", the one that can hide open work. */
export const toCut = (header: string | null): Cut[] =>
  [...new Set((header ?? "").split(",").map((x) => x.trim()).filter(Boolean).map((x): Cut => (x === "done" ? "done" : "limit")))];

export interface BoardPage {
  items: Item[];
  cut: Cut[];
}
