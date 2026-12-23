// Wire types for the brain API (/v1), as internal/api/read.go emits them.
// Null means "no source yet": the UI renders an em dash, never a zero.

/** Statuses the projector writes; `killed` comes from the reaper. Any other string renders neutral. */
export const RUN_STATUSES = ["running", "idle", "done", "killed", "limit_hit", "failed"] as const;
export type KnownRunStatus = (typeof RUN_STATUSES)[number];
export type RunStatus = KnownRunStatus | (string & {});

export type Tier = "off" | "telemetry" | "standard" | "full";

/** The agent program behind a row; rows stored before it was kept read claude-code. */
export const HARNESSES = ["claude-code", "codex"] as const;
export type Harness = (typeof HARNESSES)[number];
/** The model server, as a label (never a URL); null when unknown. */
export const BACKENDS = ["anthropic", "openai", "ollama", "lmstudio", "llamacpp"] as const;
export type Backend = (typeof BACKENDS)[number];

export interface Tokens {
  input: number;
  output: number;
  cache_read: number;
  cache_write: number;
}

export interface Project {
  slug: string;
  // Null, with both dates, while the project only has items: no session was seen there yet.
  tier: Tier | (string & {}) | null;
  host?: string; // omitted when unknown
  first_seen: string | null;
  last_seen: string | null;
  root_path: string | null;
  live_agents: number;
  runs_today: number;
  spend_today_usd: number | null;
  spend_week_usd: number | null;
  tokens_week: number;
}

export interface Session {
  id: string;
  project_slug: string;
  host_id: string;
  channel: string | null;
  model: string | null;
  harness: Harness;
  backend: Backend | null;
  started_at: string;
  ended_at: string | null;
}

export interface AgentRun {
  id: string;
  session_id: string;
  project_slug: string;
  host_id: string;
  item: string | null;
  /** The item it names has no row, or no link to it yet: no board counts this run. */
  item_unlinked?: boolean;
  agent: string;
  kind: "main" | "subagent" | (string & {});
  model: string | null;
  effort: string | null; // open set: the hook passes values like "xhigh"
  harness: Harness;
  backend: Backend | null;
  status: RunStatus;
  started_at: string;
  last_seen: string;
  ended_at: string | null;
  tokens: Tokens;
  cost_usd: number | null;
  tool_calls: number;
  tool_denied: number; // calls closed as denied: see tool_denied in docs/reference.md
}

export interface ToolRun {
  id: string;
  run_id: string | null;
  project_slug: string;
  tool: string | null;
  cmd_head: string | null; // null for non-Bash tools
  exit_code: number | null;
  duration_ms: number | null;
  raw_bytes: number | null;
  kept_bytes: number | null;
  filter: string | null;
  raw_state: string | null;
  started_at: string;
  finished_at: string;
}

/** Latest sample of one window. Utilization is a percentage (may exceed 100), null once resets_at has passed. */
export interface LimitWindow {
  minutes: number;
  utilization: number | null;
  resets_at: string | null;
  sampled_at: string;
}

/** One quota (e.g. anthropic-plan); sampled_at is the newest of its windows. */
export interface LimitMeter {
  id: string;
  sampled_at: string;
  windows: LimitWindow[];
}

/** Meters sorted by id, windows by minutes. A window the source omitted is absent. */
export interface Limits {
  meters: LimitMeter[];
}

export interface ProjectDetail {
  project: Project;
  sessions: Session[];
  tool_runs: ToolRun[];
}

/**
 * A row of GET /v1/board. The first seven fields are the v0 shape (column was
 * wip, blocked or null); the rest are item rows, absent on a v0 brain.
 * `agent` and `run_id` are the newest run, `tokens` the sum of every run.
 * api/board.ts turns a row into the Item the screens read.
 */
export interface BoardItem {
  id: string;
  title: string;
  project_slug: string;
  column: string | null;
  agent: string | null;
  tokens: number;
  run_id: string | null;
  kind?: string;
  parent?: string | null;
  state?: string;
  priority?: number;
  order?: number;
  deps?: string[] | null;
  waiting_on?: unknown[] | null;
  /** Dependencies that were dropped: they no longer hold the item back. */
  dropped_deps?: string[] | null;
  touches?: string[] | null;
  body?: { goal?: string; context?: string; accept?: string; out_of_scope?: string } | null;
  /** A list row leaves its body out; GET /v1/items/{id} has it. */
  body_omitted?: boolean;
  source?: { kind: string; external_id?: string; url?: string } | null;
  class?: string | null;
  block?: { kind: string; reason: string; count: number } | null;
  questions?: { seq: number; text: string; at: string }[] | null;
  progress?: { done: number; total: number } | null;
  branch?: string | null;
  landed_sha?: string | null;
  run_after?: string | null;
  /** Until when the operator lets a session Ultron opened work on it; null when he gave no ok, or took it back. */
  lane_until?: string | null;
  created_at?: string;
  updated_at?: string;
  origin_trust?: string;
  checks?: string[] | null;
  spec_ref?: string | null;
  pr_url?: string | null;
  landed_at?: string | null;
}

/** GET /v1/items/{id}: a board row with its spec, plus its journal, oldest first. */
export interface BoardItemDetail extends BoardItem {
  events?: { seq: number; op: string; by: string; channel: string; at: string; data: unknown }[] | null;
  /** What was found on the site after the send that carried it; null until one was looked at, absent on an older brain. */
  live?: { sha: string; result: string; at: string } | null;
  /** Who takes it from here: "lane", "session" or "nobody". */
  next?: { who: string; text: string } | null;
}

/** GET /v1/owner/session: whether this browser may answer. */
export interface OwnerSession {
  owner: boolean;
  since?: string | null;
  until?: string | null;
}

export interface RunFilter {
  project?: string;
  status?: KnownRunStatus;
  model?: string;
  q?: string;
  live?: boolean;
  limit?: number;
  cursor?: string;
}

export interface RunPage {
  runs: AgentRun[];
  next: string | null; // X-Next-Cursor
}

/** The frames a screen reads. The brain also sends `tool.finished`, which none does: http.ts drops it. */
export type StreamEvent =
  | { type: "run.started"; at: string; run: AgentRun }
  | {
      type: "run.progress"; at: string; run_id: string; status: RunStatus; tokens: Tokens;
      cost_usd: number | null; tool_calls: number; tool_denied: number; last_seen: string;
    }
  | { type: "run.finished"; at: string; run_id: string; status: RunStatus; ended_at: string }
  | { type: "limits.updated"; at: string; limits: Limits };

export interface ApiErrorBody {
  error: { code: string; message: string };
  request_id?: string;
}
