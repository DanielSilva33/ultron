import type { AgentRun } from "../api/types";
import { totalTokens } from "./format";
import { isLive } from "./live";

// Pure shaping for the runs board: window, status chips, noise, session groups.

export type Bucket = "live" | "done" | "killed" | "failed";
export type Chip = Bucket | "denied";
export const CHIPS: Chip[] = ["live", "done", "killed", "failed", "denied"];
export const CHIP_LABEL: Record<Chip, string> = { live: "Live", done: "Done", killed: "Killed", failed: "Failed", denied: "Denied" };

export type Range = "24h" | "7d" | "all";
export const RANGES: Range[] = ["24h", "7d", "all"];
const RANGE_MS: Record<Range, number> = { "24h": 86_400_000, "7d": 7 * 86_400_000, all: Infinity };

/** Failed also holds limit hits, stale and unknown statuses: the row shows the real one. */
export function bucketOf(r: AgentRun, now: number): Bucket {
  if (isLive(r, now)) return "live";
  if (r.status === "done") return "done";
  if (r.status === "killed") return "killed";
  return "failed";
}

/** Denied cuts across buckets: any run with a denied tool call. */
export function matchesChip(r: AgentRun, chip: Chip | null, now: number): boolean {
  if (chip === null) return true;
  return chip === "denied" ? r.tool_denied > 0 : bucketOf(r, now) === chip;
}

export function chipCounts(rows: AgentRun[], now: number): Record<Chip, number> {
  const n: Record<Chip, number> = { live: 0, done: 0, killed: 0, failed: 0, denied: 0 };
  for (const r of rows) {
    n[bucketOf(r, now)] += 1;
    if (r.tool_denied > 0) n.denied += 1;
  }
  return n;
}

/** Live runs are always in range; a finished run counts from its end. */
export function inRange(r: AgentRun, range: Range, now: number): boolean {
  if (range === "all" || isLive(r, now)) return true;
  return now - (Date.parse(r.ended_at ?? r.last_seen) || 0) < RANGE_MS[range];
}

/**
 * Rows hidden by default: an untyped subagent the reaper killed, or a finished
 * run that used no token, had no denial and did not fail. A live run is never noise.
 */
export function isNoise(r: AgentRun, now: number): boolean {
  if (isLive(r, now)) return false;
  if (r.kind === "subagent" && (r.agent === "subagent" || r.agent === "") && r.status === "killed") return true;
  return totalTokens(r.tokens) === 0 && r.tool_denied === 0 && bucketOf(r, now) !== "failed";
}
