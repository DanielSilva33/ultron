// What an item's journal says, in sentences. Pure: the panel only prints it.
import { webUrl, type ItemDetail, type ItemEvent, type ItemRuns } from "../api/board";
import type { AgentRun } from "../api/types";
import { spanWords } from "../lib/limits";
import { isLive } from "../lib/live";
import { blockLabel, dayTime, hhmm } from "./cards";

const str = (v: unknown) => (typeof v === "string" ? v : "");
const num = (v: unknown) => (typeof v === "number" ? v : null);
const has = (e: ItemEvent, key: string) => e.data[key] !== undefined && e.data[key] !== null;

/** Who made a move: the class of the token, which is all the brain knows. */
export const whoWords = (by: string) => ({ operator: "you", agent: "an agent", brain: "Ultron" })[by] ?? by;

/** The names the lane signs with (internal/edge/lane): the session that works on a task, and the one that reviews it. */
const LANE_SESSION = /^lane-[0-9a-f]{8}$/;
const LANE_REVIEWER = /^review-[0-9a-f]{8}$/;

/** A holder's name in words, or null when it is not one of Ultron's own. */
export const holderWords = (holder: string): string | null =>
  LANE_SESSION.test(holder) ? "a session Ultron opened" : LANE_REVIEWER.test(holder) ? "its reviewer, a session Ultron opened" : null;

/** A session Ultron opened holds the task now. */
export const openedByUltron = (t: ItemDetail): boolean =>
  t.state === "running" && LANE_SESSION.test(str(t.events.findLast((e) => e.op === "claim")?.data.holder));

/** What the site showed after the send that carried a task. A result this build does not know says nothing. */
export const LIVE_WORDS: Partial<Record<string, { words: string; tone: "ok" | "bad" | "warn" }>> = {
  pass: { words: "No ar e testado", tone: "ok" },
  fail: { words: "No ar, o teste falhou", tone: "bad" },
  never: { words: "Não chegou ao ar", tone: "bad" },
  unchecked: { words: "Não deu para conferir", tone: "warn" },
};

export interface Line {
  seq: number;
  at: number;
  text: string;
  /** Free text the move carried. `text` names who wrote it. */
  quote?: string;
}

const FIELDS: [key: string, words: string][] = [
  ["title", "title"], ["goal", "goal"], ["context", "context"], ["accept", "accept"], ["out_of_scope", "out of scope"], ["priority", "priority"],
  ["order", "order"], ["deps", "dependencies"], ["touches", "files it touches"], ["source", "source"], ["spec_ref", "spec link"], ["class", "class"],
  ["checks", "checks"], ["max_attempts", "attempts"], ["budget_tokens", "token budget"],
];

function changes(e: ItemEvent): string {
  const said = FIELDS.filter(([k]) => has(e, k)).map(([k, words]) => {
    if (k === "priority") return `${words} to P${num(e.data[k])}`;
    if (k === "class") return `${words} to ${str(e.data[k]) || "none"}`;
    if (k === "deps" || k === "checks") return `${words} to ${(e.data[k] as unknown[]).join(", ") || "none"}`;
    return words;
  });
  return said.join("; ") || "nothing";
}

/** How a claim ended with no result. `pause` is why no attempt was counted. */
function expired(e: ItemEvent): string {
  const s = num(e.data.lease_s);
  const quiet = `no sign of work${s ? ` for ${spanWords(s * 1000)}` : " in time"}`;
  switch (str(e.data.pause)) {
    case "": return `${quiet}. It counts as an attempt.`;
    case "quota": return `${quiet}, with the usage limit reached. No attempt was counted.`;
    case "waiting": return `${quiet}, while its session waited for a person. No attempt was counted.`;
    default: return `${quiet}. No attempt was counted.`;
  }
}

export function lineOf(e: ItemEvent, runs: AgentRun[], now: number): Line {
  const who = whoWords(e.by);
  const line = (text: string, quote?: unknown): Line => ({ seq: e.seq, at: e.at, text, ...(str(quote) && { quote: str(quote) }) });
  const sha = (k: string) => str(e.data[k]).slice(0, 7);
  switch (e.op) {
    case "add": return line(`Added by ${who}.`);
    case "propose": return line(`Proposed by ${who}.`);
    case "approve": return line(`Approved by ${who}.`);
    case "ready": return line(`Put in the queue by ${who}: nothing was missing.`);
    case "claim": {
      const holder = str(e.data.holder);
      const run = runs.find((r) => r.id === holder);
      const opened = holderWords(holder);
      return run || opened ? line(`Claimed by ${run?.agent ?? opened}.`) : line(`Claimed by ${who}.`, holder);
    }
    case "review": return line(`Sent to review by ${who}${sha("head_sha") && ` at ${sha("head_sha")}`}.`);
    case "land": {
      const said = LANE_REVIEWER.test(str(e.data.review_run)) ? "its reviewer approved it" : e.data.review_class === "edge" ? "a reviewer approved it" : "";
      const ok = e.data.review_class === "edge" ? ", under your ok" : "";
      return line(`Cleared to merge by ${who}${sha("head_sha") && ` at ${sha("head_sha")}`}${said && `: ${said}${ok}`}.`);
    }
    case "watch": return line(`Merged${sha("landed_sha") && ` as ${sha("landed_sha")}`}, and watched since by ${who}.`);
    case "done": return line(`Closed as done by ${who}.`);
    case "block": {
      const kind = str(e.data.block_kind);
      return kind === "needs_input" ? line(`Stopped by ${who} with a question.`, e.data.reason) : line(`Blocked by ${who}: ${blockLabel(kind).toLowerCase()}.`, e.data.reason);
    }
    case "unblock": return line(str(e.data.answer) ? `Answered by ${who}.` : `Unblocked by ${who}.`, e.data.answer);
    case "drop": return line(`Dropped by ${who}.`, e.data.reason);
    case "set": return line(`Changed by ${who}: ${changes(e)}.`);
    case "git": return line(`Branch and worktree read from git by ${who}.`);
    case "grant": {
      const until = Date.parse(str(e.data.lane_until));
      return line(`Allowed by ${who}${until ? ` until ${dayTime(until, now, until < now)}` : ""}: a session Ultron opens may work on it.`);
    }
    case "revoke": return line(`Ok taken back by ${who}.`);
    case "renew": return line(`Claim kept by ${who}: it saw work on the task.`);
    case "expire": return line(`Claim ended by ${who}: ${expired(e)}`);
    default: return line(`${e.op} by ${who}.`); // a verb newer than this page
  }
}

export interface Question {
  seq: number;
  at: number;
  by: string;
  text: string;
  answer: { text: string; by: string; at: number } | null;
  /** Still waits. Not answered and not open means the task went on, or ended, without an answer. */
  open: boolean;
}

/** The lane's words (internal/edge/lane/run.go) for a question that the brain does not take. */
export const UNSAID = "the brain does not take its reason, for an id or a key in it. `ultron lane status` shows it on the lane's Mac";

/** The blocks only he can lift, by what he writes. */
const ASKS = ["needs_input", "approval"];
export const asksHim = (t: Pick<ItemDetail, "state" | "block">): boolean => t.state === "blocked" && ASKS.includes(t.block?.kind ?? "");

/** Every question the task was stopped on, with what came back. */
export function questionsOf(t: ItemDetail): Question[] {
  const out: Question[] = [];
  let last: Question | null = null;
  for (const e of t.events) {
    if (e.op === "block" && ASKS.includes(str(e.data.block_kind))) {
      out.push((last = { seq: e.seq, at: e.at, by: e.by, text: str(e.data.reason), answer: null, open: true }));
    } else if (last && (e.op === "unblock" || e.op === "drop")) {
      if (e.op === "unblock" && str(e.data.answer)) last.answer = { text: str(e.data.answer), by: e.by, at: e.at };
      last.open = false;
      last = null;
    }
  }
  return out;
}

/** The question the panel opens with: the one that waits, or the last one while nobody took up its answer. */
export function topQuestion(t: ItemDetail): Question | null {
  const q = questionsOf(t).at(-1);
  if (!q || q.open) return q ?? null;
  const taken = t.events.some((e) => e.seq > q.seq && e.op === "claim");
  return q.answer && !taken && t.next && t.state !== "done" && t.state !== "dropped" ? q : null;
}

/** Who last wrote a field, or who filed the task when its journal does not say. */
export function authorOf(t: ItemDetail, field: string): string {
  const wrote = t.events.findLast((e) => (e.op === "add" || e.op === "propose" || e.op === "set") && has(e, field));
  return wrote?.by ?? (t.origin === "code" ? "brain" : t.origin);
}

/** Who wrote why it is blocked, or null when its journal does not say. The brain blocks it too, when the last claim ran out at max attempts. */
export const blockedBy = (t: ItemDetail): string | null => t.events.findLast((e) => e.op === "block" || e.op === "expire")?.by ?? null;

/** The one author of the title and every section, or null when they differ: then each says its own. */
export function oneAuthor(t: ItemDetail): string | null {
  const fields = ["title", ...([["goal", t.spec.goal], ["accept", t.spec.accept], ["context", t.spec.context], ["out_of_scope", t.spec.outOfScope]] as const).flatMap(([k, text]) => (text ? [k] : []))];
  const by = new Set(fields.map((f) => authorOf(t, f)));
  return by.size === 1 ? ([...by][0] ?? null) : null;
}

/** What a task still lacks before Ultron queues it (internal/domain/item.go, workGap). */
export function gapsOf(t: ItemDetail): string[] {
  return [!t.spec.goal && "a goal", !t.spec.accept && "an accept section", !t.checks.length && "a check", !t.class && "a class"].filter((x) => x !== false);
}

const list = (xs: string[]) => (xs.length < 2 ? (xs[0] ?? "") : `${xs.slice(0, -1).join(", ")} and ${xs.at(-1)}`);

/** Whether one of its runs is at work now, or why that is not known. */
export type Working = boolean | "loading" | "failed" | "cut";

const AT_WORK: Record<`${Working}`, string> = {
  true: "is working on it now.",
  false: "claimed it, but none of its runs is at work now.",
  loading: "claimed it. Its runs are still loading.",
  failed: "claimed it. Whether it is at work now is not known: its runs could not be read.",
  cut: "claimed it. Whether it is at work now is not known: not all of its runs were read.",
};

/** A run seen at work is enough; "none is" needs a full and fresh answer. */
export function workingOf(got: { data: ItemRuns | null; error: Error | null }, now: number): Working {
  if (got.data?.runs.some((r) => isLive(r, now) && r.status !== "idle")) return true;
  if (got.error) return "failed";
  if (!got.data) return "loading";
  return got.data.more ? "cut" : false;
}

/** What an answer with no run of the task says about it. */
export function noRunsWords(t: ItemDetail, more: boolean): string {
  if (t.kind === "epic") return "An epic has no runs of its own.";
  if (t.kind === "idea" && !more && !t.runId) return "No agent has worked on it yet. Its cards have their own runs.";
  if (more) return t.runId ? "It has runs, but none among the newest ones searched. Older ones were not read." : "None found among the newest runs searched. Older ones were not read.";
  return t.runId ? "The board counts a run for it, but the search did not find it." : "No agent has worked on it yet.";
}

/** Why it is where it is, in one or two sentences. `cards`: how many an idea was turned into, as far as the page knows. */
export function whyWords(t: ItemDetail, working: Working, cards = 0): string {
  if (t.kind === "idea" && t.state !== "blocked" && t.state !== "dropped") {
    if (t.state === "done") return "Done: each of its cards is done or dropped.";
    if (cards) return `Turned into ${cards} ${cards === 1 ? "card" : "cards"}. It is done when they are.`;
    if (t.state === "watching") return "Its work is in cards that were there already. It is done when they are.";
    if (t.state !== "running") return "Not turned into cards yet.";
  }
  if (t.kind === "epic" && t.state !== "proposed" && t.state !== "dropped") return "An epic is never run. It moves when the tasks under it do.";
  const deps = t.waitingOn.filter((d) => !t.droppedDeps.includes(d));
  switch (t.state) {
    case "proposed": return "Waits for your approval. Nothing works on it before that.";
    case "backlog": {
      if (t.droppedDeps.length) return `Needs ${list(t.droppedDeps)}, which was dropped and never lands. Take it out of the dependencies.`;
      const needs = [gapsOf(t).length > 0 && `It still needs ${list(gapsOf(t))}.`, deps.length > 0 && `It waits for ${list(deps)}.`].filter((x) => x !== false);
      return needs.join(" ") || "Nothing is missing. Ultron queues it by itself.";
    }
    case "ready": return "In the queue. An agent takes it when its turn comes.";
    case "running": return `${openedByUltron(t) ? "A session Ultron opened" : "An agent"} ${AT_WORK[`${working}`]}`;
    case "review": return "The work is done and waits for a review.";
    case "landing": return "Reviewed, and on its way to a merge.";
    case "watching": return "Merged. Ultron watches for regressions before it calls it done.";
    case "done": return t.landedSha ? `Done, merged as ${t.landedSha.slice(0, 7)}.` : "Done.";
    case "dropped": return "Dropped. Nobody works on it.";
    case "blocked": {
      const again = t.block && t.block.count > 1 ? ` This is block ${t.block.count} in a row for the same reason.` : "";
      switch (t.block?.kind) {
        case "needs_input": return `Stopped until you answer its question.${again}`;
        case "dependency": return `Stopped until ${list(deps) || "a dependency"} is done.${again}`;
        case "capability": return `Stopped on something the agent cannot do.${again}`;
        case "transient": return `Stopped by an error that may pass.${t.runAfter ? ` It retries at ${hhmm(t.runAfter)}.` : ""}${again}`;
        case "approval": return `Stopped until you allow the next step.${again}`;
        default: return `Stopped.${again}`;
      }
    }
  }
}

export interface Piece {
  text: string;
  href?: string;
}

const URLISH = /https?:\/\/[^\s<>"'`\\]+/gi;

/** Text cut at its web links. What `webUrl` refuses stays text. */
export function pieces(text: string): Piece[] {
  const out: Piece[] = [];
  let from = 0;
  for (const m of text.matchAll(URLISH)) {
    const url = m[0].replace(/[.,;:!?)\]}]+$/, "");
    if (!webUrl(url)) continue;
    if (m.index > from) out.push({ text: text.slice(from, m.index) });
    out.push({ text: url, href: url });
    from = m.index + url.length;
  }
  if (from < text.length) out.push({ text: text.slice(from) });
  return out;
}
