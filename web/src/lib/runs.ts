import type { AgentRun, RunFilter } from "../api/types";
import { isLive } from "./live";

export function matchesRun(r: AgentRun, f: RunFilter): boolean {
  const q = f.q?.trim().toLowerCase();
  return (
    (!f.project || r.project_slug === f.project) &&
    (!f.status || r.status === f.status) &&
    (!f.model || r.model === f.model) &&
    (!f.live || isLive(r)) &&
    (!q || [r.id, r.item ?? "", r.agent, r.model ?? "", r.project_slug].some((s) => s.toLowerCase().includes(q)))
  );
}

/**
 * Overlays live stream state on a fetched page: rows take their live values,
 * runs started since the fetch join the page, and rows that no longer match
 * the filter (a "running" run that finished) drop out.
 */
export function overlayRuns(fetched: AgentRun[], live: AgentRun[], f: RunFilter): AgentRun[] {
  const byId = new Map(live.map((r) => [r.id, r]));
  const seen = new Set(fetched.map((r) => r.id));
  const newest = fetched.reduce((m, r) => Math.max(m, Date.parse(r.started_at)), 0);
  const fresh = live.filter((r) => !seen.has(r.id) && Date.parse(r.started_at) > newest);
  return [...fresh, ...fetched.map((r) => byId.get(r.id) ?? r)].filter((r) => matchesRun(r, f));
}

/** Filters apply to loaded pages only: with older pages unloaded, a miss says so. */
export function runsEmptyText(hasMore: boolean): string {
  return hasMore ? "No run matches these filters in loaded runs." : "No run matches these filters.";
}
