import type { AgentRun, Limits, StreamEvent } from "../api/types";

// Folds snapshots and the SSE stream into what the screens read. Pure: tests drive it directly.

export interface LiveState {
  runs: AgentRun[];
  limits: Limits | null;
}

/** The brain's live window: a run unseen for longer is not live, whatever its status says. */
export const LIVE_WINDOW_MS = 30 * 60_000;

export function isLive(r: AgentRun, now = Date.now()): boolean {
  return (r.status === "running" || r.status === "idle") && !r.ended_at && now - Date.parse(r.last_seen) < LIVE_WINDOW_MS;
}

/** Agents at work: an idle one is alive, not running. */
export const running = (live: AgentRun[]) => live.filter((r) => r.status !== "idle");

const seenAt = (r: AgentRun) => Date.parse(r.last_seen) || 0;
const laterOf = (a: string, b: string) => ((Date.parse(b) || 0) > (Date.parse(a) || 0) ? b : a);

export function applyEvent(s: LiveState, e: StreamEvent): LiveState {
  switch (e.type) {
    case "run.started": {
      const known = s.runs.find((r) => r.id === e.run.id);
      // A restarted brain re-announces live runs: refresh the row.
      if (known) return seenAt(e.run) > seenAt(known) ? { ...s, runs: s.runs.map((r) => (r.id === known.id ? e.run : r)) } : s;
      return { ...s, runs: [e.run, ...s.runs] };
    }
    case "run.progress": {
      if (!s.runs.some((r) => r.id === e.run_id)) return s;
      const patch = { status: e.status, tokens: e.tokens, cost_usd: e.cost_usd, tool_calls: e.tool_calls, tool_denied: e.tool_denied, last_seen: e.last_seen };
      return { ...s, runs: s.runs.map((r) => (r.id === e.run_id ? { ...r, ...patch } : r)) };
    }
    case "run.finished": {
      if (!s.runs.some((r) => r.id === e.run_id)) return s;
      return {
        ...s,
        // last_seen moves to the end, so a snapshot fetched before the finish cannot reopen the run.
        runs: s.runs.map((r) => (r.id === e.run_id ? { ...r, status: e.status, ended_at: e.ended_at, last_seen: laterOf(r.last_seen, e.ended_at) } : r)),
      };
    }
    case "limits.updated":
      return { ...s, limits: e.limits };
    default:
      // A type this build does not know changes nothing: keep the state as it is.
      return s;
  }
}

/**
 * Lays a fresh snapshot over the current state. Frame ids are not replayed
 * across reconnects, so the snapshot is the truth; a row the stream moved
 * past the snapshot (newer last_seen) keeps its streamed value, and a
 * streamed run the snapshot does not list stays while it is live.
 */
export function applySnapshot(s: LiveState, runs: AgentRun[], limits: Limits | null, now = Date.now()): LiveState {
  const mine = new Map(s.runs.map((r) => [r.id, r]));
  const listed = new Set(runs.map((r) => r.id));
  const merged = runs.map((r) => {
    const cur = mine.get(r.id);
    const newer = cur && (seenAt(cur) > seenAt(r) || (seenAt(cur) === seenAt(r) && !!cur.ended_at && !r.ended_at));
    return newer ? cur : r;
  });
  const extra = s.runs.filter((r) => !listed.has(r.id) && isLive(r, now));
  return { runs: [...extra, ...merged], limits };
}

/** Live runs first, then the recent page, one row per id. */
export function mergeRuns(live: AgentRun[], recent: AgentRun[]): AgentRun[] {
  const ids = new Set(live.map((r) => r.id));
  return [...live, ...recent.filter((r) => !ids.has(r.id))];
}
