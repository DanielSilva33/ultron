import type { AgentRun } from "../api/types";
import { formatRelative } from "./format";
import { isLive } from "./live";

type Tone = "ok" | "bad" | "warn" | "info" | "neutral";

/** A run's status as a short label. A run that went silent is not shown as running. */
export function statusOf(r: AgentRun, now: number): { label: string; tone: Tone } {
  if (isLive(r, now)) return r.status === "idle" ? { label: "Idle", tone: "neutral" } : { label: "Running", tone: "info" };
  switch (r.status) {
    case "done": return { label: "Done", tone: "ok" };
    case "failed": return { label: "Failed", tone: "bad" };
    case "limit_hit": return { label: "Limit hit", tone: "warn" };
    case "killed": return { label: "Killed", tone: "warn" };
    case "running":
    case "idle": return { label: "Silent", tone: "warn" };
    default: return { label: r.status.replaceAll("_", " "), tone: "neutral" };
  }
}

/** Why a run is where it is, as a sentence. */
export function endWords(r: AgentRun, now: number): string {
  if (isLive(r, now)) return r.status === "idle" ? "Alive, waiting for its next turn." : "Working now.";
  switch (r.status) {
    case "done": return "Finished on its own.";
    case "failed": return "Ended with an error.";
    case "limit_hit": return "Stopped by a usage limit of the plan.";
    case "killed": return "Closed by Ultron: the agent went away without saying it was done.";
    case "running":
    case "idle": return `No sign of life since ${formatRelative(r.last_seen, now)}. It never said it ended.`;
    default: return `Ended with the status "${r.status}".`;
  }
}

/** Live runs first, then the newest. */
export function liveFirst(rows: AgentRun[], now: number): AgentRun[] {
  return [...rows].sort((a, b) => Number(isLive(b, now)) - Number(isLive(a, now)) || Date.parse(b.started_at) - Date.parse(a.started_at));
}
