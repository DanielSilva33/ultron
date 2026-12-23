// Ported from harnaissance (MIT), web/src/cards.ts; changed: our item model (ids are the reference, states fold
// into six columns), no land notes, route lookup or drop placement. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
// What the board knows about cards beyond their columns: priority, epics,
// search, and the order the queue takes them in.
import type { Column, Cut, Item, ItemState, Priority } from "../api/board";

/** What the brain left out of a board answer, in words. */
export function cutWords(cut: Cut[], verb: "shown" | "counted"): string | null {
  const what = [cut.includes("limit") && "Open tasks past the list's limit", cut.includes("done") && "Older done tasks"].filter(Boolean);
  if (!what.length) return null;
  return `${what.length === 2 ? "Open tasks past the list's limit and older done tasks" : what[0]} are not ${verb}`;
}

export const COLUMNS: { id: Column; label: string; hint: string }[] = [
  { id: "backlog", label: "Backlog", hint: "Proposed and accepted work. Nothing runs from here." },
  { id: "ready", label: "Ready", hint: "The queue. Agents take these from the top." },
  { id: "running", label: "Running", hint: "An agent is working on it." },
  { id: "review", label: "Review", hint: "In review, landing, or watched after the merge." },
  { id: "blocked", label: "Blocked", hint: "Stopped until an answer, a dependency or a retry." },
  { id: "done", label: "Done", hint: "Merged, with proof." },
];

export const PRIORITIES: { value: Priority; label: string; name: string }[] = [
  { value: 0, label: "P0", name: "Urgent" },
  { value: 1, label: "P1", name: "High" },
  { value: 2, label: "P2", name: "Normal" },
  { value: 3, label: "P3", name: "Low" },
];

/** The queue's order in Backlog and Ready: priority, then the board's order, then age. */
export const queueCmp = (a: Item, b: Item) => a.priority - b.priority || a.order - b.order || a.createdAt - b.createdAt;

/** Columns whose order is a queue. */
export const QUEUED: Column[] = ["backlog", "ready"];

/** The epic, or the idea, a card sits under, at any depth, or null. */
export function epicOf(t: Item, byId: Map<string, Item>, kind: "epic" | "idea" = "epic"): Item | null {
  const seen = new Set<string>();
  let p = t.parent ? byId.get(t.parent) : undefined;
  while (p && !seen.has(p.id)) {
    if (p.kind === kind) return p;
    seen.add(p.id);
    p = p.parent ? byId.get(p.parent) : undefined;
  }
  return null;
}

/** Cards below `id`, at any depth. */
export function descendants(all: Item[], id: string): Item[] {
  const out: Item[] = [];
  const frontier = [id];
  while (frontier.length) {
    const p = frontier.pop()!;
    for (const t of all) {
      if (t.parent === p && t.id !== id && !out.includes(t)) {
        out.push(t);
        frontier.push(t.id);
      }
    }
  }
  return out;
}

/** An epic's work, or an idea's cards: the brain's count when it sent one, else done and total over the loaded cards below it. */
export function progress(all: Item[], epic: Pick<Item, "id" | "progress">) {
  if (epic.progress) return epic.progress;
  const work = descendants(all, epic.id).filter((t) => t.kind !== "epic");
  return { done: work.filter((t) => t.column === "done").length, total: work.length };
}

/** Whether a card matches the search box: every word in its id or title (a list row carries no spec). */
export function matches(t: Item, query: string) {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const text = `${t.id}\n${t.title}`.toLowerCase();
  return q.split(/\s+/).every((w) => text.includes(w));
}

/** What `t` still waits for: its loaded dependencies that are not Done, then the ones only the brain sees (another project, past the limit). */
export function openDeps(t: Item, byId: Map<string, Item>): { id: string; blocked: boolean }[] {
  const loaded = t.dependsOn.filter((id) => byId.has(id) && byId.get(id)?.column !== "done");
  const unseen = t.waitingOn.filter((id) => !byId.has(id) && !t.droppedDeps.includes(id));
  return [...loaded, ...unseen].map((id) => ({ id, blocked: byId.get(id)?.column === "blocked" }));
}

const BLOCK: Record<string, string> = {
  dependency: "Dependency",
  needs_input: "Needs input",
  capability: "Capability",
  transient: "Transient",
  approval: "Approval",
};
export const blockLabel = (kind: string) => BLOCK[kind] ?? kind;

/** "Thu 14:30"; six days away or more, or when `dated` says so, the date joins: "Thu 8 Jan 14:30". */
export function dayTime(at: number, now: number, dated = false): string {
  const d = new Date(at);
  const say = (o: Intl.DateTimeFormatOptions) => d.toLocaleString("en-GB", o);
  const date = dated || Math.abs(at - now) >= 6 * 86_400_000 ? ` ${say({ day: "numeric", month: "short" })}` : "";
  return `${say({ weekday: "short" })}${date} ${say({ hour: "2-digit", minute: "2-digit" })}`;
}

/** Where your ok changes what happens next: not before the task is accepted, nor once it is merged. */
const OK_STATES: ItemState[] = ["backlog", "ready", "running", "review", "landing", "blocked"];
export const takesOk = (t: Pick<Item, "kind" | "state">) => t.kind === "task" && OK_STATES.includes(t.state);

/** Whether your ok holds at `now`. The brain keeps the end of one that is over. */
export const okLive = (t: Pick<Item, "laneUntil">, now: number) => t.laneUntil !== null && now < t.laneUntil;

/** Your ok in words, or null where it says nothing. Only a queued task, which a session could take, says it has none. */
export function okWords(t: Pick<Item, "kind" | "state" | "laneUntil">, now: number): string | null {
  if (!takesOk(t)) return null;
  if (t.laneUntil === null) return t.state === "ready" ? "No ok from you yet" : null;
  return `Your ok ${okLive(t, now) ? "until" : "ended"} ${dayTime(t.laneUntil, now)}`;
}

/** How it looks: a mark while it holds, a quiet one once it is over, plain text when there is none. */
export const okClass = (t: Pick<Item, "laneUntil">, now: number) => (t.laneUntil === null ? "ok-none" : `status-line ${okLive(t, now) ? "approved" : "quiet"}`);

export const hhmm = (ts: number) => new Date(ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
