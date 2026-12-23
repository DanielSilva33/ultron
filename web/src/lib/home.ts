import type { Item } from "../api/board";
import type { AgentRun, KnownRunStatus } from "../api/types";
import { blockLabel, cutWords, okLive, queueCmp } from "../board/cards";
import type { Items } from "../board/useItems";
import type { Tone } from "../ui";
import { staleWords } from "./limits";

// What the home screen puts in each block: pure, so the rules are tested without a page.

export interface Waiting {
  item: Item;
  label: string;
  tone: Tone;
  why: string | null;
  /** `why` is a question for you: shown whole, and one press from its answer. */
  asks?: boolean;
}

/** Blocks that clear without a person: another item lands, or the next retry runs. */
const SELF_CLEARING = ["dependency", "transient"];

function waiting(item: Item, now: number): Waiting | null {
  const q = item.questions[0];
  if (q) return { item, label: "question", tone: "warn", why: q.text, asks: true };
  if (item.state === "blocked" && !SELF_CLEARING.includes(item.block?.kind ?? "")) {
    return { item, label: item.block ? blockLabel(item.block.kind).toLowerCase() : "blocked", tone: "bad", why: item.block?.reason || null };
  }
  // Under a live ok Ultron reviews it itself; it waits on you again when the ok ends.
  if (item.state === "review" && !okLive(item, now)) return { item, label: "review", tone: "info", why: null };
  if (item.state === "proposed") return { item, label: "proposal", tone: "neutral", why: null };
  return null;
}

const ORDER = ["warn", "bad", "info", "neutral"];

/** Items only a person can move: questions, blocks, reviews, then proposals. */
export function waitsOnYou(items: Item[], now: number): Waiting[] {
  return items
    .flatMap((t) => (t.kind === "epic" || t.column === "done" ? [] : (waiting(t, now) ?? [])))
    .sort((a, b) => ORDER.indexOf(a.tone) - ORDER.indexOf(b.tone) || queueCmp(a.item, b.item));
}

/** How many items wait on the person, or null when the board cannot say: never read, old, or cut short with none in sight. */
export function waitingCount({ items, error, cut }: Items, now: number): number | null {
  if (!items || error) return null;
  const n = waitsOnYou(items, now).length;
  return n === 0 && cut.includes("limit") ? null : n;
}

/** Why the board is unknown, old or short, or null when it is whole and current (or still loading). */
export function boardNote({ items, error, at, cut }: Items, now: number, verb: "shown" | "counted"): string | null {
  if (!items) return error && `Could not read the board: ${error}`;
  return [error && staleWords(error, at, now), cut.includes("limit") && `${cutWords(["limit"], verb)}.`].filter(Boolean).join(" ") || null;
}

/** The queue, in the order it is taken; null when the brain reports no queue at all (v0 rows). */
export function upNext(items: Item[]): Item[] | null {
  if (!items.some((t) => t.stated)) return null;
  return items.filter((t) => t.kind !== "epic" && t.column === "ready" && t.waitingOn.length === 0).sort(queueCmp);
}

export const BROKEN: KnownRunStatus[] = ["failed", "limit_hit", "killed"];
export const DAY_MS = 86_400_000;
export const brokeAt = (r: AgentRun) => Date.parse(r.ended_at ?? r.last_seen);

/** Runs that broke in the last day, newest first. A run the stream knows wins over its fetched copy. */
export function brokeLastDay(fetched: AgentRun[], live: AgentRun[], now: number): AgentRun[] {
  const byId = new Map([...fetched, ...live].map((r) => [r.id, r]));
  return [...byId.values()].filter((r) => (BROKEN as string[]).includes(r.status) && brokeAt(r) > now - DAY_MS).sort((a, b) => brokeAt(b) - brokeAt(a));
}
