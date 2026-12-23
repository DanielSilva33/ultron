import type { StreamState, UltronAdapter } from "./adapter";
import { ApiError } from "./adapter";
import { toDetail, toItems, type ItemState } from "./board";
import { totalTokens } from "../lib/format";
import { matchesRun } from "../lib/runs";
import type {
  AgentRun, BoardItem, BoardItemDetail, LimitWindow, Limits, Project, ProjectDetail, RunFilter, RunPage,
  Session, StreamEvent, Tier, Tokens, ToolRun,
} from "./types";

// Deterministic fake brain for design work and tests. Same seed + clock ⇒ same data.
// Names are placeholders. The HTTP build must not contain any of this module:
// scripts/check-bundle.mjs greps dist/ for the seed titles below.

export function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

type Effort = "low" | "medium" | "high" | "xhigh" | "max";

const PROJECTS: { slug: string; tier: Tier; host: string }[] = [
  { slug: "demo-app", tier: "full", host: "mac-1" },
  { slug: "demo-hud", tier: "full", host: "mac-1" },
  { slug: "demo-bot", tier: "standard", host: "server-1" },
  { slug: "notes", tier: "telemetry", host: "mac-1" },
  { slug: "sandbox", tier: "standard", host: "mac-1" },
];

// A project with a board and no session yet.
const ITEMS_ONLY = "demo-idea";

const ITEMS: Record<string, [string, string][]> = {
  [ITEMS_ONLY]: [["IDEA-01", "Study tracker: first page"], ["IDEA-02", "Study tracker: saved progress"]],
  "demo-app": [
    ["APP-50", "Sites list: empty and error states"],
    ["APP-93", "Audit log export: CSV streaming with cursor"],
    ["APP-16", "Unit test runner on node:test"],
    ["APP-37", "Info badge status token"],
    ["APP-71", "Redirect loop guard"],
    ["OPS-26", "Refuse boot without ingress trust"],
    ["OPS-38", "Host allowlist and Origin check"],
    ["REV-09", "Release review: auth and billing"],
    ["APP-74", "Hosted policy page: axe clean"],
  ],
  "demo-hud": [
    ["HUD-00", "HUD design system and app shell"],
    ["HUD-07", "User-level capture hook"],
    ["HUD-11", "Live overview on the real API"],
    ["HUD-03", "Spool projector with event_id idempotency"],
    ["HUD-05", "Memory search: FTS + vectors, RRF"],
  ],
  "demo-bot": [
    ["BOT-12", "Venue check: testnet balances"],
    ["BOT-14", "Order book replay harness"],
  ],
  notes: [["NTS-02", "Session-end sync of notes"]],
  sandbox: [["SBX-01", "Try the go-sdk MCP server"]],
};

// Epics: the tracks the items above sit under. Kept apart from ITEMS, which the runs draw from.
const EPICS: Record<string, [string, string][]> = {
  "demo-app": [
    ["APP-01", "Dashboard: states and exports"],
    ["OPS-20", "Ingress hardening before launch"],
  ],
  "demo-hud": [["HUD-01", "Live telemetry pipeline"]],
};

// Items your ok is about, one per state of it. Kept apart from ITEMS too: the seeded runs stay the same.
const LANE: Record<string, [string, string][]> = {
  "demo-app": [
    ["APP-81", "Sites list: search keeps its place"],
    ["APP-82", "Invoice list: totals per month"],
    ["APP-83", "Old host: keep or drop the redirect"],
    ["APP-84", "Export file names carry the site"],
    ["IDEA-7", "Let a site owner see who changed a consent text."],
    ["APP-95", "Keep every version of a consent text"],
    ["APP-96", "Show who changed a text, and when"],
    ["APP-97", "Show the old text next to the new one"],
  ],
};
const LANE_HOLDER = "lane-1a2b3c4d";

// What the board knows about each item beyond its title. An item with a live run is Running whatever this says.
interface BoardSeed {
  /** Hours from now to the end of the ok, below zero for one that is over. */
  ok?: number;
  /** A session Ultron opened took it. */
  opened?: boolean;
  state: ItemState;
  p?: number;
  epic?: string;
  deps?: string[];
  touches?: string[];
  block?: [kind: string, reason: string];
  ask?: string;
  source?: string;
  cls?: string;
  /** What he sent from the board, whole. */
  idea?: string;
}
const LONG_QUESTION =
  "The old host still answers for 3 of the 41 sites: their owners never moved the script tag. Dropping the redirect breaks those three on the day it lands. Keeping it means the certificate of the old host has to be renewed every 90 days, by hand. The list is in https://example.com/demo-app/old-host-sites. Do we (a) keep the redirect until those three have moved, (b) drop it on the first of next month and write to them now, or (c) drop it with this task?";

const IDEA = `Let a site owner see who changed a consent text.

I get asked "who changed this?" twice a week and I open the database to answer. Show the name, the day and the old text next to the new one. Start with the banner texts.`;

const BOARD: Record<string, BoardSeed> = {
  "IDEA-7": { state: "running", p: 1, opened: true, idea: IDEA },
  "APP-95": { state: "done", p: 1, epic: "IDEA-7", cls: "small", touches: ["app/texts/history.sql"] },
  "APP-96": { state: "ready", p: 1, epic: "IDEA-7", cls: "small", ok: 160, touches: ["app/texts/history.tsx"] },
  "APP-97": { state: "ready", p: 2, epic: "IDEA-7", cls: "small", ok: 160, deps: ["APP-96"], touches: ["app/texts/diff.tsx"] },
  "APP-01": { state: "running", p: 1 },
  "APP-50": { state: "review", p: 1, epic: "APP-01", cls: "small", touches: ["app/sites/"] },
  "APP-93": { state: "ready", p: 1, epic: "APP-01", cls: "medium", touches: ["app/audit/export.ts"] },
  "APP-16": { state: "done", epic: "APP-01", cls: "small" },
  "APP-37": { state: "done", p: 3, epic: "APP-01", cls: "small" },
  "APP-74": { state: "backlog", epic: "APP-01", deps: ["APP-50"], touches: ["app/policy/"] },
  "APP-71": { state: "blocked", p: 0, cls: "small", block: ["needs_input", "Two redirect targets disagree."], ask: "Which redirect target is the canonical one?" },
  "APP-81": { state: "ready", cls: "small", ok: 50 },
  "APP-82": { state: "running", p: 1, cls: "medium", ok: 21, opened: true },
  "APP-83": {
    state: "blocked", p: 1, cls: "small", ok: 30, opened: true, block: ["needs_input", LONG_QUESTION], ask: LONG_QUESTION,
  },
  "APP-84": { state: "ready", p: 3, cls: "small", ok: -3 },
  "OPS-20": { state: "ready", p: 0 },
  "OPS-26": { state: "landing", p: 0, epic: "OPS-20", cls: "risky", touches: ["cmd/server/"] },
  "OPS-38": { state: "ready", p: 0, epic: "OPS-20", cls: "risky", deps: ["OPS-26"], touches: ["internal/http/"] },
  "REV-09": { state: "proposed", source: "signal" },
  "HUD-01": { state: "running", p: 1 },
  "HUD-00": { state: "done", p: 1, epic: "HUD-01" },
  "HUD-07": { state: "done", epic: "HUD-01" },
  "HUD-11": { state: "ready", p: 1, epic: "HUD-01", cls: "medium", touches: ["web/src/views/"] },
  "HUD-03": { state: "watching", p: 1, epic: "HUD-01", cls: "medium" },
  "HUD-05": { state: "backlog", epic: "HUD-01", deps: ["HUD-03"] },
  "BOT-12": { state: "blocked", p: 1, cls: "small", block: ["transient", "The testnet answered 502 three times in a row."] },
  "BOT-14": { state: "ready", cls: "medium" },
  "NTS-02": { state: "backlog", p: 3 },
  "SBX-01": { state: "proposed", p: 3, source: "agent" },
  "IDEA-01": { state: "ready", cls: "small" },
};

/** The spec of the items a screen is judged on; the rest get their title as the goal. */
const SPECS: Record<string, { goal: string; context: string; accept: string; out_of_scope: string }> = {
  "APP-93": {
    goal: "A person can export the audit log of one site as CSV.\nThe file opens in a spreadsheet with no clean-up.",
    context: "The list is app/audit/list.tsx. The export format is agreed in https://example.com/demo-app/export-format.",
    accept: "- 10,000 rows export in under 5 s\n- dates are ISO 8601, in UTC\n- the button says when the export fails",
    out_of_scope: "PDF, and scheduled exports.",
  },
  "APP-71": {
    goal: "One redirect for the old host, with no loop.",
    context: "Both rules live in deploy/ingress.yaml.",
    accept: "- curl -I on the old host answers 308 once\n- no other host changes",
    out_of_scope: "",
  },
  "REV-09": {
    goal: "The nightly check fails with \"context deadline exceeded\" on 3 of the last 7 nights.",
    context: "Seen in the check's log. The step that times out is the export of the large fixture.",
    accept: "- 7 nights in a row are green",
    out_of_scope: "",
  },
  "APP-01": { goal: "The dashboard says what state a site is in, and lets a person take the data out.", context: "", accept: "Every task below is done.", out_of_scope: "" },
};

const AGENTS = ["orchestrator", "frontend-dev", "backend-dev", "reviewer", "qa-verifier", "architect", "brand-designer"];
const MODELS = ["claude-opus-5-5", "claude-sonnet-5", "claude-haiku-4-5"] as const;
const EFFORTS: Effort[] = ["low", "medium", "high", "xhigh", "max"];
// Non-Bash tools: no command head, no exit code (as the brain reports them).
const PLAIN_TOOLS = ["Read", "Edit", "Grep"];

// USD per million tokens: input, output, cache read, cache write. Mock rates, not a price list.
const RATES: Record<string, [number, number, number, number]> = {
  "claude-opus-5-5": [5, 25, 0.5, 6.25],
  "claude-sonnet-5": [3, 15, 0.3, 3.75],
  "claude-haiku-4-5": [1, 5, 0.1, 1.25],
};

export { totalTokens };

export function costOf(model: string, t: Tokens): number {
  const r = RATES[model] ?? [3, 15, 0.3, 3.75];
  const usd = (t.input * r[0] + t.output * r[1] + t.cache_read * r[2] + t.cache_write * r[3]) / 1e6;
  return Math.round(usd * 10_000) / 10_000;
}

export interface MockOptions {
  seed?: number;
  now?: () => number;
  latencyMs?: number;
  tickMs?: number;
  /** The browser is already the owner's. Without it, `#/owner/demo` makes it so. */
  owner?: boolean;
}

const NEXT: Record<string, { who: string; text: string }> = {
  "demo-app": { who: "lane", text: "Ultron takes it up at its next free turn, unless a usage limit holds it." },
  "demo-hud": { who: "session", text: "The open session was waiting for it and takes it up now." },
};
const nextOf = (slug: string) =>
  NEXT[slug] ?? { who: "nobody", text: `Nobody is working on this project: open a session in its folder, or start its loop with "ultron lane service install ${slug}".` };

/** The journal that would have led a row to its state. */
function journalOf(b: BoardItem, runs: AgentRun[]): BoardItemDetail["events"] {
  const out: NonNullable<BoardItemDetail["events"]> = [];
  const from = Date.parse(b.created_at ?? "");
  const say = (op: string, by: string, data: Record<string, unknown> = {}) =>
    out.push({ seq: 100 + out.length, op, by, channel: "api", at: iso(from + out.length * 20 * 60_000), data });
  const spec = { title: b.title, ...b.body, priority: b.priority, deps: b.deps, touches: b.touches };
  const filed = b.source?.kind === "signal" ? "brain" : b.kind === "epic" || b.kind === "idea" ? "operator" : "agent";
  say(filed === "operator" ? "add" : "propose", filed, { project: b.project_slug, kind: b.kind, ...spec });
  if (b.state === "proposed") return out;
  if (filed !== "operator") say("approve", "operator");
  if (b.class) say("set", "operator", { class: b.class, checks: ["check"] });
  if (b.kind === "epic" || b.state === "backlog") return out;
  say("ready", "brain");
  if (b.lane_until) say("grant", "operator", { lane_until: b.lane_until });
  if (b.state === "ready") return out;
  const first = runs.filter((r) => r.item === b.id).at(-1);
  say("claim", "agent", { holder: BOARD[b.id]?.opened ? LANE_HOLDER : (first?.id ?? "worker-1"), claim_gen: 1 });
  if (b.state === "running" && BOARD[b.id]?.opened) say("renew", "brain", { lease_s: 7200 });
  if (b.state === "blocked") say("block", "agent", { block_kind: b.block?.kind, reason: b.questions?.[0]?.text ?? b.block?.reason });
  if (b.state === "running" || b.state === "blocked") return out;
  say("review", "brain", { head_sha: "0f3c9a1".padEnd(40, "0") });
  if (b.state === "review") return out;
  say("land", "brain", { head_sha: "0f3c9a1".padEnd(40, "0"), review_run: "review-1" });
  if (b.state === "landing") return out;
  say("watch", "brain", { landed_sha: "0f3c9a1".padEnd(40, "0") });
  if (b.state === "done") say("done", "brain");
  return out;
}

interface World {
  projects: Project[];
  sessions: Session[];
  runs: AgentRun[];
  tools: ToolRun[];
  board: BoardItem[];
  limits: Limits;
  seq: number;
}

const CODEX_MODEL = "gpt-5-codex";

type Provider = Pick<AgentRun, "harness" | "backend">;

/** Mostly Claude Code on Anthropic, some Codex runs, and one older row with no known backend. */
function providerFor(slug: string, i: number): Provider {
  if (slug === "demo-hud" && i === 1) return { harness: "claude-code", backend: null };
  if (i % 6 === 2) return { harness: "codex", backend: "openai" };
  return { harness: "claude-code", backend: "anthropic" };
}

function iso(ms: number): string {
  return new Date(ms).toISOString();
}

function pick<T>(rnd: () => number, xs: readonly T[]): T {
  return xs[Math.floor(rnd() * xs.length)] as T;
}

function tokensFor(rnd: () => number, minutes: number, model: string): Tokens {
  const scale = model.includes("haiku") ? 0.4 : model.includes("sonnet") ? 0.7 : 1;
  const k = Math.max(1, minutes) * scale;
  return {
    input: Math.round(k * (1_500 + rnd() * 3_000)),
    output: Math.round(k * (400 + rnd() * 900)),
    cache_read: Math.round(k * (60_000 + rnd() * 120_000)),
    cache_write: Math.round(k * (4_000 + rnd() * 8_000)),
  };
}

function buildWorld(rnd: () => number, now: number): World {
  const sessions: Session[] = [];
  const runs: AgentRun[] = [];
  const tools: ToolRun[] = [];
  let seq = 0;

  for (const p of PROJECTS) {
    const weight = p.slug === "demo-app" ? 34 : p.slug === "demo-hud" ? 14 : p.tier === "telemetry" ? 3 : 6;
    for (let i = 0; i < weight; i++) {
      const start = now - rnd() * 7 * DAY;
      const sid = `ses_${(++seq).toString(36).padStart(5, "0")}`;
      const picked = i % 5 === 0 ? MODELS[0] : pick(rnd, MODELS);
      // Chosen by index, not rnd, so the seeded world stays the same.
      const prov = providerFor(p.slug, i);
      const model = prov.harness === "codex" ? CODEX_MODEL : picked;
      const end = Math.min(now - 60_000, start + (20 + rnd() * 160) * 60_000);
      sessions.push({
        id: sid, project_slug: p.slug, host_id: p.host,
        channel: pick(rnd, ["terminal", "terminal", "remote_control", "headless"] as const),
        model, ...prov, started_at: iso(start), ended_at: iso(end),
      });
      // One session: a main run and the subagents it spawned.
      const add = (agent: string, kind: "main" | "subagent", from: number, to: number, over: Partial<AgentRun> = {}) => {
        const minutes = (to - from) / 60_000;
        const [item] = kind === "main" ? ["—"] : pick(rnd, ITEMS[p.slug] ?? [["—", ""]]);
        const roll = rnd();
        const tk = tokensFor(rnd, minutes, model);
        runs.push({
          id: `run_${(++seq).toString(36).padStart(5, "0")}`, session_id: sid, project_slug: p.slug, host_id: p.host,
          item: item === "—" ? null : item, agent, kind, model, effort: rnd() < 0.1 ? null : pick(rnd, EFFORTS), ...prov,
          status: roll < 0.8 ? "done" : roll < 0.88 ? "killed" : roll < 0.94 ? "limit_hit" : "failed",
          started_at: iso(from), last_seen: iso(to), ended_at: iso(to),
          tokens: tk, cost_usd: costOf(model, tk), tool_calls: Math.round(minutes * (1 + rnd() * 3)), tool_denied: seq % 9 === 0 ? 1 : 0, ...over,
        });
      };
      add("orchestrator", "main", start, end);
      const subs = 1 + Math.floor(rnd() * 3);
      for (let k = 0; k < subs; k++) {
        const from = start + rnd() * (end - start) * 0.6;
        add(pick(rnd, AGENTS.slice(1)), "subagent", from, Math.min(end, from + (4 + rnd() * 60) * 60_000));
      }
      // Noise, as the projector really writes it: an untyped subagent the reaper killed, with no usage.
      if (i % 3 === 0) add("subagent", "subagent", start, end, { item: null, status: "killed", tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0 }, cost_usd: 0, tool_calls: 0, tool_denied: 0 });
    }
  }

  // Live runs: what the HUD pulses on.
  const live: [string, string, string, Effort][] = [
    ["demo-app", "APP-93", "backend-dev", "high"],
    ["demo-app", "APP-50", "frontend-dev", "high"],
    ["demo-app", "", "orchestrator", "xhigh"],
    ["demo-hud", "HUD-00", "frontend-dev", "high"],
    ["demo-bot", "BOT-14", "backend-dev", "medium"],
  ];
  // Runs of one project share its open session: a main run and its subagents.
  const liveSession = new Map<string, string>();
  for (const [slug, item, agent, effort] of live) {
    const host = PROJECTS.find((x) => x.slug === slug)?.host ?? "mac-1";
    const start = now - (5 + rnd() * 50) * 60_000;
    const sid = liveSession.get(slug) ?? `ses_${(++seq).toString(36).padStart(5, "0")}`;
    const model = agent === "orchestrator" || effort !== "medium" ? MODELS[0] : MODELS[1];
    if (!liveSession.has(slug)) sessions.push({ id: sid, project_slug: slug, host_id: host, channel: "terminal", model, harness: "claude-code", backend: "anthropic", started_at: iso(start), ended_at: null });
    liveSession.set(slug, sid);
    const tk = tokensFor(rnd, (now - start) / 60_000, model);
    runs.push({
      id: `run_${(++seq).toString(36).padStart(5, "0")}`, session_id: sid, project_slug: slug, host_id: host,
      item: item || null, agent, kind: agent === "orchestrator" ? "main" : "subagent", model, effort, harness: "claude-code", backend: "anthropic",
      // The main run waits for its operator: idle, still live.
      status: agent === "orchestrator" ? "idle" : "running", started_at: iso(start), last_seen: iso(now), ended_at: null,
      tokens: tk, cost_usd: costOf(model, tk), tool_calls: Math.round(((now - start) / 60_000) * 2), tool_denied: 0,
    });
  }

  const cmds: [string, string][] = [
    ["npm run typecheck", "tsc"], ["npm run lint:check", "eslint"], ["go test ./...", "gotest"],
    ["npm run build", "next-build"], ["git status --porcelain", "none"], ["docker compose ps", "table"],
  ];
  for (const r of runs.slice(-40)) {
    const n = 1 + Math.floor(rnd() * 3);
    for (let i = 0; i < n; i++) {
      const [cmd, filter] = pick(rnd, cmds);
      const raw = Math.round(2_000 + rnd() * 400_000);
      const started = Date.parse(r.started_at) + rnd() * 30 * 60_000;
      const duration = Math.round(300 + rnd() * 90_000);
      tools.push(rnd() < 0.2 ? plainTool(`tr_${(++seq).toString(36).padStart(5, "0")}`, r, pick(rnd, PLAIN_TOOLS), started) : {
        id: `tr_${(++seq).toString(36).padStart(5, "0")}`, run_id: r.id, project_slug: r.project_slug, tool: "Bash", cmd_head: cmd,
        exit_code: rnd() < 0.85 ? 0 : 1, duration_ms: duration, raw_bytes: raw,
        kept_bytes: Math.round(raw * (0.02 + rnd() * 0.1)), filter,
        raw_state: rnd() < 0.9 ? "stored" : rnd() < 0.5 ? "dropped_size" : "dropped_secret",
        started_at: iso(started), finished_at: iso(started + duration),
      });
    }
  }

  // One live run outside every project. Added last and with fixed numbers, so the seeded world stays the same.
  const strayTokens: Tokens = { input: 9_000, output: 3_000, cache_read: 240_000, cache_write: 20_000 };
  runs.push({
    id: "run_other", session_id: "ses_other", project_slug: "_other", host_id: "mac-1", item: null, agent: "main", kind: "main",
    model: MODELS[0], effort: "high", harness: "claude-code", backend: "anthropic", status: "running",
    started_at: iso(now - 12 * 60_000), last_seen: iso(now), ended_at: null,
    tokens: strayTokens, cost_usd: costOf(MODELS[0], strayTokens), tool_calls: 14, tool_denied: 0,
  });

  // The session Ultron opened on APP-82, with fixed numbers for the same reason.
  runs.push({
    id: "run_lane", session_id: "1a2b3c4d-0000-4000-8000-000000000000", project_slug: "demo-app", host_id: "mac-1", item: "APP-82", agent: "main", kind: "main",
    model: MODELS[0], effort: "high", harness: "claude-code", backend: "anthropic", status: "running",
    started_at: iso(now - 34 * 60_000), last_seen: iso(now), ended_at: null,
    tokens: strayTokens, cost_usd: costOf(MODELS[0], strayTokens), tool_calls: 41, tool_denied: 0,
  });

  const FOLDED: Partial<Record<ItemState, string>> = { proposed: "backlog", landing: "review", watching: "review" };
  const board: BoardItem[] = [];
  for (const p of [...PROJECTS, { slug: ITEMS_ONLY }]) {
    const epics = EPICS[p.slug] ?? [];
    const rows = [...epics, ...(ITEMS[p.slug] ?? []), ...(LANE[p.slug] ?? [])];
    rows.forEach(([id, title], i) => {
      const seed = BOARD[id] ?? { state: "backlog" };
      const idea = seed.idea !== undefined;
      const epic = epics.some(([e]) => e === id);
      const mine = runs.filter((r) => r.item === id).sort((a, b) => Date.parse(b.started_at) - Date.parse(a.started_at));
      const state: ItemState = mine.some((r) => r.ended_at === null) ? "running" : seed.state;
      const idle = state === "proposed" || state === "backlog" || state === "ready";
      const ran = idle || epic ? [] : mine;
      const kids = Object.entries(BOARD).filter(([, s]) => s.epic === id);
      const blocked = state === "blocked" && seed.block ? seed.block : null;
      const at = now - (rows.length - i) * 5 * HOUR;
      board.push({
        id, title, project_slug: p.slug,
        column: FOLDED[state] ?? state,
        agent: ran[0]?.agent ?? null,
        tokens: ran.reduce((s, r) => s + totalTokens(r.tokens), 0),
        run_id: ran[0]?.id ?? null,
        kind: epic ? "epic" : idea ? "idea" : "task", parent: seed.epic ?? null, state, priority: seed.p ?? 2, order: i,
        deps: seed.deps ?? [], waiting_on: (seed.deps ?? []).filter((d) => BOARD[d]?.state !== "done"), touches: seed.touches ?? [],
        body: idea ? { context: seed.idea } : SPECS[id] ?? { goal: `${title}.`, context: (seed.touches ?? []).join(", "), accept: "", out_of_scope: "" },
        checks: seed.cls ? ["check"] : [], origin_trust: epic || idea ? "operator" : seed.source === "signal" ? "code" : "agent",
        source: seed.source ? { kind: seed.source, external_id: "", url: "" } : null,
        class: seed.cls ?? null,
        block: blocked ? { kind: blocked[0], reason: blocked[1], count: 1 } : null,
        questions: blocked && seed.ask ? [{ seq: i + 1, text: seed.ask, at: iso(at + HOUR) }] : [],
        progress: epic ? { done: kids.filter(([, s]) => s.state === "done").length, total: kids.length } : null,
        branch: idle || epic || idea ? null : `item/${id}`,
        landed_sha: state === "done" && !epic ? "0f3c9a1" : null,
        lane_until: seed.ok === undefined ? null : iso(now + seed.ok * HOUR),
        run_after: blocked?.[0] === "transient" ? iso(now + HOUR) : null,
        created_at: iso(at), updated_at: iso(at + HOUR),
      });
    });
  }

  // Runs draw their item at random: one the board says nobody worked on does not count this run.
  const idleIds = new Set(board.filter((b) => !b.run_id).map((b) => b.id));
  for (const r of runs) if (r.item && idleIds.has(r.item)) r.item_unlinked = true;

  const projects: Project[] = PROJECTS.map((p) => ({
    slug: p.slug, root_path: `/Users/alice/code/${p.slug}`, tier: p.tier, host: p.host,
    first_seen: iso(now - (20 + rnd() * 30) * DAY), last_seen: iso(now - rnd() * HOUR),
    live_agents: 0, runs_today: 0, spend_today_usd: 0, spend_week_usd: 0, tokens_week: 0,
  }));
  const none = { root_path: null, live_agents: 0, runs_today: 0, spend_today_usd: null, spend_week_usd: null, tokens_week: 0 };
  projects.unshift({ ...none, slug: "_other", tier: "telemetry", host: "mac-1", first_seen: iso(now - 20 * DAY), last_seen: iso(now) });
  projects.push({ ...none, slug: ITEMS_ONLY, tier: null, first_seen: null, last_seen: null });

  return {
    projects, sessions, runs, tools, board, seq,
    limits: {
      meters: [
        {
          id: "anthropic-plan", sampled_at: iso(now), windows: [
            { minutes: 300, utilization: 42, resets_at: iso(now + 2 * HOUR + 13 * 60_000), sampled_at: iso(now) },
            { minutes: 10080, utilization: 80, resets_at: iso(now + 26 * 60_000), sampled_at: iso(now) },
          ],
        },
        // The source reports the 7-day window only; unused since its reset, so it is stale.
        { id: "openai-plan", sampled_at: iso(now - 9 * DAY), windows: [{ minutes: 10080, utilization: null, resets_at: iso(now - 2 * DAY), sampled_at: iso(now - 9 * DAY) }] },
      ],
    },
  };
}

function plainTool(id: string, r: AgentRun, tool: string, started: number): ToolRun {
  return {
    id, run_id: r.id, project_slug: r.project_slug, tool, cmd_head: null, exit_code: null, duration_ms: null,
    raw_bytes: null, kept_bytes: null, filter: null, raw_state: null, started_at: iso(started), finished_at: iso(started),
  };
}

// The brain buckets days in UTC.
function startOfDay(ms: number): number {
  return ms - (ms % DAY);
}

function withTotals(w: World, now: number): Project[] {
  const today = startOfDay(now);
  const week = now - 7 * DAY;
  return w.projects.map((p) => {
    const mine = w.runs.filter((r) => r.project_slug === p.slug);
    const since = (t: number) => mine.filter((r) => Date.parse(r.started_at) >= t);
    return {
      ...p,
      live_agents: mine.filter((r) => r.ended_at === null).length,
      runs_today: since(today).length,
      spend_today_usd: round2(since(today).reduce((s, r) => s + (r.cost_usd ?? 0), 0)),
      spend_week_usd: round2(since(week).reduce((s, r) => s + (r.cost_usd ?? 0), 0)),
      tokens_week: since(week).reduce((s, r) => s + totalTokens(r.tokens), 0),
    };
  });
}

function round2(n: number): number {
  return Math.round(n * 100) / 100;
}

/** Pages like the brain: newest first, `limit` (default 50, max 200), opaque cursor. */
export function filterRuns(runs: AgentRun[], f: RunFilter = {}): RunPage {
  const out = runs.filter((r) => matchesRun(r, f));
  out.sort((a, b) => Date.parse(b.started_at) - Date.parse(a.started_at) || b.id.localeCompare(a.id));
  const from = f.cursor ? Number(f.cursor) || 0 : 0;
  const n = Math.min(200, f.limit ?? 50);
  return { runs: out.slice(from, from + n), next: from + n < out.length ? String(from + n) : null };
}

export function createMockAdapter(opts: MockOptions = {}): UltronAdapter {
  const now = opts.now ?? Date.now;
  const rnd = mulberry32(opts.seed ?? 7730);
  const w = buildWorld(rnd, now());
  let owner = opts.owner ?? false;
  /** The journals that this page wrote to. */
  const written = new Map<string, NonNullable<BoardItemDetail["events"]>>();
  const journal = (b: BoardItem) => written.get(b.id) ?? journalOf(b, filterRuns(w.runs, { limit: 200 }).runs) ?? [];
  const detail = (b: BoardItem) => toDetail({ ...b, events: journal(b), next: b.state === "ready" ? nextOf(b.project_slug) : null });
  /** What the brain refuses of every text, whoever sends it. */
  const accept = (text: string) => {
    if (!owner) throw new ApiError(401, "unauthorized", "not the owner's browser");
    if (/password\s*[:=]/i.test(text)) throw new ApiError(422, "secret_detected", "the text holds a secret");
  };
  const latency = opts.latencyMs ?? 0;
  const tickMs = opts.tickMs ?? 1_600;

  const respond = <T>(v: () => T, signal?: AbortSignal): Promise<T> =>
    new Promise((resolve, reject) => {
      if (signal?.aborted) return reject(new DOMException("aborted", "AbortError"));
      const done = () => {
        try {
          resolve(structuredClone(v()));
        } catch (e) {
          reject(e);
        }
      };
      if (latency <= 0) return done();
      const t = setTimeout(done, latency);
      signal?.addEventListener("abort", () => {
        clearTimeout(t);
        reject(new DOMException("aborted", "AbortError"));
      });
    });

  function tick(emit: (e: StreamEvent) => void) {
    const t = now();
    const at = iso(t);
    const running = w.runs.filter((r) => r.status === "running");
    for (const r of w.runs.filter((x) => x.ended_at === null)) {
      const add = tokensFor(rnd, 0.05 + rnd() * 0.15, r.model ?? "");
      r.tokens = {
        input: r.tokens.input + add.input, output: r.tokens.output + add.output,
        cache_read: r.tokens.cache_read + add.cache_read, cache_write: r.tokens.cache_write + add.cache_write,
      };
      r.cost_usd = costOf(r.model ?? "", r.tokens);
      r.tool_calls += rnd() < 0.6 ? 1 : 0;
      r.last_seen = at;
      emit({ type: "run.progress", at, run_id: r.id, status: r.status, tokens: r.tokens, cost_usd: r.cost_usd, tool_calls: r.tool_calls, tool_denied: r.tool_denied, last_seen: at });
    }
    const roll = rnd();
    if (roll < 0.1 && running.length > 2) {
      const r = pick(rnd, running.filter((x) => x.agent !== "orchestrator"));
      if (r) {
        const s = rnd();
        r.status = s < 0.8 ? "done" : s < 0.9 ? "failed" : "killed";
        r.ended_at = at;
        emit({ type: "run.finished", at, run_id: r.id, status: r.status, ended_at: at });
      }
    } else if (roll < 0.2 && running.length < 7) {
      const p = pick(rnd, PROJECTS.slice(0, 3));
      const [item] = pick(rnd, ITEMS[p.slug] ?? [["", ""]]);
      const model = pick(rnd, MODELS);
      const open = w.runs.find((x) => x.project_slug === p.slug && x.ended_at === null);
      const run: AgentRun = {
        id: `run_${(++w.seq).toString(36).padStart(5, "0")}`, session_id: open?.session_id ?? `ses_${(++w.seq).toString(36).padStart(5, "0")}`,
        project_slug: p.slug, host_id: p.host, item: item || null, agent: pick(rnd, AGENTS.slice(1)), kind: "subagent", model,
        effort: pick(rnd, EFFORTS), harness: "claude-code", backend: "anthropic", status: "running", started_at: at, last_seen: at, ended_at: null,
        tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0 }, cost_usd: 0, tool_calls: 0, tool_denied: 0,
      };
      w.runs.push(run);
      emit({ type: "run.started", at, run: structuredClone(run) });
    } else if (roll < 0.35 && running.length) {
      const r = pick(rnd, running);
      const raw = Math.round(5_000 + rnd() * 200_000);
      const duration = Math.round(800 + rnd() * 40_000);
      const id = `tr_${(++w.seq).toString(36).padStart(5, "0")}`;
      const tool: ToolRun = rnd() < 0.25 ? plainTool(id, r, pick(rnd, PLAIN_TOOLS), t) : {
        id, run_id: r.id, project_slug: r.project_slug, tool: "Bash",
        cmd_head: pick(rnd, ["npm run typecheck", "go test ./...", "npm run build", "go vet ./..."]),
        exit_code: rnd() < 0.85 ? 0 : 1, duration_ms: duration, raw_bytes: raw,
        kept_bytes: Math.round(raw * 0.05), filter: "auto", raw_state: "stored", started_at: iso(t - duration), finished_at: at,
      };
      w.tools.push(tool);
    }
    if (rnd() < 0.25) {
      const bump = (lw: LimitWindow): LimitWindow => ({
        ...lw, sampled_at: at,
        utilization: lw.utilization === null ? null : Math.min(100, lw.utilization + (lw.minutes <= 300 ? 0.2 : 0.04)),
      });
      w.limits = { meters: w.limits.meters.map((m) => ({ ...m, sampled_at: at, windows: m.windows.map(bump) })) };
      emit({ type: "limits.updated", at, limits: structuredClone(w.limits) });
    }
  }

  return {
    kind: "mock",
    listProjects: (s) => respond(() => withTotals(w, now()), s),
    getProject: (slug, s) =>
      respond((): ProjectDetail => {
        const project = withTotals(w, now()).find((p) => p.slug === slug);
        if (!project) throw new ApiError(404, "not_found", "no such resource");
        return {
          project,
          sessions: w.sessions.filter((x) => x.project_slug === slug).sort((a, b) => b.started_at.localeCompare(a.started_at)).slice(0, 12),
          tool_runs: w.tools.filter((x) => x.project_slug === slug).sort((a, b) => b.started_at.localeCompare(a.started_at)).slice(0, 15),
        };
      }, s),
    listRuns: (f, s) => respond(() => filterRuns(w.runs, f), s),
    getRun: (id, s) =>
      respond(() => {
        const r = w.runs.find((x) => x.id === id);
        if (!r) throw new ApiError(404, "not_found", "no such resource");
        return r;
      }, s),
    getLimits: (s) => respond(() => w.limits, s),
    getBoard: (project, s) => respond(() => ({ items: toItems(w.board.filter((b) => project === "all" || b.project_slug === project.toLowerCase())), cut: [] }), s),
    getItem: (id, s) =>
      respond(() => {
        const b = w.board.find((x) => x.id === id);
        if (!b) throw new ApiError(404, "not_found", "no such resource");
        return detail(b);
      }, s),
    ownerSession: (s) => respond(() => ({ owner, since: owner ? iso(now()) : null }), s),
    openOwner: (code) =>
      respond(() => {
        if (code !== "demo") throw new ApiError(401, "owner_code", "the code is wrong, used or old");
        owner = true;
      }),
    closeOwner: () => respond(() => void (owner = false)),
    answerItem: (id, answer, question) =>
      respond(() => {
        accept(answer);
        const b = w.board.find((x) => x.id === id);
        if (!b) throw new ApiError(404, "not_found", "no such resource");
        const events = journal(b);
        if (b.state !== "blocked" || events.findLast((e) => e.op === "block")?.seq !== question) throw new ApiError(409, "stale_question", "that is not the open question");
        const at = iso(now());
        written.set(id, [...events, { seq: (events.at(-1)?.seq ?? 0) + 1, op: "unblock", by: "operator", channel: "web", at, data: { answer } }]);
        Object.assign(b, { state: "ready", column: "ready", block: null, questions: [], updated_at: at } satisfies Partial<BoardItem>);
        return detail(b);
      }),
    sendIdea: (project, text) =>
      respond(() => {
        accept(text);
        const at = iso(now());
        const title = (text.trim().split("\n")[0] ?? "").slice(0, 80);
        const b: BoardItem = {
          id: `IDEA-${++w.seq}`, title, project_slug: project, column: "ready", agent: null, tokens: 0, run_id: null, kind: "idea", state: "ready", priority: 1,
          body: { context: text }, origin_trust: "operator", lane_until: iso(now() + 7 * DAY), created_at: at, updated_at: at,
        };
        w.board.push(b);
        return detail(b);
      }),
    subscribe(onEvent, onState?: (st: StreamState) => void) {
      onState?.("open");
      const id = setInterval(() => tick(onEvent), tickMs);
      return () => {
        clearInterval(id);
        onState?.("closed");
      };
    },
  };
}
